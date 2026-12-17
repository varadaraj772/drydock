// Package notify delivers bounded, non-blocking deployment notifications to
// encrypted generic, Discord, Slack and Telegram webhook targets.
package notify

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/varadaraj772/drydock/internal/db"
	"github.com/varadaraj772/drydock/internal/secrets"
)

// Supported target kinds.
const (
	KindGeneric  = "generic"
	KindDiscord  = "discord"
	KindSlack    = "slack"
	KindTelegram = "telegram"
)

// Deployment lifecycle events.
const (
	EventDeploySucceeded  = "deploy.succeeded"
	EventDeployFailed     = "deploy.failed"
	EventDeployRolledBack = "deploy.rolled_back"
	EventBackupFailed     = "backup.failed"
	EventTest             = "notification.test"
)

// Project identifies the application in a notification payload.
type Project struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Slug string `json:"slug"`
}

// Deployment identifies the deployment in a notification payload.
type Deployment struct {
	ID        string `json:"id"`
	Status    string `json:"status"`
	ImageRef  string `json:"image_ref,omitempty"`
	CommitSHA string `json:"commit_sha,omitempty"`
	Error     string `json:"error,omitempty"`
}

// Diagnostics is structured failure context for operators.
type Diagnostics struct {
	Stage       string `json:"stage,omitempty"`
	Error       string `json:"error,omitempty"`
	ContainerID string `json:"container_id,omitempty"`
	HostPort    int    `json:"host_port,omitempty"`
}

// Event is one outbound notification.
type Event struct {
	Name        string       `json:"event"`
	Timestamp   time.Time    `json:"timestamp"`
	Project     Project      `json:"project"`
	Deployment  Deployment   `json:"deployment"`
	Diagnostics *Diagnostics `json:"diagnostics,omitempty"`
}

// CreateInput describes a new target.
type CreateInput struct {
	Name    string
	Kind    string
	URL     string
	ChatID  string
	Enabled bool
}

// UpdateInput describes mutable target fields. Nil fields are unchanged.
type UpdateInput struct {
	Name    *string
	Kind    *string
	URL     *string
	ChatID  *string
	Enabled *bool
}

// Manager owns notification targets and delivery.
type Manager struct {
	DB      *db.DB
	Secrets *secrets.Manager
	HTTP    *http.Client
	Logger  *slog.Logger
	limit   chan struct{}

	mu     sync.Mutex
	root   context.Context
	ctx    context.Context
	cancel context.CancelFunc
	wg     sync.WaitGroup
	closed bool
}

// New builds a notification manager.
func New(database *db.DB, secretManager *secrets.Manager, client *http.Client, logger *slog.Logger) *Manager {
	if client == nil {
		client = &http.Client{Timeout: 8 * time.Second}
	}
	if logger == nil {
		logger = slog.Default()
	}
	deliveryCtx, cancel := context.WithCancel(context.Background())
	return &Manager{
		DB: database, Secrets: secretManager, HTTP: client, Logger: logger,
		limit: make(chan struct{}, 8), root: context.Background(),
		ctx: deliveryCtx, cancel: cancel,
	}
}

// SetRootContext ties background deliveries to daemon or command shutdown.
func (m *Manager) SetRootContext(ctx context.Context) {
	if m == nil || ctx == nil {
		return
	}
	m.mu.Lock()
	m.root = ctx
	m.mu.Unlock()
}

// Wait blocks until in-flight deliveries finish or their root context is
// canceled.
func (m *Manager) Wait() {
	if m == nil {
		return
	}
	m.wg.Wait()
}

// Close stops accepting new events and waits for in-flight deliveries.
func (m *Manager) Close() {
	if m == nil {
		return
	}
	m.mu.Lock()
	m.closed = true
	cancel := m.cancel
	m.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	m.wg.Wait()
	if m.HTTP != nil {
		m.HTTP.CloseIdleConnections()
	}
}

// ValidateKind rejects unknown target kinds.
func ValidateKind(kind string) error {
	switch kind {
	case KindGeneric, KindDiscord, KindSlack, KindTelegram:
		return nil
	default:
		return fmt.Errorf("notify: unsupported target kind %q", kind)
	}
}

func validateURL(raw string) error {
	parsed, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return fmt.Errorf("notify: invalid webhook url: %w", err)
	}
	if parsed.Scheme != "http" && parsed.Scheme != "https" {
		return errors.New("notify: webhook url must use http or https")
	}
	if parsed.Host == "" {
		return errors.New("notify: webhook url needs a host")
	}
	return nil
}

// Create validates and stores an encrypted target.
func (m *Manager) Create(ctx context.Context, in CreateInput) (*db.NotificationTarget, error) {
	name := strings.TrimSpace(in.Name)
	kind := strings.TrimSpace(in.Kind)
	if name == "" {
		return nil, errors.New("notify: name is required")
	}
	if err := ValidateKind(kind); err != nil {
		return nil, err
	}
	if err := validateURL(in.URL); err != nil {
		return nil, err
	}
	if kind == KindTelegram && strings.TrimSpace(in.ChatID) == "" {
		return nil, errors.New("notify: telegram targets require a chat id")
	}
	id := db.NewID("ntf")
	sealed, err := m.Secrets.SealInstance(
		secrets.NotificationURLSecretName(id), secrets.NotificationURLKind, []byte(in.URL),
	)
	if err != nil {
		return nil, err
	}
	record := &db.NotificationTarget{
		ID: id, Name: name, Kind: kind, URLEnc: sealed,
		ChatID: strings.TrimSpace(in.ChatID), Enabled: in.Enabled,
	}
	if err := m.DB.CreateNotificationTarget(ctx, record); err != nil {
		return nil, err
	}
	if err := m.Secrets.Refresh(ctx); err != nil {
		return nil, err
	}
	return record, nil
}

// Update changes a target. An empty URL keeps the existing secret.
func (m *Manager) Update(ctx context.Context, id string, in UpdateInput) (*db.NotificationTarget, error) {
	record, err := m.DB.GetNotificationTarget(ctx, id)
	if err != nil {
		return nil, err
	}
	if in.Name != nil {
		record.Name = strings.TrimSpace(*in.Name)
	}
	if in.Kind != nil {
		kind := strings.TrimSpace(*in.Kind)
		if err := ValidateKind(kind); err != nil {
			return nil, err
		}
		record.Kind = kind
	}
	if in.URL != nil && strings.TrimSpace(*in.URL) != "" {
		if err := validateURL(*in.URL); err != nil {
			return nil, err
		}
		sealed, err := m.Secrets.SealInstance(
			secrets.NotificationURLSecretName(record.ID), secrets.NotificationURLKind, []byte(*in.URL),
		)
		if err != nil {
			return nil, err
		}
		record.URLEnc = sealed
	}
	if in.ChatID != nil {
		record.ChatID = strings.TrimSpace(*in.ChatID)
	}
	if in.Enabled != nil {
		record.Enabled = *in.Enabled
	}
	if record.Kind == KindTelegram && record.ChatID == "" {
		return nil, errors.New("notify: telegram targets require a chat id")
	}
	if record.Name == "" {
		return nil, errors.New("notify: name is required")
	}
	if err := m.DB.UpdateNotificationTarget(ctx, record); err != nil {
		return nil, err
	}
	if err := m.Secrets.Refresh(ctx); err != nil {
		return nil, err
	}
	return record, nil
}

// Delete removes a target.
func (m *Manager) Delete(ctx context.Context, id string) error {
	if err := m.DB.DeleteNotificationTarget(ctx, id); err != nil {
		return err
	}
	return m.Secrets.Refresh(ctx)
}

// List returns all targets.
func (m *Manager) List(ctx context.Context) ([]db.NotificationTarget, error) {
	return m.DB.ListNotificationTargets(ctx)
}

// Get returns one target.
func (m *Manager) Get(ctx context.Context, id string) (*db.NotificationTarget, error) {
	return m.DB.GetNotificationTarget(ctx, id)
}

// Enqueue schedules delivery without blocking the deployment pipeline. When
// the bounded queue is saturated the event is dropped and logged.
func (m *Manager) Enqueue(event Event) {
	if m == nil {
		return
	}
	if event.Timestamp.IsZero() {
		event.Timestamp = time.Now().UTC()
	}
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return
	}
	root := m.root
	if root == nil {
		root = context.Background()
	}
	managerCtx := m.ctx
	if managerCtx == nil {
		managerCtx = context.Background()
	}
	m.wg.Add(1)
	m.mu.Unlock()
	select {
	case m.limit <- struct{}{}:
		go func() {
			defer m.wg.Done()
			defer func() { <-m.limit }()
			ctx, cancel := context.WithTimeout(root, 20*time.Second)
			defer cancel()
			stop := context.AfterFunc(managerCtx, cancel)
			defer stop()
			if err := m.Deliver(ctx, event); err != nil {
				m.Logger.Warn("notification delivery failed", "event", event.Name, "err", err)
			}
		}()
	default:
		m.wg.Done()
		m.Logger.Warn("notification queue is full; dropping event", "event", event.Name, "project", event.Project.Slug)
	}
}

// Deliver sends an event to every enabled target. Errors are aggregated.
func (m *Manager) Deliver(ctx context.Context, event Event) error {
	if m == nil || m.DB == nil || m.Secrets == nil {
		return nil
	}
	targets, err := m.DB.ListEnabledNotificationTargets(ctx)
	if err != nil {
		return err
	}
	var errs []error
	for i := range targets {
		if err := m.Send(ctx, &targets[i], event); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", targets[i].Name, err))
		}
	}
	return errors.Join(errs...)
}

// Test sends a synthetic event to one target.
func (m *Manager) Test(ctx context.Context, id string) error {
	target, err := m.DB.GetNotificationTarget(ctx, id)
	if err != nil {
		return err
	}
	event := Event{
		Name:      EventTest,
		Timestamp: time.Now().UTC(),
		Project:   Project{ID: "test", Name: "Drydock", Slug: "drydock"},
		Deployment: Deployment{
			ID: "test", Status: "TEST",
		},
	}
	return m.Send(ctx, target, event)
}

// Send delivers one event to one target.
func (m *Manager) Send(ctx context.Context, target *db.NotificationTarget, event Event) error {
	if target == nil {
		return errors.New("notify: target is required")
	}
	webhook, err := m.Secrets.OpenInstance(
		secrets.NotificationURLSecretName(target.ID), secrets.NotificationURLKind, target.URLEnc,
	)
	if err != nil {
		return err
	}
	payload, err := m.payload(target, event)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, string(webhook), bytes.NewReader(payload))
	if err != nil {
		return fmt.Errorf("notify: build request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "drydock-notify/1")
	resp, err := m.HTTP.Do(req)
	if err != nil {
		return fmt.Errorf("notify: post webhook: %w", err)
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4<<10))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("notify: webhook returned %d", resp.StatusCode)
	}
	return nil
}

func (m *Manager) payload(target *db.NotificationTarget, event Event) ([]byte, error) {
	redactor := m.Secrets.Redactor()
	event = redactEvent(redactor, event)
	switch target.Kind {
	case KindDiscord:
		return json.Marshal(map[string]string{"content": summary(event)})
	case KindSlack:
		return json.Marshal(map[string]string{"text": summary(event)})
	case KindTelegram:
		return json.Marshal(map[string]string{"chat_id": target.ChatID, "text": summary(event)})
	case KindGeneric:
		return json.Marshal(map[string]any{
			"event":       event.Name,
			"timestamp":   event.Timestamp,
			"project":     event.Project,
			"deployment":  event.Deployment,
			"diagnostics": event.Diagnostics,
		})
	default:
		return nil, fmt.Errorf("notify: unsupported target kind %q", target.Kind)
	}
}

func summary(event Event) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Drydock %s: %s (%s)", event.Name, event.Project.Name, event.Project.Slug)
	if event.Deployment.Status != "" {
		fmt.Fprintf(&b, " is %s", event.Deployment.Status)
	}
	if event.Deployment.ImageRef != "" {
		fmt.Fprintf(&b, " using %s", event.Deployment.ImageRef)
	}
	if event.Diagnostics != nil {
		if event.Diagnostics.Stage != "" {
			fmt.Fprintf(&b, " at stage %s", event.Diagnostics.Stage)
		}
		if event.Diagnostics.Error != "" {
			fmt.Fprintf(&b, ": %s", event.Diagnostics.Error)
		}
	} else if event.Deployment.Error != "" {
		fmt.Fprintf(&b, ": %s", event.Deployment.Error)
	}
	return b.String()
}

func redactEvent(redactor interface{ RedactString(string) string }, event Event) Event {
	event.Project.Name = redactor.RedactString(event.Project.Name)
	event.Project.Slug = redactor.RedactString(event.Project.Slug)
	event.Deployment.ImageRef = redactor.RedactString(event.Deployment.ImageRef)
	event.Deployment.CommitSHA = redactor.RedactString(event.Deployment.CommitSHA)
	event.Deployment.Error = redactor.RedactString(event.Deployment.Error)
	if event.Diagnostics != nil {
		diagnostics := *event.Diagnostics
		diagnostics.Error = redactor.RedactString(diagnostics.Error)
		event.Diagnostics = &diagnostics
	}
	return event
}
