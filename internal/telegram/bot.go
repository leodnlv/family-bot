package telegram

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/go-telegram/bot"
	"github.com/go-telegram/bot/models"

	"github.com/leodnlv/family-bot/internal/agent"
	"github.com/leodnlv/family-bot/internal/prompt"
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
}

type Bot struct {
	opts  Options
	api   *bot.Bot
	agent Agent

	mu         sync.Mutex
	topicNames map[int]string
	buffered   map[int][]string
}

func New(opts Options) *Bot {
	return &Bot{
		opts:       opts,
		topicNames: map[int]string{},
		buffered:   map[int][]string{},
	}
}

func (b *Bot) Attach(api *bot.Bot, a Agent) {
	b.api = api
	b.agent = a
}

var commands = []models.BotCommand{
	{Command: "pause", Description: "Stop replying in this topic"},
	{Command: "resume", Description: "Resume replying in this topic"},
	{Command: "pause_all", Description: "Stop replying everywhere"},
	{Command: "resume_all", Description: "Resume replying everywhere"},
	{Command: "reset", Description: "Start a fresh conversation in this topic"},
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
	if text == "" {
		return
	}

	if cmd, ok := parseCommand(text); ok {
		b.handleCommand(ctx, threadID, name, cmd)
		return
	}

	env := prompt.Envelope{
		From:    name,
		Topic:   b.topicName(threadID),
		At:      time.Unix(int64(msg.Date), 0).In(b.opts.Location),
		ReplyTo: replyText(msg),
		Text:    text,
	}.String()

	paused, err := b.paused(ctx, threadID)
	if err != nil {
		b.opts.Log.Error("pause state", "err", err)
		return
	}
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

func (b *Bot) topicName(threadID int) string {
	if threadID == 0 {
		return generalTopic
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
func replyText(msg *models.Message) string {
	r := msg.ReplyToMessage
	if r == nil || r.ForumTopicCreated != nil {
		return ""
	}
	if r.Text != "" {
		return r.Text
	}
	return r.Caption
}

func parseCommand(text string) (string, bool) {
	if !strings.HasPrefix(text, "/") {
		return "", false
	}
	word, _, _ := strings.Cut(text[1:], " ")
	word, _, _ = strings.Cut(word, "@")
	for _, c := range commands {
		if c.Command == word {
			return word, true
		}
	}
	return "", false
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
