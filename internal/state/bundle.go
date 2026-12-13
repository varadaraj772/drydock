package state

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"sort"

	"github.com/varadaraj772/drydock/internal/crypto"
	"github.com/varadaraj772/drydock/internal/db"
	"github.com/varadaraj772/drydock/internal/secrets"
)

// BundleVersion is the encrypted secret bundle schema version.
const BundleVersion = 1

const bundleAAD = "drydock:export:v1"

// SecretBundle carries decrypted secret values for one export. It must only be
// serialised after encryption.
type SecretBundle struct {
	Version   int              `json:"version"`
	Env       []BundleEnv      `json:"env,omitempty"`
	Instance  []BundleSecret   `json:"instance,omitempty"`
	GitHubApp *BundleGitHubApp `json:"github_app,omitempty"`
}

// BundleGitHubApp carries the instance GitHub App credentials. Binary values
// are base64 encoded before the bundle itself is encrypted.
type BundleGitHubApp struct {
	AppID         int64  `json:"app_id"`
	Slug          string `json:"slug"`
	ClientID      string `json:"client_id,omitempty"`
	PEM           string `json:"pem"`
	WebhookSecret string `json:"webhook_secret"`
	ClientSecret  string `json:"client_secret,omitempty"`
}

// BundleEnv is one project environment variable.
type BundleEnv struct {
	ProjectID string `json:"project_id"`
	Key       string `json:"key"`
	Value     string `json:"value"`
	BuildTime bool   `json:"build_time"`
}

// BundleSecret is one instance secret. Value is base64 encoded.
type BundleSecret struct {
	Name  string `json:"name"`
	Kind  string `json:"kind"`
	Value string `json:"value"`
}

// ExportBundle decrypts every project env var and instance secret for export.
func ExportBundle(ctx context.Context, database *db.DB, manager *secrets.Manager) (SecretBundle, error) {
	if database == nil || manager == nil {
		return SecretBundle{}, errors.New("state: database and secret manager are required")
	}
	projects, err := database.ListProjects(ctx)
	if err != nil {
		return SecretBundle{}, err
	}
	sort.Slice(projects, func(i, j int) bool { return projects[i].ID < projects[j].ID })

	bundle := SecretBundle{Version: BundleVersion}
	for _, p := range projects {
		vars, err := manager.ListEnv(ctx, p.ID)
		if err != nil {
			return SecretBundle{}, fmt.Errorf("state: export env for %s: %w", p.Slug, err)
		}
		for _, v := range vars {
			bundle.Env = append(bundle.Env, BundleEnv{
				ProjectID: p.ID,
				Key:       v.Key,
				Value:     v.Value,
				BuildTime: v.BuildTime,
			})
		}
	}
	sort.Slice(bundle.Env, func(i, j int) bool {
		if bundle.Env[i].ProjectID == bundle.Env[j].ProjectID {
			return bundle.Env[i].Key < bundle.Env[j].Key
		}
		return bundle.Env[i].ProjectID < bundle.Env[j].ProjectID
	})

	materials, err := database.ListSecretMaterials(ctx)
	if err != nil {
		return SecretBundle{}, err
	}
	for _, m := range materials {
		value, err := manager.GetInstanceSecret(ctx, m.Name)
		if err != nil {
			return SecretBundle{}, fmt.Errorf("state: export secret %s: %w", m.Name, err)
		}
		bundle.Instance = append(bundle.Instance, BundleSecret{
			Name:  m.Name,
			Kind:  m.Kind,
			Value: base64.StdEncoding.EncodeToString(value),
		})
	}
	sort.Slice(bundle.Instance, func(i, j int) bool { return bundle.Instance[i].Name < bundle.Instance[j].Name })
	if app, err := database.GetGitHubApp(ctx); err == nil {
		pemBytes, err := manager.OpenInstance("github_app_pem", "pem", app.PEMEnc)
		if err != nil {
			return SecretBundle{}, fmt.Errorf("state: export github app pem: %w", err)
		}
		webhookBytes, err := manager.OpenInstance("github_webhook_secret", "webhook_secret", app.WebhookSecretEnc)
		if err != nil {
			return SecretBundle{}, fmt.Errorf("state: export github webhook secret: %w", err)
		}
		bundle.GitHubApp = &BundleGitHubApp{
			AppID: app.AppID, Slug: app.Slug, ClientID: app.ClientID,
			PEM:           base64.StdEncoding.EncodeToString(pemBytes),
			WebhookSecret: base64.StdEncoding.EncodeToString(webhookBytes),
		}
		if len(app.ClientSecretEnc) > 0 {
			clientBytes, err := manager.OpenInstance("github_client_secret", "client_secret", app.ClientSecretEnc)
			if err != nil {
				return SecretBundle{}, fmt.Errorf("state: export github client secret: %w", err)
			}
			bundle.GitHubApp.ClientSecret = base64.StdEncoding.EncodeToString(clientBytes)
		}
	} else if !errors.Is(err, db.ErrNotFound) {
		return SecretBundle{}, err
	}
	return bundle, nil
}

// ApplyBundle re-encrypts and upserts bundle values. idMap translates snapshot
// project ids to restored ids; an empty map means ids are unchanged.
func ApplyBundle(ctx context.Context, database *db.DB, manager *secrets.Manager, bundle SecretBundle, idMap map[string]string) (int, int, error) {
	if database == nil || manager == nil {
		return 0, 0, errors.New("state: database and secret manager are required")
	}
	if bundle.Version != BundleVersion {
		return 0, 0, fmt.Errorf("state: unsupported secret bundle version %d", bundle.Version)
	}
	envs := append([]BundleEnv(nil), bundle.Env...)
	sort.Slice(envs, func(i, j int) bool {
		if envs[i].ProjectID == envs[j].ProjectID {
			return envs[i].Key < envs[j].Key
		}
		return envs[i].ProjectID < envs[j].ProjectID
	})
	instances := append([]BundleSecret(nil), bundle.Instance...)
	sort.Slice(instances, func(i, j int) bool { return instances[i].Name < instances[j].Name })

	var errs []error
	envCount := 0
	for _, e := range envs {
		projectID := e.ProjectID
		if mapped, ok := idMap[projectID]; ok {
			projectID = mapped
		}
		if projectID == "" {
			errs = append(errs, fmt.Errorf("state: env %s has no project mapping", e.Key))
			continue
		}
		if err := manager.SetEnv(ctx, projectID, e.Key, e.Value, e.BuildTime); err != nil {
			errs = append(errs, fmt.Errorf("state: apply env %s: %w", e.Key, err))
			continue
		}
		envCount++
	}
	secretCount := 0
	for _, s := range instances {
		value, err := base64.StdEncoding.DecodeString(s.Value)
		if err != nil {
			errs = append(errs, fmt.Errorf("state: decode secret %s: %w", s.Name, err))
			continue
		}
		if err := manager.PutInstanceSecret(ctx, s.Name, s.Kind, value); err != nil {
			errs = append(errs, fmt.Errorf("state: apply secret %s: %w", s.Name, err))
			continue
		}
		secretCount++
	}
	if bundle.GitHubApp != nil {
		app := bundle.GitHubApp
		pemBytes, err := base64.StdEncoding.DecodeString(app.PEM)
		if err != nil {
			errs = append(errs, fmt.Errorf("state: decode github app pem: %w", err))
		} else if webhookBytes, err := base64.StdEncoding.DecodeString(app.WebhookSecret); err != nil {
			errs = append(errs, fmt.Errorf("state: decode github webhook secret: %w", err))
		} else {
			pemEnc, err := manager.SealInstance("github_app_pem", "pem", pemBytes)
			if err != nil {
				errs = append(errs, err)
			} else {
				webhookEnc, err := manager.SealInstance("github_webhook_secret", "webhook_secret", webhookBytes)
				if err != nil {
					errs = append(errs, err)
				} else {
					var clientEnc []byte
					if app.ClientSecret != "" {
						clientBytes, err := base64.StdEncoding.DecodeString(app.ClientSecret)
						if err != nil {
							errs = append(errs, fmt.Errorf("state: decode github client secret: %w", err))
						} else {
							clientEnc, _ = manager.SealInstance("github_client_secret", "client_secret", clientBytes)
						}
					}
					if len(errs) == 0 {
						if err := database.UpsertGitHubApp(ctx, db.GitHubApp{
							ID: "default", AppID: app.AppID, Slug: app.Slug, PEMEnc: pemEnc,
							WebhookSecretEnc: webhookEnc, ClientID: app.ClientID, ClientSecretEnc: clientEnc,
						}); err != nil {
							errs = append(errs, err)
						}
					}
				}
			}
		}
	}
	if err := manager.Refresh(ctx); err != nil {
		errs = append(errs, err)
	}
	return envCount, secretCount, errors.Join(errs...)
}

// EncryptBundle serialises and encrypts a bundle with the master key.
func EncryptBundle(cipher *crypto.Cipher, bundle SecretBundle) ([]byte, error) {
	if cipher == nil {
		return nil, errors.New("state: cipher is required")
	}
	if bundle.Version == 0 {
		bundle.Version = BundleVersion
	}
	if bundle.Version != BundleVersion {
		return nil, fmt.Errorf("state: unsupported secret bundle version %d", bundle.Version)
	}
	data, err := json.Marshal(bundle)
	if err != nil {
		return nil, fmt.Errorf("state: encode bundle: %w", err)
	}
	sealed, err := cipher.Seal(data, bundleAAD)
	crypto.Zero(data)
	if err != nil {
		return nil, err
	}
	return sealed, nil
}

// DecryptBundle opens an encrypted bundle.
func DecryptBundle(cipher *crypto.Cipher, data []byte) (SecretBundle, error) {
	if cipher == nil {
		return SecretBundle{}, errors.New("state: cipher is required")
	}
	plain, err := cipher.Open(data, bundleAAD)
	if err != nil {
		return SecretBundle{}, err
	}
	defer crypto.Zero(plain)
	var bundle SecretBundle
	if err := json.Unmarshal(plain, &bundle); err != nil {
		return SecretBundle{}, fmt.Errorf("state: decode bundle: %w", err)
	}
	if bundle.Version != BundleVersion {
		return SecretBundle{}, fmt.Errorf("state: unsupported secret bundle version %d", bundle.Version)
	}
	return bundle, nil
}

// WriteBundleFile writes encrypted bundle bytes atomically with 0600.
func WriteBundleFile(path string, data []byte) error {
	return WriteAtomic(path, data)
}

// ReadBundleFile reads encrypted bundle bytes.
func ReadBundleFile(path string) ([]byte, error) {
	return os.ReadFile(path)
}
