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
	"github.com/leodnlv/family-bot/internal/store"
)

const ServerName = "familybot"

type CallerResolver interface {
	Caller(token string) (agent.Caller, bool)
}

type Server struct {
	store   *store.Store
	callers CallerResolver
	log     *slog.Logger
}

func New(st *store.Store, callers CallerResolver, log *slog.Logger) *Server {
	return &Server{store: st, callers: callers, log: log}
}

func (s *Server) Handler() http.Handler {
	srv := mcp.NewServer(&mcp.Implementation{Name: ServerName, Version: "0.1.0"}, nil)

	mcp.AddTool(srv, &mcp.Tool{
		Name:        "set_preference",
		Description: "Remember a personal preference for the person who sent the current message (e.g. key \"units\", value \"metric\"). An empty value removes the preference.",
	}, s.setPreference)

	return mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return srv }, nil)
}

func (s *Server) caller(req *mcp.CallToolRequest) (agent.Caller, error) {
	if req.Extra == nil {
		return agent.Caller{}, errors.New("missing request metadata")
	}
	token, ok := strings.CutPrefix(req.Extra.Header.Get("Authorization"), "Bearer ")
	if !ok {
		return agent.Caller{}, errors.New("missing bearer token")
	}
	c, ok := s.callers.Caller(token)
	if !ok {
		return agent.Caller{}, errors.New("unknown token")
	}
	return c, nil
}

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

func text(s string) *mcp.CallToolResult {
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: s}}}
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
