package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

const serverColumns = `id, name, mode, host, ssh_port, ssh_user,
	ssh_key_encrypted, agent_token_hash, status, last_seen_at, created_at,
	ssh_known_hosts, ssh_host_fingerprint`

// CreateServer inserts one remote or local node record.
func (d *DB) CreateServer(ctx context.Context, s *Server) error {
	if s == nil {
		return errors.New("db: server is nil")
	}
	s.Name = strings.TrimSpace(s.Name)
	s.Mode = strings.TrimSpace(s.Mode)
	if s.Name == "" || s.Mode == "" {
		return errors.New("db: server name and mode are required")
	}
	switch s.Mode {
	case ServerModeLocal, ServerModeSSH, ServerModeAgent:
	default:
		return fmt.Errorf("db: unsupported server mode %q", s.Mode)
	}
	if s.ID == "" {
		s.ID = NewID("srv")
	}
	if s.SSHPort <= 0 {
		s.SSHPort = 22
	}
	if s.Status == "" {
		if s.Mode == ServerModeLocal {
			s.Status = ServerStatusOnline
		} else {
			s.Status = ServerStatusPending
		}
	}
	now := Now()
	if s.CreatedAt.IsZero() {
		s.CreatedAt = parseOrZero(now)
	}
	created := s.CreatedAt.UTC().Format(time.RFC3339Nano)
	lastSeen := ""
	if !s.LastSeenAt.IsZero() {
		lastSeen = s.LastSeenAt.UTC().Format(time.RFC3339Nano)
	}
	_, err := d.writer.ExecContext(ctx, `INSERT INTO servers
		(id, name, mode, host, ssh_port, ssh_user, ssh_key_encrypted,
		 agent_token_hash, status, last_seen_at, created_at,
		 ssh_known_hosts, ssh_host_fingerprint)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		s.ID, s.Name, s.Mode, strings.TrimSpace(s.Host), s.SSHPort,
		strings.TrimSpace(s.SSHUser), nullableBytes(s.SSHKeyEnc),
		nullableBytes(s.AgentTokenHash), s.Status, lastSeen, created,
		strings.TrimSpace(s.SSHKnownHosts), strings.TrimSpace(s.SSHHostFingerprint))
	if err != nil {
		return fmt.Errorf("db: create server: %w", err)
	}
	return nil
}

// GetServer returns a server by ID.
func (d *DB) GetServer(ctx context.Context, id string) (*Server, error) {
	row := d.reader.QueryRowContext(ctx, `SELECT `+serverColumns+` FROM servers WHERE id = ?`, id)
	return scanServer(row)
}

// GetServerByName returns a server by its unique name.
func (d *DB) GetServerByName(ctx context.Context, name string) (*Server, error) {
	row := d.reader.QueryRowContext(ctx, `SELECT `+serverColumns+` FROM servers WHERE name = ?`, name)
	return scanServer(row)
}

// GetServerByAgentTokenHash returns an agent-mode server matching a token hash.
func (d *DB) GetServerByAgentTokenHash(ctx context.Context, hash []byte) (*Server, error) {
	if len(hash) == 0 {
		return nil, fmt.Errorf("%w: server", ErrNotFound)
	}
	row := d.reader.QueryRowContext(ctx, `SELECT `+serverColumns+`
		FROM servers WHERE agent_token_hash = ? AND mode = ? LIMIT 1`, hash, ServerModeAgent)
	return scanServer(row)
}

// ListServers returns servers with the local node first.
func (d *DB) ListServers(ctx context.Context) ([]Server, error) {
	rows, err := d.reader.QueryContext(ctx, `SELECT `+serverColumns+`
		FROM servers ORDER BY CASE WHEN id = 'local' THEN 0 ELSE 1 END, name`)
	if err != nil {
		return nil, fmt.Errorf("db: list servers: %w", err)
	}
	defer rows.Close()
	var out []Server
	for rows.Next() {
		server, err := scanServer(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *server)
	}
	return out, rows.Err()
}

// UpdateServerStatus records status and an optional last-seen timestamp.
func (d *DB) UpdateServerStatus(ctx context.Context, id, status string, lastSeen time.Time) error {
	if _, err := d.GetServer(ctx, id); err != nil {
		return err
	}
	var err error
	if lastSeen.IsZero() {
		_, err = d.writer.ExecContext(ctx, `UPDATE servers SET status = ? WHERE id = ?`, status, id)
	} else {
		_, err = d.writer.ExecContext(ctx, `UPDATE servers SET status = ?, last_seen_at = ? WHERE id = ?`,
			status, lastSeen.UTC().Format(time.RFC3339Nano), id)
	}
	if err != nil {
		return fmt.Errorf("db: update server status: %w", err)
	}
	return nil
}

// DeleteServer removes a server record.
func (d *DB) DeleteServer(ctx context.Context, id string) error {
	if id == "local" {
		return errors.New("db: default local server cannot be deleted")
	}
	res, err := d.writer.ExecContext(ctx, `DELETE FROM servers WHERE id = ?`, id)
	if err != nil {
		return fmt.Errorf("db: delete server: %w", err)
	}
	return requireAffected(res, "server", id)
}

// CountProjectsByServer reports how many projects are assigned to a server.
func (d *DB) CountProjectsByServer(ctx context.Context, serverID string) (int, error) {
	var count int
	if err := d.reader.QueryRowContext(ctx, `SELECT COUNT(1) FROM projects
		WHERE COALESCE(NULLIF(server_id, ''), 'local') = ?`, serverID).Scan(&count); err != nil {
		return 0, fmt.Errorf("db: count projects for server: %w", err)
	}
	return count, nil
}

func scanServer(row interface{ Scan(...any) error }) (*Server, error) {
	var s Server
	var lastSeen, created string
	err := row.Scan(&s.ID, &s.Name, &s.Mode, &s.Host, &s.SSHPort, &s.SSHUser,
		&s.SSHKeyEnc, &s.AgentTokenHash, &s.Status, &lastSeen, &created,
		&s.SSHKnownHosts, &s.SSHHostFingerprint)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("%w: server", ErrNotFound)
	}
	if err != nil {
		return nil, fmt.Errorf("db: scan server: %w", err)
	}
	if s.SSHKeyEnc == nil {
		s.SSHKeyEnc = []byte{}
	}
	if s.AgentTokenHash == nil {
		s.AgentTokenHash = []byte{}
	}
	s.LastSeenAt = parseOrZero(lastSeen)
	s.CreatedAt = parseOrZero(created)
	return &s, nil
}
