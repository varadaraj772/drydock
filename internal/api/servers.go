package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/gorilla/websocket"

	"github.com/varadaraj772/drydock/internal/db"
	"github.com/varadaraj772/drydock/internal/node"
	"github.com/varadaraj772/drydock/internal/secrets"
)

type serverDTO struct {
	ID                   string     `json:"id"`
	Name                 string     `json:"name"`
	Mode                 string     `json:"mode"`
	Host                 string     `json:"host,omitempty"`
	SSHPort              int        `json:"ssh_port,omitempty"`
	SSHUser              string     `json:"ssh_user,omitempty"`
	Status               string     `json:"status"`
	LastSeenAt           *time.Time `json:"last_seen_at,omitempty"`
	CreatedAt            time.Time  `json:"created_at"`
	SSHKeyConfigured     bool       `json:"ssh_key_configured"`
	AgentTokenConfigured bool       `json:"agent_token_configured"`
}

func serverDTOFrom(server *db.Server) serverDTO {
	if server == nil {
		return serverDTO{}
	}
	dto := serverDTO{
		ID: server.ID, Name: server.Name, Mode: server.Mode,
		Host: server.Host, SSHPort: server.SSHPort, SSHUser: server.SSHUser,
		Status: server.Status, CreatedAt: server.CreatedAt,
		SSHKeyConfigured:     len(server.SSHKeyEnc) > 0,
		AgentTokenConfigured: len(server.AgentTokenHash) > 0,
	}
	if !server.LastSeenAt.IsZero() {
		t := server.LastSeenAt
		dto.LastSeenAt = &t
	}
	return dto
}

func (s *Server) handleListServers(w http.ResponseWriter, r *http.Request) {
	servers, err := s.db.ListServers(r.Context())
	if err != nil {
		s.serverError(w, err)
		return
	}
	out := make([]serverDTO, 0, len(servers))
	for i := range servers {
		out = append(out, serverDTOFrom(&servers[i]))
	}
	writeJSON(w, http.StatusOK, map[string]any{"servers": out})
}

type serverCreateRequest struct {
	Name               string `json:"name"`
	Mode               string `json:"mode"`
	Host               string `json:"host"`
	SSHPort            int    `json:"ssh_port"`
	SSHUser            string `json:"ssh_user"`
	SSHKey             string `json:"ssh_key"`
	SSHKnownHosts      string `json:"ssh_known_hosts"`
	SSHHostFingerprint string `json:"ssh_host_fingerprint"`
}

func (s *Server) handleCreateServer(w http.ResponseWriter, r *http.Request) {
	var req serverCreateRequest
	if err := decodeJSON(r, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	name := strings.TrimSpace(req.Name)
	mode := strings.ToLower(strings.TrimSpace(req.Mode))
	if name == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "name is required"})
		return
	}
	if mode != db.ServerModeSSH && mode != db.ServerModeAgent {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "mode must be ssh or agent"})
		return
	}
	id := db.NewID("srv")
	server := &db.Server{
		ID: id, Name: name, Mode: mode, SSHPort: req.SSHPort,
		Host: strings.TrimSpace(req.Host), SSHUser: strings.TrimSpace(req.SSHUser),
		SSHKnownHosts:      strings.TrimSpace(req.SSHKnownHosts),
		SSHHostFingerprint: strings.TrimSpace(req.SSHHostFingerprint),
		Status:             db.ServerStatusPending,
	}
	var joinToken string
	switch mode {
	case db.ServerModeSSH:
		if server.SSHPort <= 0 {
			server.SSHPort = 22
		}
		if server.SSHPort > 65535 {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "ssh_port must be between 1 and 65535"})
			return
		}
		if server.Host == "" || server.SSHUser == "" {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "host and ssh_user are required for SSH servers"})
			return
		}
		if strings.TrimSpace(req.SSHKey) == "" {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "ssh_key is required for SSH servers"})
			return
		}
		sealed, err := s.secrets.SealInstance(
			secrets.ServerSSHKeyName(id), secrets.ServerSSHKeyKind, []byte(req.SSHKey),
		)
		if err != nil {
			s.serverError(w, err)
			return
		}
		server.SSHKeyEnc = sealed
	case db.ServerModeAgent:
		token, hash, err := node.GenerateJoinToken()
		if err != nil {
			s.serverError(w, err)
			return
		}
		server.AgentTokenHash = hash
		joinToken = token
	}
	if err := s.db.CreateServer(r.Context(), server); err != nil {
		if strings.Contains(strings.ToLower(err.Error()), "unique") {
			writeJSON(w, http.StatusConflict, map[string]string{"error": "server name already exists"})
			return
		}
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	if mode == db.ServerModeSSH {
		if err := s.secrets.Refresh(r.Context()); err != nil {
			s.log.Warn("refresh redaction after server SSH key failed", "server", server.ID, "err", err)
		}
	}
	response := map[string]any{"server": serverDTOFrom(server)}
	if mode == db.ServerModeAgent {
		base := strings.TrimRight(s.baseURL(r), "/")
		response["join_token"] = joinToken
		response["join_command"] = fmt.Sprintf("drydock agent --join %s --control-plane %s", joinToken, base)
	}
	writeJSON(w, http.StatusCreated, response)
}

func (s *Server) handleDeleteServer(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	server, err := s.db.GetServer(r.Context(), id)
	if err != nil {
		if errors.Is(err, db.ErrNotFound) {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "server not found"})
			return
		}
		s.serverError(w, err)
		return
	}
	if server.ID == db.ServerModeLocal || server.Mode == db.ServerModeLocal {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "default local server cannot be removed"})
		return
	}
	count, err := s.db.CountProjectsByServer(r.Context(), server.ID)
	if err != nil {
		s.serverError(w, err)
		return
	}
	if count > 0 {
		writeJSON(w, http.StatusConflict, map[string]string{
			"error": fmt.Sprintf("server %s still has %d assigned projects; reassign or delete them before removal", server.Name, count),
		})
		return
	}
	if s.nodes != nil {
		if err := s.nodes.Remove(server.ID); err != nil {
			s.log.Warn("close server node client failed", "server", server.ID, "err", err)
		}
	}
	if err := s.db.DeleteServer(r.Context(), server.ID); err != nil {
		s.serverError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleAgentConnect(w http.ResponseWriter, r *http.Request) {
	token := ""
	if header := strings.TrimSpace(r.Header.Get("Authorization")); header != "" {
		parts := strings.Fields(header)
		if len(parts) == 2 && strings.EqualFold(parts[0], "Bearer") {
			token = parts[1]
		}
	}
	if token == "" {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "bearer join token is required"})
		return
	}
	server, err := s.db.GetServerByAgentTokenHash(r.Context(), node.HashJoinToken(token))
	if err != nil {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "invalid join token"})
		return
	}
	if server.Mode != db.ServerModeAgent {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "invalid join token"})
		return
	}
	if s.nodes == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "node manager is not configured"})
		return
	}
	upgrader := websocket.Upgrader{
		HandshakeTimeout: 10 * time.Second,
		CheckOrigin:      func(*http.Request) bool { return true },
	}
	ws, err := upgrader.Upgrade(w, r, nil)
	if err != nil {
		s.log.Warn("agent websocket upgrade failed", "server", server.ID, "err", err)
		return
	}
	conn := node.NewWebSocketConn(ws)
	agent, session, err := node.NewAgentNodeConn(conn, server.ID, server.Name)
	if err != nil {
		_ = ws.Close()
		s.log.Warn("agent yamux session failed", "server", server.ID, "err", err)
		return
	}
	s.nodes.Register(server.ID, agent)
	now := time.Now().UTC()
	onlineCtx, onlineCancel := context.WithTimeout(context.Background(), 5*time.Second)
	if err := s.db.UpdateServerStatus(onlineCtx, server.ID, db.ServerStatusOnline, now); err != nil {
		s.log.Warn("record agent online failed", "server", server.ID, "err", err)
	}
	onlineCancel()
	<-session.CloseChan()
	if s.nodes.Unregister(server.ID, agent) {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		_ = s.db.UpdateServerStatus(ctx, server.ID, db.ServerStatusOffline, time.Now().UTC())
		cancel()
	}
	_ = agent.Close()
}
