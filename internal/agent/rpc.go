package agent

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

type Image struct {
	Data     []byte
	MimeType string
}

type ProcOptions struct {
	Bin  string
	Args []string
	Dir  string
	Env  []string
	Log  *slog.Logger
}

// Proc is one pi process in RPC mode. Run calls must not overlap.
type Proc struct {
	cmd   *exec.Cmd
	stdin io.WriteCloser
	log   *slog.Logger

	writeMu sync.Mutex
	nextID  int

	mu      sync.Mutex
	pending map[string]chan rpcResponse
	events  chan rawEvent

	exited  chan struct{}
	waitErr error
}

type rpcResponse struct {
	Success bool            `json:"success"`
	Error   string          `json:"error"`
	Data    json.RawMessage `json:"data"`
}

type rawEvent struct {
	Type    string
	Payload []byte
}

func StartProc(opts ProcOptions) (*Proc, error) {
	cmd := exec.Command(opts.Bin, opts.Args...)
	cmd.Dir = opts.Dir
	cmd.Env = opts.Env
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}

	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}

	p := &Proc{
		cmd:     cmd,
		stdin:   stdin,
		log:     opts.Log.With("pid", cmd.Process.Pid),
		pending: map[string]chan rpcResponse{},
		exited:  make(chan struct{}),
	}
	go p.logStderr(stderr)
	go p.readLoop(stdout)
	return p, nil
}

func (p *Proc) logStderr(r io.Reader) {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64*1024), 1024*1024)
	for sc.Scan() {
		p.log.Debug("pi stderr", "line", sc.Text())
	}
}

func (p *Proc) readLoop(r io.Reader) {
	br := bufio.NewReaderSize(r, 256*1024)
	for {
		line, err := br.ReadBytes('\n')
		if line = bytes.TrimRight(line, "\r\n"); len(line) > 0 {
			p.dispatch(line)
		}
		if err != nil {
			break
		}
	}
	p.waitErr = p.cmd.Wait()
	p.mu.Lock()
	for id, ch := range p.pending {
		close(ch)
		delete(p.pending, id)
	}
	p.mu.Unlock()
	close(p.exited)
}

func (p *Proc) dispatch(line []byte) {
	var head struct {
		Type string `json:"type"`
		ID   string `json:"id"`
	}
	if err := json.Unmarshal(line, &head); err != nil {
		p.log.Warn("pi: unparsable stdout line", "line", string(line))
		return
	}

	if head.Type == "response" {
		var resp rpcResponse
		if err := json.Unmarshal(line, &resp); err != nil {
			p.log.Warn("pi: bad response", "err", err)
			return
		}
		p.mu.Lock()
		ch, ok := p.pending[head.ID]
		delete(p.pending, head.ID)
		p.mu.Unlock()
		if ok {
			ch <- resp
		} else if !resp.Success {
			p.log.Warn("pi: uncorrelated error response", "error", resp.Error)
		}
		return
	}

	p.mu.Lock()
	events := p.events
	p.mu.Unlock()
	if events == nil {
		return
	}
	select {
	case events <- rawEvent{Type: head.Type, Payload: line}:
	case <-p.exited:
	}
}

func (p *Proc) Alive() bool {
	select {
	case <-p.exited:
		return false
	default:
		return true
	}
}

func (p *Proc) send(ctx context.Context, cmd map[string]any) (rpcResponse, error) {
	p.writeMu.Lock()
	p.nextID++
	id := "c" + strconv.Itoa(p.nextID)
	cmd["id"] = id
	ch := make(chan rpcResponse, 1)
	p.mu.Lock()
	p.pending[id] = ch
	p.mu.Unlock()

	b, err := json.Marshal(cmd)
	if err == nil {
		_, err = p.stdin.Write(append(b, '\n'))
	}
	p.writeMu.Unlock()
	if err != nil {
		p.mu.Lock()
		delete(p.pending, id)
		p.mu.Unlock()
		return rpcResponse{}, fmt.Errorf("write %s: %w", cmd["type"], err)
	}

	select {
	case resp, ok := <-ch:
		if !ok {
			return rpcResponse{}, fmt.Errorf("pi exited: %v", p.waitErr)
		}
		if !resp.Success {
			return resp, fmt.Errorf("pi %s: %s", cmd["type"], resp.Error)
		}
		return resp, nil
	case <-ctx.Done():
		return rpcResponse{}, ctx.Err()
	}
}

type assistantMessage struct {
	Role    string `json:"role"`
	Content []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	} `json:"content"`
	StopReason   string `json:"stopReason"`
	ErrorMessage string `json:"errorMessage"`
}

func (m assistantMessage) text() string {
	var parts []string
	for _, c := range m.Content {
		if c.Type == "text" && strings.TrimSpace(c.Text) != "" {
			parts = append(parts, c.Text)
		}
	}
	return strings.Join(parts, "\n\n")
}

// Run sends a prompt and blocks until pi has settled, returning the final assistant text.
func (p *Proc) Run(ctx context.Context, message string, images []Image) (string, error) {
	events := make(chan rawEvent, 64)
	p.mu.Lock()
	p.events = events
	p.mu.Unlock()
	defer func() {
		p.mu.Lock()
		p.events = nil
		p.mu.Unlock()
	}()

	cmd := map[string]any{"type": "prompt", "message": message}
	if len(images) > 0 {
		imgs := make([]map[string]string, len(images))
		for i, img := range images {
			imgs[i] = map[string]string{
				"type":     "image",
				"data":     base64.StdEncoding.EncodeToString(img.Data),
				"mimeType": img.MimeType,
			}
		}
		cmd["images"] = imgs
	}
	if _, err := p.send(ctx, cmd); err != nil {
		return "", err
	}

	var last assistantMessage
	for {
		select {
		case ev := <-events:
			switch ev.Type {
			case "message_end":
				var e struct {
					Message assistantMessage `json:"message"`
				}
				if err := json.Unmarshal(ev.Payload, &e); err == nil && e.Message.Role == "assistant" {
					last = e.Message
				}
			case "tool_execution_start":
				var e struct {
					ToolName string          `json:"toolName"`
					Args     json.RawMessage `json:"args"`
				}
				json.Unmarshal(ev.Payload, &e)
				p.log.Info("pi tool call", "tool", e.ToolName, "args", string(e.Args))
			case "auto_retry_start", "compaction_start", "extension_error":
				p.log.Info("pi event", "type", ev.Type, "payload", string(ev.Payload))
			case "agent_settled":
				var e struct {
					Aborted bool `json:"aborted"`
				}
				json.Unmarshal(ev.Payload, &e)
				if e.Aborted {
					return "", errors.New("pi run aborted")
				}
				if last.StopReason == "error" {
					return "", fmt.Errorf("pi: %s", last.ErrorMessage)
				}
				return last.text(), nil
			}
		case <-p.exited:
			return "", fmt.Errorf("pi exited mid-run: %v", p.waitErr)
		case <-ctx.Done():
			abortCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			p.send(abortCtx, map[string]any{"type": "abort"})
			cancel()
			return "", ctx.Err()
		}
	}
}

// Close asks pi to exit by closing stdin, then kills the process group if it lingers.
func (p *Proc) Close() {
	p.stdin.Close()
	select {
	case <-p.exited:
		return
	case <-time.After(5 * time.Second):
	}
	syscall.Kill(-p.cmd.Process.Pid, syscall.SIGTERM)
	select {
	case <-p.exited:
	case <-time.After(3 * time.Second):
		syscall.Kill(-p.cmd.Process.Pid, syscall.SIGKILL)
		<-p.exited
	}
}
