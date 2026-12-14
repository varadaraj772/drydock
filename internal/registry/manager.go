// Package registry stores encrypted container registry credentials and builds
// Docker registry authentication headers for authenticated image pulls.
package registry

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"strings"

	"github.com/varadaraj772/drydock/internal/db"
	"github.com/varadaraj772/drydock/internal/secrets"
)

// Manager owns registry credentials.
type Manager struct {
	DB      *db.DB
	Secrets *secrets.Manager
}

// New builds a registry manager.
func New(database *db.DB, secretManager *secrets.Manager) *Manager {
	return &Manager{DB: database, Secrets: secretManager}
}

// CreateInput describes a new registry credential.
type CreateInput struct {
	Name     string
	Host     string
	Username string
	Password string
}

// UpdateInput describes mutable registry fields. Nil fields are unchanged.
type UpdateInput struct {
	Name     *string
	Host     *string
	Username *string
	Password *string
}

// NormalizeHost strips a scheme and path from a registry host.
func NormalizeHost(raw string) (string, error) {
	host := strings.TrimSpace(raw)
	host = strings.TrimPrefix(host, "https://")
	host = strings.TrimPrefix(host, "http://")
	host = strings.TrimSuffix(host, "/")
	if i := strings.IndexByte(host, '/'); i >= 0 {
		host = host[:i]
	}
	if host == "" {
		return "", errors.New("registry: host is required")
	}
	if strings.ContainsAny(host, " \t\r\n") {
		return "", errors.New("registry: host cannot contain whitespace")
	}
	if h, _, err := net.SplitHostPort(host); err == nil && h == "" {
		return "", errors.New("registry: host is invalid")
	}
	return strings.ToLower(host), nil
}

// Create validates and stores an encrypted registry credential.
func (m *Manager) Create(ctx context.Context, in CreateInput) (*db.Registry, error) {
	name := strings.TrimSpace(in.Name)
	if name == "" {
		return nil, errors.New("registry: name is required")
	}
	host, err := NormalizeHost(in.Host)
	if err != nil {
		return nil, err
	}
	if in.Password == "" {
		return nil, errors.New("registry: password is required")
	}
	id := db.NewID("reg")
	sealed, err := m.Secrets.SealInstance(
		secrets.RegistryPasswordSecretName(id), secrets.RegistryPasswordKind, []byte(in.Password),
	)
	if err != nil {
		return nil, err
	}
	record := &db.Registry{
		ID: id, Name: name, Host: host, Username: strings.TrimSpace(in.Username), PasswordEnc: sealed,
	}
	if err := m.DB.CreateRegistry(ctx, record); err != nil {
		return nil, err
	}
	if err := m.Secrets.Refresh(ctx); err != nil {
		return nil, err
	}
	return record, nil
}

// Update changes a credential. An empty password keeps the existing secret.
func (m *Manager) Update(ctx context.Context, id string, in UpdateInput) (*db.Registry, error) {
	record, err := m.DB.GetRegistry(ctx, id)
	if err != nil {
		return nil, err
	}
	if in.Name != nil {
		record.Name = strings.TrimSpace(*in.Name)
	}
	if in.Host != nil {
		host, err := NormalizeHost(*in.Host)
		if err != nil {
			return nil, err
		}
		record.Host = host
	}
	if in.Username != nil {
		record.Username = strings.TrimSpace(*in.Username)
	}
	if in.Password != nil && *in.Password != "" {
		sealed, err := m.Secrets.SealInstance(
			secrets.RegistryPasswordSecretName(record.ID), secrets.RegistryPasswordKind, []byte(*in.Password),
		)
		if err != nil {
			return nil, err
		}
		record.PasswordEnc = sealed
	}
	if record.Name == "" || record.Host == "" {
		return nil, errors.New("registry: name and host are required")
	}
	if err := m.DB.UpdateRegistry(ctx, record); err != nil {
		return nil, err
	}
	if err := m.Secrets.Refresh(ctx); err != nil {
		return nil, err
	}
	return record, nil
}

// Delete removes a credential.
func (m *Manager) Delete(ctx context.Context, id string) error {
	if err := m.DB.DeleteRegistry(ctx, id); err != nil {
		return err
	}
	return m.Secrets.Refresh(ctx)
}

// List returns every credential.
func (m *Manager) List(ctx context.Context) ([]db.Registry, error) {
	return m.DB.ListRegistries(ctx)
}

// Get returns one credential.
func (m *Manager) Get(ctx context.Context, id string) (*db.Registry, error) {
	return m.DB.GetRegistry(ctx, id)
}

// AuthHeader returns the base64 Docker RegistryAuth payload for a credential.
func (m *Manager) AuthHeader(ctx context.Context, id string) (string, error) {
	record, err := m.DB.GetRegistry(ctx, id)
	if err != nil {
		return "", err
	}
	password, err := m.Secrets.OpenInstance(
		secrets.RegistryPasswordSecretName(record.ID), secrets.RegistryPasswordKind, record.PasswordEnc,
	)
	if err != nil {
		return "", err
	}
	payload, err := json.Marshal(map[string]string{
		"username":      record.Username,
		"password":      string(password),
		"serveraddress": record.Host,
	})
	if err != nil {
		return "", fmt.Errorf("registry: encode auth: %w", err)
	}
	return base64.StdEncoding.EncodeToString(payload), nil
}

// AuthForProject returns the registry auth header for a project, or an empty
// string when the project has no registry credential.
func (m *Manager) AuthForProject(ctx context.Context, project *db.Project) (string, error) {
	if project == nil || strings.TrimSpace(project.RegistryID) == "" {
		return "", nil
	}
	return m.AuthHeader(ctx, project.RegistryID)
}
