package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/leodnlv/family-bot/internal/agent"
	"github.com/leodnlv/family-bot/internal/kb"
	"github.com/leodnlv/family-bot/internal/store"
)

const ServerName = "familybot"

type CallerResolver interface {
	Caller(token string) (agent.Caller, bool)
}

type Server struct {
	store   *store.Store
	kb      *kb.Service
	callers CallerResolver
	users   map[int64]string
	log     *slog.Logger
}

func New(st *store.Store, kbs *kb.Service, callers CallerResolver, users map[int64]string, log *slog.Logger) *Server {
	return &Server{store: st, kb: kbs, callers: callers, users: users, log: log}
}

func (s *Server) Handler() http.Handler {
	srv := mcp.NewServer(&mcp.Implementation{Name: ServerName, Version: "0.2.0"}, nil)

	mcp.AddTool(srv, &mcp.Tool{
		Name:        "set_preference",
		Description: "Remember a personal preference for the person who sent the current message (e.g. key \"units\", value \"metric\"). An empty value removes the preference.",
	}, s.setPreference)

	mcp.AddTool(srv, &mcp.Tool{
		Name:        "kb_list_directories",
		Description: "List the family's knowledge-base directories with their templates (fields and types) and entry counts.",
	}, s.listDirectories)

	mcp.AddTool(srv, &mcp.Tool{
		Name:        "kb_search",
		Description: "Find entries. Matches entries containing every word of query (case-insensitive) in any field; an empty query lists all entries. Omit directory to search all directories.",
	}, s.search)

	mcp.AddTool(srv, &mcp.Tool{
		Name:        "kb_upsert_entry",
		Description: "Add an entry (omit id) or update one (give id; only the given fields change, null removes a field). Data must follow the directory template. The pinned summary updates automatically.",
	}, s.upsert)

	mcp.AddTool(srv, &mcp.Tool{
		Name:        "kb_delete_entry",
		Description: "Ask to delete an entry. Posts a confirmation with buttons; nothing is deleted until someone presses Delete. You'll get an [event] message with the outcome.",
	}, s.deleteEntry)

	mcp.AddTool(srv, &mcp.Tool{
		Name:        "kb_propose_directory",
		Description: "Propose a new directory with a template. Posts a preview with Create/Cancel buttons; on Create a new topic with a pinned summary is made. You'll get an [event] message with the outcome.",
	}, s.proposeDirectory)

	mcp.AddTool(srv, &mcp.Tool{
		Name:        "kb_propose_template_change",
		Description: "Propose a replacement template for an existing directory (send the full new template). Posts Apply/Cancel buttons. Existing entry data is kept as-is.",
	}, s.proposeTemplateChange)

	mcp.AddTool(srv, &mcp.Tool{
		Name:        "kb_delete_directory",
		Description: "Ask to delete a whole directory, its entries and its topic. Posts a confirmation with buttons; nothing happens until confirmed.",
	}, s.deleteDirectory)

	mcp.AddTool(srv, &mcp.Tool{
		Name:        "ask_user",
		Description: "Ask a multiple-choice question with inline buttons (2-8 short options). Returns immediately; the answer arrives later as an [event] message.",
	}, s.askUser)

	return mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return srv }, nil)
}

func (s *Server) caller(req *mcp.CallToolRequest) (kb.Caller, error) {
	if req.Extra == nil {
		return kb.Caller{}, errors.New("missing request metadata")
	}
	token, ok := strings.CutPrefix(req.Extra.Header.Get("Authorization"), "Bearer ")
	if !ok {
		return kb.Caller{}, errors.New("missing bearer token")
	}
	c, ok := s.callers.Caller(token)
	if !ok {
		return kb.Caller{}, errors.New("unknown token")
	}
	return kb.Caller{ThreadID: c.ThreadID, UserID: c.UserID, UserName: s.users[c.UserID]}, nil
}

func text(s string) *mcp.CallToolResult {
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: s}}}
}

func jsonResult(v any) (*mcp.CallToolResult, any, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return nil, nil, err
	}
	return text(string(b)), nil, nil
}

const proposalPosted = "Posted with confirmation buttons. Don't repeat its contents; reply with a very short note or NO_REPLY. You'll receive an [event] message when someone responds."

type setPreferenceIn struct {
	Key   string `json:"key" jsonschema:"short preference name"`
	Value string `json:"value" jsonschema:"preference value; empty string removes it"`
}

func (s *Server) setPreference(ctx context.Context, req *mcp.CallToolRequest, in setPreferenceIn) (*mcp.CallToolResult, any, error) {
	c, err := s.caller(req)
	if err != nil {
		return nil, nil, err
	}
	if strings.TrimSpace(in.Key) == "" {
		return nil, nil, errors.New("key is required")
	}
	if err := s.store.SetPreference(ctx, c.UserID, in.Key, in.Value); err != nil {
		return nil, nil, err
	}
	s.log.Info("preference set", "user_id", c.UserID, "key", in.Key)
	return text("saved"), nil, nil
}

func (s *Server) listDirectories(ctx context.Context, _ *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, any, error) {
	dirs, err := s.kb.ListDirectories(ctx)
	if err != nil {
		return nil, nil, err
	}
	if len(dirs) == 0 {
		return text("No directories yet."), nil, nil
	}
	return jsonResult(dirs)
}

type searchIn struct {
	Directory string `json:"directory,omitempty" jsonschema:"directory slug; omit to search everywhere"`
	Query     string `json:"query,omitempty" jsonschema:"words to match; omit to list everything"`
	Limit     int    `json:"limit,omitempty" jsonschema:"max results, default 50"`
}

func (s *Server) search(ctx context.Context, _ *mcp.CallToolRequest, in searchIn) (*mcp.CallToolResult, any, error) {
	limit := in.Limit
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	found, total, err := s.kb.Search(ctx, in.Directory, in.Query, limit)
	if err != nil {
		return nil, nil, err
	}
	return jsonResult(map[string]any{"total": total, "entries": found})
}

type upsertIn struct {
	Directory string         `json:"directory" jsonschema:"directory slug"`
	ID        int64          `json:"id,omitempty" jsonschema:"entry id to update; omit to add a new entry"`
	Data      map[string]any `json:"data" jsonschema:"field values keyed by template field name"`
}

func (s *Server) upsert(ctx context.Context, req *mcp.CallToolRequest, in upsertIn) (*mcp.CallToolResult, any, error) {
	c, err := s.caller(req)
	if err != nil {
		return nil, nil, err
	}
	e, created, err := s.kb.Upsert(ctx, c, in.Directory, in.ID, in.Data)
	if err != nil {
		return nil, nil, err
	}
	s.log.Info("kb upsert", "directory", in.Directory, "id", e.ID, "created", created, "by", c.UserName)
	return jsonResult(map[string]any{"created": created, "entry": e})
}

type entryRefIn struct {
	Directory string `json:"directory" jsonschema:"directory slug"`
	ID        int64  `json:"id" jsonschema:"entry id"`
}

func (s *Server) deleteEntry(ctx context.Context, req *mcp.CallToolRequest, in entryRefIn) (*mcp.CallToolResult, any, error) {
	c, err := s.caller(req)
	if err != nil {
		return nil, nil, err
	}
	if err := s.kb.ProposeDeleteEntry(ctx, c, in.Directory, in.ID); err != nil {
		return nil, nil, err
	}
	return text(proposalPosted), nil, nil
}

type proposeDirectoryIn struct {
	Slug     string      `json:"slug" jsonschema:"short id: lowercase letters, digits, dashes, e.g. birthdays"`
	Title    string      `json:"title" jsonschema:"human title, e.g. Birthdays"`
	Emoji    string      `json:"emoji,omitempty" jsonschema:"one emoji shown in the topic name"`
	Template kb.Template `json:"template"`
}

func (s *Server) proposeDirectory(ctx context.Context, req *mcp.CallToolRequest, in proposeDirectoryIn) (*mcp.CallToolResult, any, error) {
	c, err := s.caller(req)
	if err != nil {
		return nil, nil, err
	}
	if err := s.kb.ProposeDirectory(ctx, c, in.Slug, in.Title, in.Emoji, in.Template); err != nil {
		return nil, nil, err
	}
	return text(proposalPosted), nil, nil
}

type proposeTemplateIn struct {
	Directory string      `json:"directory" jsonschema:"directory slug"`
	Template  kb.Template `json:"template"`
}

func (s *Server) proposeTemplateChange(ctx context.Context, req *mcp.CallToolRequest, in proposeTemplateIn) (*mcp.CallToolResult, any, error) {
	c, err := s.caller(req)
	if err != nil {
		return nil, nil, err
	}
	if err := s.kb.ProposeTemplateChange(ctx, c, in.Directory, in.Template); err != nil {
		return nil, nil, err
	}
	return text(proposalPosted), nil, nil
}

type directoryRefIn struct {
	Directory string `json:"directory" jsonschema:"directory slug"`
}

func (s *Server) deleteDirectory(ctx context.Context, req *mcp.CallToolRequest, in directoryRefIn) (*mcp.CallToolResult, any, error) {
	c, err := s.caller(req)
	if err != nil {
		return nil, nil, err
	}
	if err := s.kb.ProposeDeleteDirectory(ctx, c, in.Directory); err != nil {
		return nil, nil, err
	}
	return text(proposalPosted), nil, nil
}

type askUserIn struct {
	Question string   `json:"question"`
	Options  []string `json:"options" jsonschema:"2 to 8 button labels, each at most 40 characters"`
}

func (s *Server) askUser(ctx context.Context, req *mcp.CallToolRequest, in askUserIn) (*mcp.CallToolResult, any, error) {
	c, err := s.caller(req)
	if err != nil {
		return nil, nil, err
	}
	if err := s.kb.AskUser(ctx, c, in.Question, in.Options); err != nil {
		return nil, nil, err
	}
	return text("Question posted. Don't repeat it; reply NO_REPLY. The answer will arrive as an [event] message."), nil, nil
}

// WriteMCPConfig points pi at this server. The token is expanded by pi from each process's env.
func WriteMCPConfig(agentDir, url string) error {
	cfg := map[string]any{
		"mcpServers": map[string]any{
			ServerName: map[string]any{
				"url":      url,
				"headers":  map[string]string{"Authorization": "Bearer ${FAMILYBOT_TOKEN}"},
				"exposure": "direct",
			},
		},
	}
	b, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(agentDir, 0o700); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(agentDir, "mcp.json"), b, 0o600); err != nil {
		return fmt.Errorf("write mcp.json: %w", err)
	}
	return nil
}
