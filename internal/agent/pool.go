package agent

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"log/slog"
	"os"
	"strings"
	"sync"
	"time"
)

type Message struct {
	UserID    int64
	MessageID int
	Envelope  string
	Images    []Image
}

// Caller identifies who triggered the run a tool call belongs to.
type Caller struct {
	ThreadID int
	UserID   int64
}

type Hooks interface {
	// Working is called when a batch starts processing; the returned func is called when it ends.
	Working(threadID int) (stop func())
	Done(threadID int, batch []Message, reply string, err error)
}

type PoolOptions struct {
	PiBin       string
	Model       string
	Thinking    string
	AgentDir    string
	SessionDir  string
	WorkDir     string
	IdleTimeout time.Duration
	RunTimeout  time.Duration
	// SessionID returns the pi session id to use for a topic.
	SessionID func(ctx context.Context, threadID int) (string, error)
	// SystemPrompt is rendered each time a pi process starts.
	SystemPrompt func(ctx context.Context) (string, error)
	Hooks        Hooks
	Log          *slog.Logger
}

type Pool struct {
	opts PoolOptions

	mu      sync.Mutex
	workers map[int]*worker
	callers map[string]*Caller
	closed  bool
	wg      sync.WaitGroup
}

type worker struct {
	threadID int
	token    string
	inbox    chan Message
	reset    chan struct{}
	quit     chan struct{}
}

func NewPool(opts PoolOptions) *Pool {
	return &Pool{
		opts:    opts,
		workers: map[int]*worker{},
		callers: map[string]*Caller{},
	}
}

// Caller resolves a per-process token (sent by pi on MCP calls) to the triggering topic and user.
func (p *Pool) Caller(token string) (Caller, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	c, ok := p.callers[token]
	if !ok {
		return Caller{}, false
	}
	return *c, true
}

func (p *Pool) Submit(threadID int, m Message) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return
	}
	w, ok := p.workers[threadID]
	if !ok {
		w = &worker{
			threadID: threadID,
			token:    newToken(),
			inbox:    make(chan Message, 100),
			reset:    make(chan struct{}, 1),
			quit:     make(chan struct{}),
		}
		p.workers[threadID] = w
		p.callers[w.token] = &Caller{ThreadID: threadID}
		p.wg.Add(1)
		go p.run(w)
	}
	select {
	case w.inbox <- m:
	default:
		p.opts.Log.Warn("inbox full, dropping message", "thread_id", threadID)
	}
}

// Reset stops the topic's pi process so the next message starts with a fresh session id.
func (p *Pool) Reset(threadID int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if w, ok := p.workers[threadID]; ok {
		select {
		case w.reset <- struct{}{}:
		default:
		}
	}
}

func (p *Pool) Close() {
	p.mu.Lock()
	p.closed = true
	for _, w := range p.workers {
		close(w.quit)
	}
	p.mu.Unlock()
	p.wg.Wait()
}

func (p *Pool) setCallerUser(token string, userID int64) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if c, ok := p.callers[token]; ok {
		c.UserID = userID
	}
}

func (p *Pool) run(w *worker) {
	defer p.wg.Done()
	log := p.opts.Log.With("thread_id", w.threadID)
	var proc *Proc
	stop := func() {
		if proc != nil {
			proc.Close()
			proc = nil
			log.Info("pi stopped")
		}
	}
	defer stop()

	idle := time.NewTimer(p.opts.IdleTimeout)
	defer idle.Stop()

	for {
		var first Message
		select {
		case first = <-w.inbox:
		case <-w.reset:
			stop()
			continue
		case <-idle.C:
			stop()
			continue
		case <-w.quit:
			return
		}

		batch := []Message{first}
	drain:
		for {
			select {
			case m := <-w.inbox:
				batch = append(batch, m)
			default:
				break drain
			}
		}

		if proc == nil || !proc.Alive() {
			var err error
			proc, err = p.start(w, log)
			if err != nil {
				p.opts.Hooks.Done(w.threadID, batch, "", fmt.Errorf("start pi: %w", err))
				continue
			}
		}

		p.setCallerUser(w.token, batch[len(batch)-1].UserID)
		reply, err := p.process(proc, w.threadID, batch)
		p.opts.Hooks.Done(w.threadID, batch, reply, err)

		if !idle.Stop() {
			select {
			case <-idle.C:
			default:
			}
		}
		idle.Reset(p.opts.IdleTimeout)
	}
}

func (p *Pool) process(proc *Proc, threadID int, batch []Message) (string, error) {
	stopTyping := p.opts.Hooks.Working(threadID)
	defer stopTyping()

	envelopes := make([]string, len(batch))
	var images []Image
	for i, m := range batch {
		envelopes[i] = m.Envelope
		images = append(images, m.Images...)
	}

	ctx, cancel := context.WithTimeout(context.Background(), p.opts.RunTimeout)
	defer cancel()
	return proc.Run(ctx, strings.Join(envelopes, "\n\n"), images)
}

func (p *Pool) start(w *worker, log *slog.Logger) (*Proc, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	sessionID, err := p.opts.SessionID(ctx, w.threadID)
	if err != nil {
		return nil, err
	}
	systemPrompt, err := p.opts.SystemPrompt(ctx)
	if err != nil {
		return nil, err
	}

	args := []string{
		"--mode", "rpc",
		"--model", p.opts.Model,
		"--thinking", p.opts.Thinking,
		"--tools", "mcp__familybot__*",
		"--no-extensions",
		"--extension", "builtin:mcp",
		"--no-context-files",
		"--no-approve",
		"--agent-dir", p.opts.AgentDir,
		"--session-dir", p.opts.SessionDir,
		"--session-id", sessionID,
		"--system-prompt", systemPrompt,
	}
	proc, err := StartProc(ProcOptions{
		Bin:  p.opts.PiBin,
		Args: args,
		Dir:  p.opts.WorkDir,
		Env:  append(os.Environ(), "FAMILYBOT_TOKEN="+w.token),
		Log:  log,
	})
	if err != nil {
		return nil, err
	}
	log.Info("pi started", "session_id", sessionID)
	return proc, nil
}

func newToken() string {
	b := make([]byte, 16)
	rand.Read(b)
	return hex.EncodeToString(b)
}
