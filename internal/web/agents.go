package web

import (
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/EntropicEquanimity/BlondieBuilder/internal/agent"
)

// The Agents page: API keys for AI agents (MCP) and how to connect them.

func (s *Server) mcpURL() string {
	addr := s.Addr
	if addr == "" {
		addr = "127.0.0.1:7420"
	}
	return "http://" + addr + "/mcp"
}

func (s *Server) agentsPage(w http.ResponseWriter, r *http.Request) { s.renderAgents(w, r, "", "") }

func (s *Server) renderAgents(w http.ResponseWriter, r *http.Request, newName, newKey string) {
	keys, _ := s.Store.ListAgentKeys()
	data := map[string]any{"Keys": keys, "URL": s.mcpURL(), "CLIAgent": agent.CLIAgent, "NewName": newName, "NewKey": newKey}
	if newKey != "" {
		data["ClaudeCmd"] = fmt.Sprintf(`claude mcp add --transport http blondiebuilder %s --header "Authorization: Bearer %s"`, s.mcpURL(), newKey)
		data["JSONConfig"] = fmt.Sprintf(`{"mcpServers":{"blondiebuilder":{"type":"http","url":"%s","headers":{"Authorization":"Bearer %s"}}}}`, s.mcpURL(), newKey)
	}
	s.render(w, r, "agents", "Agents", "agents", data)
}

func (s *Server) agentCreate(w http.ResponseWriter, r *http.Request) {
	if !humanOnly(w, r) {
		return
	}
	if !isLoopback(r) {
		http.Error(w, "agent keys can only be made on the PC running BlondieBuilder", http.StatusForbidden)
		return
	}
	name := strings.TrimSpace(r.FormValue("name"))
	key, err := agent.CreateKey(s.Store, name)
	if err != nil {
		redirectErr(w, r, "/agents", err)
		return
	}
	s.Store.Audit(actor(r), "create agent key", 0, name)
	w.Header().Set("Cache-Control", "no-store") // the key is on this page only once
	s.renderAgents(w, r, name, key)
}

func (s *Server) agentDelete(w http.ResponseWriter, r *http.Request) {
	if !humanOnly(w, r) {
		return
	}
	if !isLoopback(r) {
		http.Error(w, "agent keys can only be revoked on the PC running BlondieBuilder", http.StatusForbidden)
		return
	}
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	s.Store.DeleteAgentKey(id)
	s.Store.Audit(actor(r), "revoke agent key", 0, r.FormValue("name"))
	redirect(w, r, "/agents", "Key revoked")
}
