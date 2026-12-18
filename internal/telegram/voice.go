package telegram

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"

	"github.com/go-telegram/bot"
	"github.com/go-telegram/bot/models"
)

const (
	maxVoiceDuration = 15 * time.Minute
	maxVoiceBytes    = 20 << 20 // Bot API getFile download limit
	transcriptsKept  = 200
)

type Transcriber interface {
	Transcribe(ctx context.Context, filename string, audio io.Reader) (string, error)
}

type audioFile struct {
	fileID   string
	name     string
	duration time.Duration
	size     int64
}

func audioOf(msg *models.Message) (audioFile, bool) {
	switch {
	case msg.Voice != nil:
		v := msg.Voice
		return audioFile{v.FileID, "voice.oga", seconds(v.Duration), v.FileSize}, true
	case msg.VideoNote != nil:
		v := msg.VideoNote
		return audioFile{v.FileID, "video_note.mp4", seconds(v.Duration), int64(v.FileSize)}, true
	case msg.Audio != nil:
		a := msg.Audio
		name := a.FileName
		if name == "" {
			name = "audio"
		}
		return audioFile{a.FileID, name, seconds(a.Duration), a.FileSize}, true
	}
	return audioFile{}, false
}

func seconds(n int) time.Duration { return time.Duration(n) * time.Second }

var errVoiceDisabled = errors.New("voice messages are not enabled (WHISPER_URL is not set)")

func (b *Bot) transcribe(ctx context.Context, threadID int, f audioFile) (string, error) {
	if b.opts.Transcriber == nil {
		return "", errVoiceDisabled
	}
	if f.duration > maxVoiceDuration {
		return "", fmt.Errorf("the recording is longer than %d minutes", int(maxVoiceDuration.Minutes()))
	}
	if f.size > maxVoiceBytes {
		return "", errors.New("the file is larger than 20 MB, Telegram won't let bots download it")
	}

	stop := b.Working(threadID)
	defer stop()
	ctx, cancel := context.WithTimeout(ctx, 3*time.Minute)
	defer cancel()

	file, err := b.api.GetFile(ctx, &bot.GetFileParams{FileID: f.fileID})
	if err != nil {
		return "", fmt.Errorf("getFile: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, b.api.FileDownloadLink(file), nil)
	if err != nil {
		return "", err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return "", errors.New("download failed")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("download failed: status %d", resp.StatusCode)
	}

	started := time.Now()
	text, err := b.opts.Transcriber.Transcribe(ctx, f.name, io.LimitReader(resp.Body, maxVoiceBytes))
	if err != nil {
		return "", err
	}
	b.opts.Log.Info("transcribed", "thread_id", threadID, "audio", f.duration, "took", time.Since(started).Round(time.Millisecond), "chars", len([]rune(text)))
	return text, nil
}

func (b *Bot) rememberTranscript(msgID int, text string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.transcripts[msgID] = text
	b.transcriptOrder = append(b.transcriptOrder, msgID)
	if len(b.transcriptOrder) > transcriptsKept {
		delete(b.transcripts, b.transcriptOrder[0])
		b.transcriptOrder = b.transcriptOrder[1:]
	}
}

func (b *Bot) transcript(msgID int) (string, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	t, ok := b.transcripts[msgID]
	return t, ok
}
