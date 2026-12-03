package tools

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/leodnlv/family-bot/internal/agent"
	"github.com/leodnlv/family-bot/internal/kb"
	"github.com/leodnlv/family-bot/internal/reminders"
	"github.com/leodnlv/family-bot/internal/store"
)

type staticCallers map[string]agent.Caller

func (c staticCallers) Caller(token string) (agent.Caller, bool) {
	v, ok := c[token]
	return v, ok
}

type bearer struct{ token string }

func (b bearer) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", "Bearer "+b.token)
	return http.DefaultTransport.RoundTrip(r)
}

type nopUI struct{}

func (nopUI) CreateTopic(context.Context, string) (int, error) { return 9, nil }
func (nopUI) DeleteTopic(context.Context, int) error           { return nil }
func (nopUI) SendHTML(context.Context, int, string, []kb.Button) (int, error) {
	return 1, nil
}
func (nopUI) EditHTML(context.Context, int, string) error { return nil }
func (nopUI) Pin(context.Context, int) error              { return nil }

func connect(t *testing.T, token string) (*mcp.ClientSession, *store.Store) {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	users := map[int64]string{1: "Leonid"}
	if err := st.EnsurePeople(context.Background(), users); err != nil {
		t.Fatal(err)
	}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	kbs := kb.NewService(st, nopUI{}, func(int, int64, string) {}, time.UTC, log)
	srv := httptest.NewServer(New(Deps{
		Store:     st,
		KB:        kbs,
		Reminders: reminders.New(st, nopUI{}, users, time.UTC, log),
		Callers:   staticCallers{"good": {ThreadID: 0, UserID: 1}},
		Users:     users,
		Location:  time.UTC,
		Log:       log,
	}).Handler())
	t.Cleanup(srv.Close)

	client := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "0"}, nil)
	cs, err := client.Connect(context.Background(), &mcp.StreamableClientTransport{
		Endpoint:   srv.URL,
		HTTPClient: &http.Client{Transport: bearer{token}},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cs.Close() })
	return cs, st
}

func call(t *testing.T, cs *mcp.ClientSession, name string, args map[string]any) (string, bool) {
	t.Helper()
	res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	var sb strings.Builder
	for _, c := range res.Content {
		if tc, ok := c.(*mcp.TextContent); ok {
			sb.WriteString(tc.Text)
		}
	}
	return sb.String(), res.IsError
}

func TestToolsEndToEnd(t *testing.T) {
	cs, st := connect(t, "good")

	tools, err := cs.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(tools.Tools) != 12 {
		t.Fatalf("expected 12 tools, got %d", len(tools.Tools))
	}

	if out, isErr := call(t, cs, "set_preference", map[string]any{"key": "tone", "value": "short"}); isErr {
		t.Fatalf("set_preference: %s", out)
	}
	people, _ := st.People(context.Background())
	if people[0].Preferences["tone"] != "short" {
		t.Fatalf("preference not stored: %+v", people)
	}

	tmpl := map[string]any{
		"fields":  []any{map[string]any{"name": "item", "type": "text", "required": true}},
		"summary": map[string]any{"sort": "item"},
	}
	if out, isErr := call(t, cs, "kb_propose_directory", map[string]any{"slug": "groceries", "title": "Groceries", "template": tmpl}); isErr {
		t.Fatalf("propose: %s", out)
	}

	if out, isErr := call(t, cs, "reminder_create", map[string]any{"text": "call mom", "at": "2099-01-01 09:00", "repeat": "weekly"}); isErr || !strings.Contains(out, `"repeat":"weekly"`) {
		t.Fatalf("reminder_create: %s", out)
	}
	if out, isErr := call(t, cs, "reminder_create", map[string]any{"text": "x", "at": "tomorrow"}); !isErr {
		t.Fatalf("bad time must be a tool error: %s", out)
	}
	if out, isErr := call(t, cs, "reminder_cancel", map[string]any{"id": 1}); isErr {
		t.Fatalf("reminder_cancel: %s", out)
	}

	if out, isErr := call(t, cs, "kb_upsert_entry", map[string]any{"directory": "missing", "data": map[string]any{"item": "milk"}}); !isErr || !strings.Contains(out, "no directory") {
		t.Fatalf("validation errors must come back as tool errors, got %v %q", isErr, out)
	}
}

func TestUnknownTokenRejected(t *testing.T) {
	cs, _ := connect(t, "stolen")
	out, isErr := call(t, cs, "set_preference", map[string]any{"key": "a", "value": "b"})
	if !isErr || !strings.Contains(out, "unknown token") {
		t.Fatalf("expected unknown token error, got %v %q", isErr, out)
	}
}
