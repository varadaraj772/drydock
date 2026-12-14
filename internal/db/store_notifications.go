package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
)

const notificationColumns = `id, name, kind, url_enc, chat_id, enabled, created_at, updated_at`

// CreateNotificationTarget inserts an encrypted outbound webhook target.
func (d *DB) CreateNotificationTarget(ctx context.Context, t *NotificationTarget) error {
	if t == nil {
		return errors.New("db: notification target is nil")
	}
	t.Name = strings.TrimSpace(t.Name)
	t.Kind = strings.TrimSpace(t.Kind)
	if t.Name == "" || t.Kind == "" {
		return errors.New("db: notification name and kind are required")
	}
	if len(t.URLEnc) == 0 {
		return errors.New("db: notification url ciphertext is empty")
	}
	if t.ID == "" {
		t.ID = NewID("ntf")
	}
	now := Now()
	t.CreatedAt = parseOrZero(now)
	t.UpdatedAt = parseOrZero(now)
	_, err := d.writer.ExecContext(ctx, `INSERT INTO notification_targets
		(id, name, kind, url_enc, chat_id, enabled, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		t.ID, t.Name, t.Kind, t.URLEnc, t.ChatID, boolInt(t.Enabled), now, now)
	if err != nil {
		return fmt.Errorf("db: create notification target: %w", err)
	}
	return nil
}

// GetNotificationTarget returns a target by ID.
func (d *DB) GetNotificationTarget(ctx context.Context, id string) (*NotificationTarget, error) {
	row := d.reader.QueryRowContext(ctx, `SELECT `+notificationColumns+` FROM notification_targets WHERE id = ?`, id)
	return scanNotificationTarget(row)
}

// ListNotificationTargets returns all targets ordered by name.
func (d *DB) ListNotificationTargets(ctx context.Context) ([]NotificationTarget, error) {
	rows, err := d.reader.QueryContext(ctx, `SELECT `+notificationColumns+` FROM notification_targets ORDER BY name`)
	if err != nil {
		return nil, fmt.Errorf("db: list notification targets: %w", err)
	}
	defer rows.Close()
	var out []NotificationTarget
	for rows.Next() {
		t, err := scanNotificationTarget(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *t)
	}
	return out, rows.Err()
}

// ListEnabledNotificationTargets returns targets eligible for delivery.
func (d *DB) ListEnabledNotificationTargets(ctx context.Context) ([]NotificationTarget, error) {
	rows, err := d.reader.QueryContext(ctx, `SELECT `+notificationColumns+`
		FROM notification_targets WHERE enabled = 1 ORDER BY name`)
	if err != nil {
		return nil, fmt.Errorf("db: list enabled notification targets: %w", err)
	}
	defer rows.Close()
	var out []NotificationTarget
	for rows.Next() {
		t, err := scanNotificationTarget(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *t)
	}
	return out, rows.Err()
}

// UpdateNotificationTarget persists mutable target fields.
func (d *DB) UpdateNotificationTarget(ctx context.Context, t *NotificationTarget) error {
	if t == nil || t.ID == "" {
		return errors.New("db: notification target id is required")
	}
	now := Now()
	res, err := d.writer.ExecContext(ctx, `UPDATE notification_targets SET
		name = ?, kind = ?, url_enc = ?, chat_id = ?, enabled = ?, updated_at = ? WHERE id = ?`,
		t.Name, t.Kind, t.URLEnc, t.ChatID, boolInt(t.Enabled), now, t.ID)
	if err != nil {
		return fmt.Errorf("db: update notification target: %w", err)
	}
	if err := requireAffected(res, "notification target", t.ID); err != nil {
		return err
	}
	t.UpdatedAt = parseOrZero(now)
	return nil
}

// DeleteNotificationTarget removes a target.
func (d *DB) DeleteNotificationTarget(ctx context.Context, id string) error {
	res, err := d.writer.ExecContext(ctx, `DELETE FROM notification_targets WHERE id = ?`, id)
	if err != nil {
		return fmt.Errorf("db: delete notification target: %w", err)
	}
	return requireAffected(res, "notification target", id)
}

func scanNotificationTarget(row interface{ Scan(...any) error }) (*NotificationTarget, error) {
	var t NotificationTarget
	var enabled int
	var created, updated string
	err := row.Scan(&t.ID, &t.Name, &t.Kind, &t.URLEnc, &t.ChatID, &enabled, &created, &updated)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("%w: notification target", ErrNotFound)
	}
	if err != nil {
		return nil, fmt.Errorf("db: scan notification target: %w", err)
	}
	t.Enabled = enabled != 0
	t.CreatedAt = parseOrZero(created)
	t.UpdatedAt = parseOrZero(updated)
	return &t, nil
}
