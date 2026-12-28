package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/go-telegram/bot"
	"github.com/go-telegram/bot/models"

	"github.com/leodnlv/family-bot/internal/agent"
	"github.com/leodnlv/family-bot/internal/backup"
	"github.com/leodnlv/family-bot/internal/config"
	"github.com/leodnlv/family-bot/internal/kb"
	"github.com/leodnlv/family-bot/internal/prompt"
	"github.com/leodnlv/family-bot/internal/reminders"
	"github.com/leodnlv/family-bot/internal/store"
	"github.com/leodnlv/family-bot/internal/telegram"
	"github.com/leodnlv/family-bot/internal/tools"
	"github.com/leodnlv/family-bot/internal/transcribe"
)

func main() {
	log := slog.New(slog.NewTextHandler(os.Stdout, &slog.HandlerOptions{Level: logLevel()}))
	if err := run(log); err != nil {
		log.Error("fatal", "err", err)
		os.Exit(1)
	}
}

func logLevel() slog.Level {
	if os.Getenv("DEBUG") != "" {
		return slog.LevelDebug
	}
	return slog.LevelInfo
}

func run(log *slog.Logger) error {
	cfg, err := config.Load()
	if err != nil {
		return fmt.Errorf("config: %w", err)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	if len(os.Args) > 1 && os.Args[1] == "backup" {
		return backupOnce(ctx, cfg, log)
	}

	if !cfg.Configured() {
		log.Warn("CHAT_ID or USERS not set: running in discovery mode, every update is only logged")
		return discover(ctx, cfg, log)
	}

	paths, err := preparePaths(cfg.DataDir)
	if err != nil {
		return err
	}

	st, err := store.Open(filepath.Join(paths.data, "familybot.db"))
	if err != nil {
		return fmt.Errorf("store: %w", err)
	}
	defer st.Close()
	if err := st.EnsurePeople(ctx, cfg.Users); err != nil {
		return fmt.Errorf("people: %w", err)
	}

	tgOpts := telegram.Options{
		ChatID:   cfg.ChatID,
		Users:    cfg.Users,
		Location: cfg.Location,
		Store:    st,
		Log:      log,
	}
	if cfg.WhisperURL != "" {
		tgOpts.Transcriber = transcribe.New(cfg.WhisperURL)
		log.Info("voice messages enabled", "whisper", cfg.WhisperURL)
	} else {
		log.Warn("WHISPER_URL not set: voice messages are disabled")
	}
	tg := telegram.New(tgOpts)

	pool := agent.NewPool(agent.PoolOptions{
		PiBin:       cfg.PiBin,
		Model:       cfg.PiModel,
		Thinking:    cfg.PiThinking,
		AgentDir:    paths.agent,
		SessionDir:  paths.sessions,
		WorkDir:     paths.work,
		IdleTimeout: 15 * time.Minute,
		RunTimeout:  5 * time.Minute,
		SessionID: func(ctx context.Context, threadID int) (string, error) {
			t, err := st.Topic(ctx, threadID)
			return fmt.Sprintf("topic-%d-%d", threadID, t.SessionGen), err
		},
		SystemPrompt: func(ctx context.Context) (string, error) {
			people, err := st.People(ctx)
			if err != nil {
				return "", err
			}
			persona, err := prompt.LoadPersona(cfg.PersonaFile)
			if err != nil {
				return "", fmt.Errorf("persona: %w", err)
			}
			return prompt.System(people, persona)
		},
		Hooks: tg,
		Log:   log,
	})
	defer pool.Close()

	kbs := kb.NewService(st, tg, tg.Inject, cfg.Location, log)
	rem := reminders.New(st, tg, cfg.Users, cfg.Location, log)
	toolSrv := tools.New(tools.Deps{
		Store:     st,
		KB:        kbs,
		Reminders: rem,
		Callers:   pool,
		Users:     cfg.Users,
		Location:  cfg.Location,
		Log:       log,
	})
	ln, err := net.Listen("tcp", cfg.ToolsAddr)
	if err != nil {
		return fmt.Errorf("tools listen: %w", err)
	}
	httpSrv := &http.Server{Handler: toolSrv.Handler()}
	go func() {
		if err := httpSrv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Error("tools server", "err", err)
		}
	}()
	defer httpSrv.Close()
	if err := tools.WriteMCPConfig(paths.agent, "http://"+ln.Addr().String()); err != nil {
		return err
	}

	api, err := bot.New(cfg.TelegramToken,
		bot.WithDefaultHandler(tg.Handle),
		bot.WithNotAsyncHandlers(),
		bot.WithWorkers(1),
		bot.WithErrorsHandler(func(err error) { log.Error("telegram", "err", err) }),
		bot.WithAllowedUpdates(bot.AllowedUpdates{
			models.AllowedUpdateMessage,
			models.AllowedUpdateCallbackQuery,
		}),
	)
	if err != nil {
		return fmt.Errorf("telegram: %w", err)
	}
	tg.Attach(api, pool, kbs, rem)

	me, err := api.GetMe(ctx)
	if err != nil {
		return fmt.Errorf("getMe: %w", err)
	}
	if err := tg.RegisterCommands(ctx); err != nil {
		log.Warn("register commands", "err", err)
	}
	log.Info("started", "bot", me.Username, "model", cfg.PiModel)

	go rem.Run(ctx)
	go backup.New(st, cfg.BackupDir, cfg.BackupKeep, cfg.Location, log).Run(ctx)

	api.Start(ctx)
	log.Info("shutting down")
	return nil
}

func backupOnce(ctx context.Context, cfg config.Config, log *slog.Logger) error {
	dbPath := filepath.Join(cfg.DataDir, "familybot.db")
	if _, err := os.Stat(dbPath); err != nil {
		return fmt.Errorf("nothing to back up: %w", err)
	}
	st, err := store.Open(dbPath)
	if err != nil {
		return fmt.Errorf("store: %w", err)
	}
	defer st.Close()
	path, err := backup.New(st, cfg.BackupDir, cfg.BackupKeep, cfg.Location, log).Now(ctx, time.Now())
	if err != nil {
		return fmt.Errorf("backup: %w", err)
	}
	log.Info("backup written", "path", path)
	return nil
}

type dataPaths struct {
	data, agent, sessions, work string
}

func preparePaths(dataDir string) (dataPaths, error) {
	abs, err := filepath.Abs(dataDir)
	if err != nil {
		return dataPaths{}, err
	}
	p := dataPaths{
		data:     abs,
		agent:    filepath.Join(abs, "pi-agent"),
		sessions: filepath.Join(abs, "pi-agent", "sessions"),
		work:     filepath.Join(abs, "workspace"),
	}
	for _, dir := range []string{p.data, p.agent, p.sessions, p.work} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return dataPaths{}, err
		}
	}
	return p, nil
}

func discover(ctx context.Context, cfg config.Config, log *slog.Logger) error {
	api, err := bot.New(cfg.TelegramToken,
		bot.WithDefaultHandler(func(ctx context.Context, _ *bot.Bot, u *models.Update) {
			chat, user := u.EffectiveChat(), u.EffectiveUser()
			if chat == nil || user == nil {
				return
			}
			attrs := []any{"chat_id", chat.ID, "chat_title", chat.Title, "is_forum", chat.IsForum,
				"user_id", user.ID, "username", user.Username, "first_name", user.FirstName}
			if m := u.MyChatMember; m != nil {
				attrs = append(attrs, "bot_status_new", m.NewChatMember.Type)
			}
			log.Info("update", attrs...)
		}),
		bot.WithAllowedUpdates(bot.AllowedUpdates{models.AllowedUpdateMessage, models.AllowedUpdateMyChatMember}),
	)
	if err != nil {
		return err
	}
	api.Start(ctx)
	return nil
}
