package config

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

type Config struct {
	TelegramToken string
	ChatID        int64
	Users         map[int64]string
	Location      *time.Location
	DataDir       string
	PiBin         string
	PiModel       string
	PiThinking    string
	ToolsAddr     string
	WhisperURL    string
	BackupDir     string
	BackupKeep    int
	PersonaFile   string
}

func Load() (Config, error) {
	cfg := Config{
		TelegramToken: os.Getenv("TELEGRAM_BOT_TOKEN"),
		Users:         map[int64]string{},
		DataDir:       env("DATA_DIR", "./data"),
		PiBin:         env("PI_BIN", "pi"),
		PiModel:       env("PI_MODEL", "anthropic/claude-sonnet-5-5"),
		PiThinking:    env("PI_THINKING", "low"),
		ToolsAddr:     env("TOOLS_ADDR", "127.0.0.1:8765"),
		WhisperURL:    os.Getenv("WHISPER_URL"),
	}
	if cfg.TelegramToken == "" {
		return cfg, errors.New("TELEGRAM_BOT_TOKEN is required")
	}

	if raw := os.Getenv("CHAT_ID"); raw != "" {
		id, err := strconv.ParseInt(raw, 10, 64)
		if err != nil {
			return cfg, fmt.Errorf("CHAT_ID: %w", err)
		}
		cfg.ChatID = id
	}

	users, err := parseUsers(os.Getenv("USERS"))
	if err != nil {
		return cfg, fmt.Errorf("USERS: %w", err)
	}
	cfg.Users = users

	loc, err := time.LoadLocation(env("TIMEZONE", "Europe/Amsterdam"))
	if err != nil {
		return cfg, fmt.Errorf("TIMEZONE: %w", err)
	}
	cfg.Location = loc

	cfg.PersonaFile = env("PERSONA_FILE", filepath.Join(cfg.DataDir, "persona.md"))
	cfg.BackupDir = env("BACKUP_DIR", filepath.Join(cfg.DataDir, "backups"))
	keep, err := strconv.Atoi(env("BACKUP_KEEP", "14"))
	if err != nil || keep < 1 {
		return cfg, fmt.Errorf("BACKUP_KEEP: must be a positive number")
	}
	cfg.BackupKeep = keep

	return cfg, nil
}

func env(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

// parseUsers parses "id:name,id:name".
func parseUsers(raw string) (map[int64]string, error) {
	users := map[int64]string{}
	for _, pair := range strings.Split(raw, ",") {
		pair = strings.TrimSpace(pair)
		if pair == "" {
			continue
		}
		idStr, name, ok := strings.Cut(pair, ":")
		if !ok || strings.TrimSpace(name) == "" {
			return nil, fmt.Errorf("invalid entry %q, expected id:name", pair)
		}
		id, err := strconv.ParseInt(strings.TrimSpace(idStr), 10, 64)
		if err != nil {
			return nil, fmt.Errorf("invalid id in %q: %w", pair, err)
		}
		users[id] = strings.TrimSpace(name)
	}
	return users, nil
}

func (c Config) Configured() bool {
	return c.ChatID != 0 && len(c.Users) > 0
}
