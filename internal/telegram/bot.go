package telegram

import (
	"context"
	"fmt"
	"html"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/go-telegram/bot"
	"github.com/go-telegram/bot/models"

	"github.com/leodnlv/family-bot/internal/agent"
	"github.com/leodnlv/family-bot/internal/kb"
	"github.com/leodnlv/family-bot/internal/prompt"
	"github.com/leodnlv/family-bot/internal/reminders"
	"github.com/leodnlv/family-bot/internal/store"
)

const (
	generalTopic    = "General"
	pausedBufferMax = 30
	maxMessageLen   = 4000
)

type Agent interface {
	Submit(threadID int, m agent.Message)
	Reset(threadID int)
}

type Options struct {
	ChatID   int64
	Users    map[int64]string
	Location *time.Location
	Store    *store.Store
	Log      *slog.Logger
	// Transcriber turns voice messages into text; nil disables voice support.
	Transcriber Transcriber
}

type Bot struct {
	opts      Options
	api       *bot.Bot
	agent     Agent
	kb        *kb.Service
	reminders *reminders.Scheduler

	mu              sync.Mutex
	topicNames      map[int]string
	buffered        map[int][]string
	transcripts     map[int]string
	transcriptOrder []int
}

func New(opts Options) *Bot {
	return &Bot{
		opts:        opts,
		topicNames:  map[int]string{},
		buffered:    map[int][]string{},
		transcripts: map[int]string{},
	}
}

func (b *Bot) Attach(api *bot.Bot, a Agent, kbs *kb.Service, rem *reminders.Scheduler) {
	b.api = api
	b.agent = a
	b.kb = kbs
	b.reminders = rem
}

var commands = []models.BotCommand{
	{Command: "pause", Description: "Stop replying in this topic"},
	{Command: "resume", Description: "Resume replying in this topic"},
	{Command: "pause_all", Description: "Stop replying everywhere"},
	{Command: "resume_all", Description: "Resume replying everywhere"},
	{Command: "reset", Description: "Start a fresh conversation in this topic"},
	{Command: "dirs", Description: "List knowledge-base directories"},
	{Command: "newdir", Description: "Create a directory, e.g. /newdir birthdays"},
	{Command: "reminders", Description: "Upcoming reminders (next 30 days)"},
}

func (b *Bot) RegisterCommands(ctx context.Context) error {
	_, err := b.api.SetMyCommands(ctx, &bot.SetMyCommandsParams{
		Commands: commands,
		Scope:    &models.BotCommandScopeChat{ChatID: b.opts.ChatID},
	})
	return err
}

func (b *Bot) Handle(ctx context.Context, _ *bot.Bot, u *models.Update) {
	chat, user := u.EffectiveChat(), u.EffectiveUser()
	if chat == nil || user == nil {
		return
	}
	name, known := b.opts.Users[user.ID]
	if chat.ID != b.opts.ChatID || !known {
		b.opts.Log.Info("ignored update", "chat_id", chat.ID, "chat_title", chat.Title, "user_id", user.ID, "username", user.Username)
		return
	}

	if u.CallbackQuery != nil {
		b.handleCallback(ctx, u.CallbackQuery, name)
		return
	}

	msg := u.Message
	if msg == nil {
		return
	}
	threadID := b.threadID(msg)
	b.rememberTopicName(msg, threadID)

	text := strings.TrimSpace(msg.Text)
	if text == "" {
		text = strings.TrimSpace(msg.Caption)
	}
	audio, isAudio := audioOf(msg)
	if text == "" && !isAudio {
		return
	}

	if cmd, arg, ok := parseCommand(text); ok && !isAudio {
		if cmd != "newdir" {
			b.handleCommand(ctx, threadID, name, cmd)
			return
		}
		text = "Please set up a new knowledge-base directory: " + arg + ". Propose a sensible template."
	}

	paused, err := b.paused(ctx, threadID)
	if err != nil {
		b.opts.Log.Error("pause state", "err", err)
		return
	}

	var transcript string
	if isAudio {
		transcript, err = b.transcribe(ctx, threadID, audio)
		if err != nil {
			b.opts.Log.Error("transcribe", "thread_id", threadID, "err", err)
			if !paused {
				b.send(ctx, threadID, "⚠️ I couldn't transcribe that voice message: "+err.Error())
			}
			return
		}
		if transcript == "" {
			b.opts.Log.Info("voice message without speech", "thread_id", threadID)
			return
		}
		b.rememberTranscript(msg.ID, transcript)
	}

	env := prompt.Envelope{
		From:    name,
		Topic:   b.topicName(ctx, threadID),
		At:      time.Unix(int64(msg.Date), 0).In(b.opts.Location),
		ReplyTo: b.replyText(msg),
		Text:    text,
		Voice:   transcript,
	}.String()

	if paused {
		b.buffer(threadID, env)
		return
	}

	if earlier := b.takeBuffered(threadID); len(earlier) > 0 {
		env = "(Messages sent while you were paused, for context only:)\n\n" +
			strings.Join(earlier, "\n\n") + "\n\n(New message:)\n\n" + env
	}

	b.agent.Submit(threadID, agent.Message{
		UserID:    user.ID,
		MessageID: msg.ID,
		Envelope:  env,
	})
}

// threadID returns 0 for General and the topic id otherwise.
func (b *Bot) threadID(msg *models.Message) int {
	if msg.IsTopicMessage {
		return msg.MessageThreadID
	}
	return 0
}

func (b *Bot) rememberTopicName(msg *models.Message, threadID int) {
	var created *models.ForumTopicCreated
	switch {
	case msg.ForumTopicCreated != nil:
		created = msg.ForumTopicCreated
	case msg.ReplyToMessage != nil && msg.ReplyToMessage.ForumTopicCreated != nil:
		created = msg.ReplyToMessage.ForumTopicCreated
	}
	if created == nil || threadID == 0 {
		return
	}
	b.mu.Lock()
	b.topicNames[threadID] = created.Name
	b.mu.Unlock()
}

func (b *Bot) topicName(ctx context.Context, threadID int) string {
	if threadID == 0 {
		return generalTopic
	}
	if d, err := b.opts.Store.DirectoryByThread(ctx, threadID); err == nil {
		return fmt.Sprintf("%s (directory: %s)", d.DisplayName(), d.Slug)
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if name, ok := b.topicNames[threadID]; ok {
		return name
	}
	return fmt.Sprintf("topic #%d", threadID)
}

// replyText returns the text of the message being replied to, ignoring the implicit
// reply to a topic's creation message that Telegram attaches to every topic message.
func (b *Bot) replyText(msg *models.Message) string {
	r := msg.ReplyToMessage
	if r == nil || r.ForumTopicCreated != nil {
		return ""
	}
	if r.Text != "" {
		return r.Text
	}
	if t, ok := b.transcript(r.ID); ok {
		return "(voice) " + t
	}
	return r.Caption
}

func parseCommand(text string) (cmd, arg string, ok bool) {
	if !strings.HasPrefix(text, "/") {
		return "", "", false
	}
	word, arg, _ := strings.Cut(text[1:], " ")
	word, _, _ = strings.Cut(word, "@")
	for _, c := range commands {
		if c.Command == word {
			return word, strings.TrimSpace(arg), true
		}
	}
	return "", "", false
}

func (b *Bot) handleCommand(ctx context.Context, threadID int, name, cmd string) {
	var reply string
	var err error
	switch cmd {
	case "pause":
		err = b.opts.Store.SetTopicPaused(ctx, threadID, true)
		reply = "⏸ Paused in this topic. /resume to bring me back."
	case "resume":
		err = b.opts.Store.SetTopicPaused(ctx, threadID, false)
		reply = "▶️ Back in this topic."
	case "pause_all":
		err = b.opts.Store.SetGlobalPaused(ctx, true)
		reply = "⏸ Paused everywhere. /resume_all to bring me back."
	case "resume_all":
		err = b.opts.Store.SetGlobalPaused(ctx, false)
		reply = "▶️ Back everywhere."
	case "reset":
		_, err = b.opts.Store.BumpSessionGen(ctx, threadID)
		b.agent.Reset(threadID)
		b.takeBuffered(threadID)
		reply = "🧹 Fresh start in this topic — I've forgotten our conversation here."
	case "dirs":
		reply, err = b.listDirectories(ctx)
		if err == nil {
			b.sendPlainHTML(ctx, threadID, reply)
			return
		}
	case "reminders":
		reply, err = b.listReminders(ctx)
		if err == nil {
			b.sendPlainHTML(ctx, threadID, reply)
			return
		}
	}
	if err != nil {
		b.opts.Log.Error("command", "cmd", cmd, "err", err)
		reply = "⚠️ Something went wrong: " + err.Error()
	}
	b.opts.Log.Info("command", "cmd", cmd, "by", name, "thread_id", threadID)
	b.send(ctx, threadID, reply)
}

func (b *Bot) paused(ctx context.Context, threadID int) (bool, error) {
	global, err := b.opts.Store.GlobalPaused(ctx)
	if err != nil || global {
		return global, err
	}
	t, err := b.opts.Store.Topic(ctx, threadID)
	return t.Paused, err
}

func (b *Bot) buffer(threadID int, env string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	buf := append(b.buffered[threadID], env)
	if len(buf) > pausedBufferMax {
		buf = buf[len(buf)-pausedBufferMax:]
	}
	b.buffered[threadID] = buf
}

func (b *Bot) takeBuffered(threadID int) []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	buf := b.buffered[threadID]
	delete(b.buffered, threadID)
	return buf
}

func (b *Bot) listDirectories(ctx context.Context) (string, error) {
	dirs, err := b.opts.Store.Directories(ctx)
	if err != nil {
		return "", err
	}
	if len(dirs) == 0 {
		return "No directories yet. Try <code>/newdir birthdays</code>.", nil
	}
	var sb strings.Builder
	sb.WriteString("<b>Directories</b>\n")
	for _, d := range dirs {
		fmt.Fprintf(&sb, "• %s — %d %s\n", html.EscapeString(d.DisplayName()), d.EntryCount, plural(d.EntryCount, "entry", "entries"))
	}
	return sb.String(), nil
}

func (b *Bot) listReminders(ctx context.Context) (string, error) {
	up, err := b.reminders.Upcoming(ctx, time.Now().In(b.opts.Location), 30*24*time.Hour)
	if err != nil {
		return "", err
	}
	if len(up) == 0 {
		return "No reminders in the next 30 days.", nil
	}
	var sb strings.Builder
	sb.WriteString("<b>Upcoming reminders</b> · next 30 days\n")
	for _, u := range up {
		fmt.Fprintf(&sb, "\n• <b>%s</b> — %s", u.At.Format("Mon Jan 2, 15:04"), html.EscapeString(u.Text))
		var meta []string
		if u.Kind == "rule" {
			meta = append(meta, u.Where)
		} else {
			if u.Repeat != "" {
				meta = append(meta, u.Repeat)
			}
			if u.SetBy != "" {
				meta = append(meta, "by "+u.SetBy)
			}
			meta = append(meta, fmt.Sprintf("#%d", u.ID))
		}
		fmt.Fprintf(&sb, " <i>(%s)</i>", html.EscapeString(strings.Join(meta, ", ")))
	}
	return sb.String(), nil
}

func plural(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}

func (b *Bot) handleCallback(ctx context.Context, cq *models.CallbackQuery, name string) {
	msg := cq.Message.Message
	if msg == nil || msg.Chat.ID != b.opts.ChatID {
		return
	}
	toast := b.kb.HandleButton(ctx, cq.Data, cq.From.ID, name)
	if _, err := b.api.AnswerCallbackQuery(ctx, &bot.AnswerCallbackQueryParams{
		CallbackQueryID: cq.ID,
		Text:            toast,
	}); err != nil {
		b.opts.Log.Warn("answer callback", "err", err)
	}
}

// Inject feeds an event (e.g. a button press) into the topic's agent conversation.
func (b *Bot) Inject(threadID int, userID int64, text string) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if paused, err := b.paused(ctx, threadID); err != nil || paused {
		return
	}
	b.agent.Submit(threadID, agent.Message{UserID: userID, Envelope: text})
}

// CreateTopic implements kb.UI.
func (b *Bot) CreateTopic(ctx context.Context, name string) (int, error) {
	t, err := b.api.CreateForumTopic(ctx, &bot.CreateForumTopicParams{ChatID: b.opts.ChatID, Name: name})
	if err != nil {
		return 0, err
	}
	b.mu.Lock()
	b.topicNames[t.MessageThreadID] = name
	b.mu.Unlock()
	return t.MessageThreadID, nil
}

// DeleteTopic implements kb.UI.
func (b *Bot) DeleteTopic(ctx context.Context, threadID int) error {
	_, err := b.api.DeleteForumTopic(ctx, &bot.DeleteForumTopicParams{ChatID: b.opts.ChatID, MessageThreadID: threadID})
	return err
}

// SendHTML implements kb.UI.
func (b *Bot) SendHTML(ctx context.Context, threadID int, text string, buttons []kb.Button) (int, error) {
	params := &bot.SendMessageParams{
		ChatID:          b.opts.ChatID,
		MessageThreadID: threadID,
		Text:            text,
		ParseMode:       models.ParseModeHTML,
	}
	if len(buttons) > 0 {
		params.ReplyMarkup = keyboard(buttons)
	}
	m, err := b.api.SendMessage(ctx, params)
	if err != nil {
		return 0, err
	}
	return m.ID, nil
}

// EditHTML implements kb.UI.
func (b *Bot) EditHTML(ctx context.Context, msgID int, text string) error {
	_, err := b.api.EditMessageText(ctx, &bot.EditMessageTextParams{
		ChatID:      b.opts.ChatID,
		MessageID:   msgID,
		Text:        text,
		ParseMode:   models.ParseModeHTML,
		ReplyMarkup: &models.InlineKeyboardMarkup{InlineKeyboard: [][]models.InlineKeyboardButton{}},
	})
	return err
}

// Pin implements kb.UI.
func (b *Bot) Pin(ctx context.Context, msgID int) error {
	_, err := b.api.PinChatMessage(ctx, &bot.PinChatMessageParams{
		ChatID:              b.opts.ChatID,
		MessageID:           msgID,
		DisableNotification: true,
	})
	return err
}

// keyboard lays out buttons two per row when labels are short, otherwise one per row.
func keyboard(buttons []kb.Button) *models.InlineKeyboardMarkup {
	perRow := 2
	for _, btn := range buttons {
		if len([]rune(btn.Text)) > 16 {
			perRow = 1
		}
	}
	var rows [][]models.InlineKeyboardButton
	for i, btn := range buttons {
		if i%perRow == 0 {
			rows = append(rows, nil)
		}
		rows[len(rows)-1] = append(rows[len(rows)-1], models.InlineKeyboardButton{Text: btn.Text, CallbackData: btn.Data})
	}
	return &models.InlineKeyboardMarkup{InlineKeyboard: rows}
}

// Working implements agent.Hooks.
func (b *Bot) Working(threadID int) func() {
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		t := time.NewTicker(4 * time.Second)
		defer t.Stop()
		for {
			b.api.SendChatAction(ctx, &bot.SendChatActionParams{
				ChatID:          b.opts.ChatID,
				MessageThreadID: threadID,
				Action:          models.ChatActionTyping,
			})
			select {
			case <-ctx.Done():
				return
			case <-t.C:
			}
		}
	}()
	return cancel
}

// Done implements agent.Hooks.
func (b *Bot) Done(threadID int, batch []agent.Message, reply string, err error) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err != nil {
		b.opts.Log.Error("agent run", "thread_id", threadID, "err", err)
		b.send(ctx, threadID, "⚠️ I couldn't process that: "+err.Error())
		return
	}
	reply = strings.TrimSpace(reply)
	if reply == "" || reply == prompt.NoReply {
		b.opts.Log.Info("agent stayed silent", "thread_id", threadID)
		return
	}
	b.sendHTML(ctx, threadID, reply)
}

func (b *Bot) sendPlainHTML(ctx context.Context, threadID int, text string) {
	if _, err := b.SendHTML(ctx, threadID, text, nil); err != nil {
		b.opts.Log.Error("send", "thread_id", threadID, "err", err)
	}
}

func (b *Bot) send(ctx context.Context, threadID int, text string) {
	for _, chunk := range split(text, maxMessageLen) {
		if _, err := b.api.SendMessage(ctx, &bot.SendMessageParams{
			ChatID:          b.opts.ChatID,
			MessageThreadID: threadID,
			Text:            chunk,
		}); err != nil {
			b.opts.Log.Error("send", "thread_id", threadID, "err", err)
		}
	}
}

// sendHTML sends agent output as HTML, falling back to plain text if Telegram rejects the markup.
func (b *Bot) sendHTML(ctx context.Context, threadID int, text string) {
	for _, chunk := range split(text, maxMessageLen) {
		_, err := b.api.SendMessage(ctx, &bot.SendMessageParams{
			ChatID:          b.opts.ChatID,
			MessageThreadID: threadID,
			Text:            chunk,
			ParseMode:       models.ParseModeHTML,
		})
		if err != nil {
			b.opts.Log.Warn("html send failed, retrying as plain text", "err", err)
			b.send(ctx, threadID, chunk)
		}
	}
}

// split breaks text into chunks of at most max runes, preferring paragraph and line boundaries.
func split(text string, max int) []string {
	var chunks []string
	for {
		r := []rune(text)
		if len(r) <= max {
			return append(chunks, text)
		}
		head := string(r[:max])
		cut := len(head)
		if i := strings.LastIndex(head, "\n\n"); i > cut/2 {
			cut = i
		} else if i := strings.LastIndex(head, "\n"); i > cut/2 {
			cut = i
		}
		chunks = append(chunks, strings.TrimSpace(text[:cut]))
		text = strings.TrimSpace(text[cut:])
	}
}
