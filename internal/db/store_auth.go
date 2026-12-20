package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

// CreateUser inserts a dashboard account with an already hashed password.
func (d *DB) CreateUser(ctx context.Context, email, name, passwordHash, role string) (*User, error) {
	email = strings.ToLower(strings.TrimSpace(email))
	if email == "" {
		return nil, errors.New("db: user email is required")
	}
	if role == "" {
		role = "member"
	}
	now := Now()
	u := &User{
		ID:           NewID("usr"),
		Email:        email,
		Name:         name,
		Role:         role,
		PasswordHash: passwordHash,
		CreatedAt:    parseOrZero(now),
		UpdatedAt:    parseOrZero(now),
	}
	_, err := d.writer.ExecContext(ctx, `INSERT INTO users
		(id, email, name, role, password_hash, github_id, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, NULL, ?, ?)`,
		u.ID, u.Email, u.Name, u.Role, u.PasswordHash, now, now)
	if err != nil {
		return nil, fmt.Errorf("db: create user: %w", err)
	}
	return u, nil
}

const userColumns = `id, email, name, role, password_hash, github_id, created_at, updated_at`

// GetUser returns a user by ID.
func (d *DB) GetUser(ctx context.Context, id string) (*User, error) {
	row := d.reader.QueryRowContext(ctx, `SELECT `+userColumns+` FROM users WHERE id = ?`, id)
	return scanUser(row)
}

// GetUserByEmail returns a user by normalized email.
func (d *DB) GetUserByEmail(ctx context.Context, email string) (*User, error) {
	row := d.reader.QueryRowContext(ctx, `SELECT `+userColumns+` FROM users WHERE email = ?`,
		strings.ToLower(strings.TrimSpace(email)))
	return scanUser(row)
}

// ListUsers returns dashboard accounts ordered by creation time.
func (d *DB) ListUsers(ctx context.Context) ([]User, error) {
	rows, err := d.reader.QueryContext(ctx, `SELECT `+userColumns+` FROM users ORDER BY created_at`)
	if err != nil {
		return nil, fmt.Errorf("db: list users: %w", err)
	}
	defer rows.Close()
	var out []User
	for rows.Next() {
		user, err := scanUser(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *user)
	}
	return out, rows.Err()
}

// CountUsers returns the number of dashboard accounts.
func (d *DB) CountUsers(ctx context.Context) (int, error) {
	var n int
	if err := d.reader.QueryRowContext(ctx, `SELECT COUNT(*) FROM users`).Scan(&n); err != nil {
		return 0, fmt.Errorf("db: count users: %w", err)
	}
	return n, nil
}

// CreateSession persists a hashed session token.
func (d *DB) CreateSession(ctx context.Context, userID string, tokenHash []byte, expiresAt time.Time) (*Session, error) {
	now := Now()
	s := &Session{
		ID:        NewID("ses"),
		UserID:    userID,
		TokenHash: append([]byte(nil), tokenHash...),
		ExpiresAt: expiresAt,
		CreatedAt: parseOrZero(now),
	}
	_, err := d.writer.ExecContext(ctx, `INSERT INTO sessions
		(id, user_id, token_hash, expires_at, created_at) VALUES (?, ?, ?, ?, ?)`,
		s.ID, s.UserID, s.TokenHash, expiresAt.UTC().Format(time.RFC3339Nano), now)
	if err != nil {
		return nil, fmt.Errorf("db: create session: %w", err)
	}
	return s, nil
}

// GetSessionUser resolves a valid session token hash to a user.
func (d *DB) GetSessionUser(ctx context.Context, tokenHash []byte) (*User, error) {
	row := d.reader.QueryRowContext(ctx, `SELECT u.id, u.email, u.name, u.role, u.password_hash,
		u.github_id, u.created_at, u.updated_at
		FROM sessions s JOIN users u ON u.id = s.user_id
		WHERE s.token_hash = ? AND s.expires_at > ?`,
		tokenHash, Now())
	return scanUser(row)
}

// DeleteSession removes a session by token hash.
func (d *DB) DeleteSession(ctx context.Context, tokenHash []byte) error {
	_, err := d.writer.ExecContext(ctx, `DELETE FROM sessions WHERE token_hash = ?`, tokenHash)
	if err != nil {
		return fmt.Errorf("db: delete session: %w", err)
	}
	return nil
}

// DeleteExpiredSessions clears stale sessions.
func (d *DB) DeleteExpiredSessions(ctx context.Context) error {
	_, err := d.writer.ExecContext(ctx, `DELETE FROM sessions WHERE expires_at <= ?`, Now())
	if err != nil {
		return fmt.Errorf("db: delete expired sessions: %w", err)
	}
	return nil
}

func scanUser(row interface{ Scan(...any) error }) (*User, error) {
	var u User
	var githubID sql.NullInt64
	var created, updated string
	err := row.Scan(&u.ID, &u.Email, &u.Name, &u.Role, &u.PasswordHash, &githubID, &created, &updated)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("%w: user", ErrNotFound)
	}
	if err != nil {
		return nil, fmt.Errorf("db: scan user: %w", err)
	}
	if githubID.Valid {
		id := githubID.Int64
		u.GitHubID = &id
	}
	u.CreatedAt = parseOrZero(created)
	u.UpdatedAt = parseOrZero(updated)
	return &u, nil
}
