// Package transcribe talks to a whisper.cpp server (`whisper-server --convert`).
package transcribe

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"regexp"
	"strings"
	"time"
)

type Client struct {
	url  string
	http *http.Client
}

// New takes the server's base URL, e.g. http://127.0.0.1:8080.
func New(baseURL string) *Client {
	return &Client{
		url:  strings.TrimRight(baseURL, "/") + "/inference",
		http: &http.Client{Timeout: 3 * time.Minute},
	}
}

// Transcribe uploads audio in any format ffmpeg understands and returns the recognized text.
func (c *Client) Transcribe(ctx context.Context, filename string, audio io.Reader) (string, error) {
	var body bytes.Buffer
	w := multipart.NewWriter(&body)
	part, err := w.CreateFormFile("file", filename)
	if err != nil {
		return "", err
	}
	if _, err := io.Copy(part, audio); err != nil {
		return "", err
	}
	for k, v := range map[string]string{"response_format": "json", "temperature": "0.0"} {
		if err := w.WriteField(k, v); err != nil {
			return "", err
		}
	}
	if err := w.Close(); err != nil {
		return "", err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.url, &body)
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", w.FormDataContentType())
	resp, err := c.http.Do(req)
	if err != nil {
		return "", fmt.Errorf("whisper: %w", err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return "", fmt.Errorf("whisper: %w", err)
	}

	var out struct {
		Text  string `json:"text"`
		Error string `json:"error"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return "", fmt.Errorf("whisper: status %d: %s", resp.StatusCode, oneLine(raw))
	}
	if resp.StatusCode != http.StatusOK || out.Error != "" {
		return "", fmt.Errorf("whisper: status %d: %s", resp.StatusCode, out.Error)
	}
	return clean(out.Text), nil
}

// clean collapses whitespace and drops whisper's non-speech markers such as [BLANK_AUDIO] or (music).
func clean(text string) string {
	text = strings.Join(strings.Fields(text), " ")
	if nonSpeech.MatchString(text) {
		return ""
	}
	return text
}

var nonSpeech = regexp.MustCompile(`^(\s*(\[[^\]]*\]|\([^)]*\)))*\s*$`)

func oneLine(b []byte) string {
	s := strings.Join(strings.Fields(string(b)), " ")
	if len(s) > 200 {
		s = s[:200] + "…"
	}
	return s
}
