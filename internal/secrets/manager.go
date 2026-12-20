// Package secrets combines the encrypted database records with the in-memory
// redaction index. Plaintext only exists for the duration of a call or inside
// the redactor, never in config files or logs.
package secrets

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"sync"

	"github.com/varadaraj772/drydock/internal/crypto"
	"github.com/varadaraj772/drydock/internal/db"
	"github.com/varadaraj772/drydock/internal/redact"
)

var envKeyPattern = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// Manager owns encryption and the redaction index.
type Manager struct {
	mu       sync.Mutex
	store    *db.DB
	cipher   *crypto.Cipher
	redactor *redact.Redactor
}

// New builds a manager. Call Refresh before serving traffic so existing
// secrets are registered for redaction.
func New(store *db.DB, c *crypto.Cipher) *Manager {
	return &Manager{store: store, cipher: c, redactor: redact.New()}
}

// Redactor returns the shared streaming redactor.
func (m *Manager) Redactor() *redact.Redactor { return m.redactor }

// ValidateEnvKey rejects names Docker cannot accept in an Env slice.
func ValidateEnvKey(key string) error {
	if !envKeyPattern.MatchString(key) {
		return fmt.Errorf("secrets: invalid environment variable name %q", key)
	}
	return nil
}

// SetEnv encrypts and upserts a project environment variable.
func (m *Manager) SetEnv(ctx context.Context, projectID, key, value string, buildTime bool) error {
	if err := ValidateEnvKey(key); err != nil {
		return err
	}
	sealed, err := m.cipher.Seal([]byte(value), envAAD(projectID, key))
	if err != nil {
		return err
	}
	if err := m.store.PutEnvVar(ctx, projectID, key, sealed, buildTime); err != nil {
		return err
	}
	return m.refreshIndex(ctx)
}

// GetEnv decrypts one project variable.
func (m *Manager) GetEnv(ctx context.Context, projectID, key string) (string, error) {
	vars, err := m.store.ListEnvVars(ctx, projectID)
	if err != nil {
		return "", err
	}
	for _, v := range vars {
		if v.Key != key {
			continue
		}
		plain, err := m.cipher.Open(v.ValueEnc, envAAD(projectID, key))
		if err != nil {
			return "", fmt.Errorf("secrets: decrypt env %s: %w", key, err)
		}
		return string(plain), nil
	}
	return "", fmt.Errorf("%w: env var %s", db.ErrNotFound, key)
}

// Env is a decrypted environment variable.
type Env struct {
	Key       string
	Value     string
	BuildTime bool
}

// ListEnv decrypts every variable for a project, sorted by key.
func (m *Manager) ListEnv(ctx context.Context, projectID string) ([]Env, error) {
	rows, err := m.store.ListEnvVars(ctx, projectID)
	if err != nil {
		return nil, err
	}
	out := make([]Env, 0, len(rows))
	for _, v := range rows {
		plain, err := m.cipher.Open(v.ValueEnc, envAAD(projectID, v.Key))
		if err != nil {
			return nil, fmt.Errorf("secrets: decrypt env %s: %w", v.Key, err)
		}
		out = append(out, Env{Key: v.Key, Value: string(plain), BuildTime: v.IsBuildTime})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Key < out[j].Key })
	return out, nil
}

// RuntimeEnv returns only runtime variables, ready for docker create.
func (m *Manager) RuntimeEnv(ctx context.Context, projectID string) ([]string, error) {
	vars, err := m.ListEnv(ctx, projectID)
	if err != nil {
		return nil, err
	}
	out := make([]string, 0, len(vars))
	for _, v := range vars {
		if v.BuildTime {
			continue
		}
		out = append(out, v.Key+"="+v.Value)
	}
	return out, nil
}

// BuildEnv returns only build-time variables.
func (m *Manager) BuildEnv(ctx context.Context, projectID string) ([]string, error) {
	vars, err := m.ListEnv(ctx, projectID)
	if err != nil {
		return nil, err
	}
	out := make([]string, 0, len(vars))
	for _, v := range vars {
		if !v.BuildTime {
			continue
		}
		out = append(out, v.Key+"="+v.Value)
	}
	return out, nil
}

// DeleteEnv removes a variable and refreshes redaction.
func (m *Manager) DeleteEnv(ctx context.Context, projectID, key string) error {
	if err := m.store.DeleteEnvVar(ctx, projectID, key); err != nil {
		return err
	}
	return m.refreshIndex(ctx)
}

// ServicePasswordSecretName is the stable name for a database add-on password.
func ServicePasswordSecretName(serviceID string) string {
	return "service:" + serviceID + ":password"
}

// ServicePasswordKind is the AES-GCM associated-data kind for add-on passwords.
const ServicePasswordKind = "db_password"

// ProjectWebhookSecretName is the stable name for a project's push secret.
func ProjectWebhookSecretName(projectID string) string {
	return "project_webhook:" + projectID
}

// RegistryPasswordSecretName is the stable name for a registry password.
func RegistryPasswordSecretName(registryID string) string {
	return "registry:" + registryID + ":password"
}

// RegistryPasswordKind is the AES-GCM associated-data kind for registry passwords.
const RegistryPasswordKind = "registry_password"

// NotificationURLSecretName is the stable name for a notification webhook URL.
func NotificationURLSecretName(targetID string) string {
	return "notification:" + targetID + ":url"
}

// NotificationURLKind is the AES-GCM associated-data kind for webhook URLs.
const NotificationURLKind = "notification_url"

// Backup S3 secret names and AES-GCM associated-data kinds.
const (
	BackupS3AccessKeyName = "backup:s3:access_key"
	BackupS3AccessKeyKind = "s3_access_key"
	BackupS3SecretKeyName = "backup:s3:secret_key"
	BackupS3SecretKeyKind = "s3_secret_key"
)

// ServerSSHKeyName and ServerSSHKeyKind bind an SSH private key to one server.
const ServerSSHKeyKind = "server_ssh_key"

// ServerSSHKeyName is the stable secret name for a server SSH private key.
func ServerSSHKeyName(serverID string) string {
	return "server:" + serverID + ":ssh_key"
}

// PutInstanceSecret encrypts a named instance secret (GitHub PEM, tokens).
func (m *Manager) PutInstanceSecret(ctx context.Context, name, kind string, value []byte) error {
	if name == "" {
		return errors.New("secrets: instance secret name is required")
	}
	sealed, err := m.cipher.Seal(value, instanceAAD(name, kind))
	if err != nil {
		return err
	}
	if err := m.store.PutSecretMaterial(ctx, name, kind, sealed); err != nil {
		return err
	}
	return m.refreshIndex(ctx)
}

// GetInstanceSecret decrypts a named instance secret.
func (m *Manager) GetInstanceSecret(ctx context.Context, name string) ([]byte, error) {
	rec, err := m.store.GetSecretMaterial(ctx, name)
	if err != nil {
		return nil, err
	}
	plain, err := m.cipher.Open(rec.Ciphertext, instanceAAD(rec.Name, rec.Kind))
	if err != nil {
		return nil, fmt.Errorf("secrets: decrypt instance secret %s: %w", name, err)
	}
	return plain, nil
}

// SealInstance encrypts an instance secret and returns its envelope, for
// records stored outside the secrets table such as the GitHub App row.
func (m *Manager) SealInstance(name, kind string, value []byte) ([]byte, error) {
	return m.cipher.Seal(value, instanceAAD(name, kind))
}

// OpenInstance decrypts an instance-secret envelope.
func (m *Manager) OpenInstance(name, kind string, sealed []byte) ([]byte, error) {
	plain, err := m.cipher.Open(sealed, instanceAAD(name, kind))
	if err != nil {
		return nil, fmt.Errorf("secrets: decrypt instance secret %s: %w", name, err)
	}
	return plain, nil
}

// DeleteInstanceSecret removes a named instance secret.
func (m *Manager) DeleteInstanceSecret(ctx context.Context, name string) error {
	if err := m.store.DeleteSecretMaterial(ctx, name); err != nil {
		return err
	}
	return m.refreshIndex(ctx)
}

// Refresh rebuilds the redaction index from every encrypted record.
func (m *Manager) Refresh(ctx context.Context) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	values, err := m.collectValues(ctx)
	if err != nil {
		return err
	}
	m.redactor.SetSecrets(values)
	return nil
}

// NewRedactor returns an independent streaming redactor with the current
// secrets. Each build or container log stream gets its own instance.
func (m *Manager) NewRedactor(ctx context.Context) (*redact.Redactor, error) {
	values, err := m.collectValues(ctx)
	if err != nil {
		return nil, err
	}
	return redact.New(values...), nil
}

func (m *Manager) refreshIndex(ctx context.Context) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	values, err := m.collectValues(ctx)
	if err != nil {
		return err
	}
	m.redactor.SetSecrets(values)
	return nil
}

func (m *Manager) collectValues(ctx context.Context) ([]string, error) {
	materials, err := m.store.ListSecretMaterials(ctx)
	if err != nil {
		return nil, err
	}
	projects, err := m.store.ListProjects(ctx)
	if err != nil {
		return nil, err
	}
	var values []string
	for _, s := range materials {
		plain, err := m.cipher.Open(s.Ciphertext, instanceAAD(s.Name, s.Kind))
		if err != nil {
			return nil, fmt.Errorf("secrets: decrypt %s during refresh: %w", s.Name, err)
		}
		values = append(values, string(plain))
	}
	for _, p := range projects {
		vars, err := m.store.ListEnvVars(ctx, p.ID)
		if err != nil {
			return nil, err
		}
		for _, v := range vars {
			plain, err := m.cipher.Open(v.ValueEnc, envAAD(p.ID, v.Key))
			if err != nil {
				return nil, fmt.Errorf("secrets: decrypt env %s/%s during refresh: %w", p.ID, v.Key, err)
			}
			values = append(values, string(plain))
		}
		if len(p.WebhookSecretEnc) > 0 {
			plain, err := m.OpenInstance(ProjectWebhookSecretName(p.ID), "webhook_secret", p.WebhookSecretEnc)
			if err != nil {
				return nil, fmt.Errorf("secrets: decrypt webhook %s during refresh: %w", p.ID, err)
			}
			values = append(values, string(plain))
		}
	}
	services, err := m.store.ListServices(ctx)
	if err != nil {
		return nil, err
	}
	for _, svc := range services {
		plain, err := m.OpenInstance(ServicePasswordSecretName(svc.ID), ServicePasswordKind, svc.PasswordEnc)
		if err != nil {
			return nil, fmt.Errorf("secrets: decrypt service %s during refresh: %w", svc.ID, err)
		}
		values = append(values, string(plain))
	}
	registries, err := m.store.ListRegistries(ctx)
	if err != nil {
		return nil, err
	}
	for _, reg := range registries {
		plain, err := m.OpenInstance(RegistryPasswordSecretName(reg.ID), RegistryPasswordKind, reg.PasswordEnc)
		if err != nil {
			return nil, fmt.Errorf("secrets: decrypt registry %s during refresh: %w", reg.ID, err)
		}
		values = append(values, string(plain))
	}
	targets, err := m.store.ListNotificationTargets(ctx)
	if err != nil {
		return nil, err
	}
	for _, target := range targets {
		plain, err := m.OpenInstance(NotificationURLSecretName(target.ID), NotificationURLKind, target.URLEnc)
		if err != nil {
			return nil, fmt.Errorf("secrets: decrypt notification %s during refresh: %w", target.ID, err)
		}
		values = append(values, string(plain))
	}
	if backupCfg, err := m.store.GetBackupConfig(ctx); err == nil {
		if len(backupCfg.S3AccessKeyEnc) > 0 {
			plain, err := m.OpenInstance(BackupS3AccessKeyName, BackupS3AccessKeyKind, backupCfg.S3AccessKeyEnc)
			if err != nil {
				return nil, fmt.Errorf("secrets: decrypt backup s3 access key: %w", err)
			}
			values = append(values, string(plain))
		}
		if len(backupCfg.S3SecretKeyEnc) > 0 {
			plain, err := m.OpenInstance(BackupS3SecretKeyName, BackupS3SecretKeyKind, backupCfg.S3SecretKeyEnc)
			if err != nil {
				return nil, fmt.Errorf("secrets: decrypt backup s3 secret key: %w", err)
			}
			values = append(values, string(plain))
		}
	} else if !errors.Is(err, db.ErrNotFound) {
		return nil, fmt.Errorf("secrets: load backup config during refresh: %w", err)
	}
	if servers, err := m.store.ListServers(ctx); err == nil {
		for i := range servers {
			server := &servers[i]
			if len(server.SSHKeyEnc) == 0 {
				continue
			}
			plain, err := m.OpenInstance(ServerSSHKeyName(server.ID), ServerSSHKeyKind, server.SSHKeyEnc)
			if err != nil {
				return nil, fmt.Errorf("secrets: decrypt server %s ssh key: %w", server.ID, err)
			}
			values = append(values, string(plain))
		}
	} else {
		return nil, fmt.Errorf("secrets: load servers during refresh: %w", err)
	}
	if app, err := m.store.GetGitHubApp(ctx); err == nil {
		pemValue, err := m.OpenInstance("github_app_pem", "pem", app.PEMEnc)
		if err != nil {
			return nil, fmt.Errorf("secrets: decrypt github app pem: %w", err)
		}
		values = append(values, string(pemValue))
		webhookValue, err := m.OpenInstance("github_webhook_secret", "webhook_secret", app.WebhookSecretEnc)
		if err != nil {
			return nil, fmt.Errorf("secrets: decrypt github webhook secret: %w", err)
		}
		values = append(values, string(webhookValue))
		if len(app.ClientSecretEnc) > 0 {
			clientValue, err := m.OpenInstance("github_client_secret", "client_secret", app.ClientSecretEnc)
			if err != nil {
				return nil, fmt.Errorf("secrets: decrypt github client secret: %w", err)
			}
			values = append(values, string(clientValue))
		}
	} else if !errors.Is(err, db.ErrNotFound) {
		return nil, fmt.Errorf("secrets: load github app during refresh: %w", err)
	}
	return values, nil
}

// RedactedEnv returns the runtime env in KEY=value form after passing values
// through the redactor, for diagnostic output only.
func (m *Manager) RedactedEnv(ctx context.Context, projectID string) ([]string, error) {
	vars, err := m.RuntimeEnv(ctx, projectID)
	if err != nil {
		return nil, err
	}
	for i, v := range vars {
		vars[i] = m.redactor.RedactString(v)
	}
	return vars, nil
}

func envAAD(projectID, key string) string {
	return "drydock:v1:env|" + projectID + "|" + key
}

func instanceAAD(name, kind string) string {
	return "drydock:v1:secret|" + name + "|" + kind
}

// SplitPairs is a small helper for tests and the CLI.
func SplitPairs(pairs []string) map[string]string {
	out := make(map[string]string, len(pairs))
	for _, p := range pairs {
		k, v, ok := strings.Cut(p, "=")
		if !ok {
			continue
		}
		out[k] = v
	}
	return out
}
