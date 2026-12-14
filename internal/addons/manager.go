package addons

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"sort"
	"strings"
	"time"

	"github.com/varadaraj772/drydock/internal/db"
	"github.com/varadaraj772/drydock/internal/docker"
	"github.com/varadaraj772/drydock/internal/secrets"
)

// InitializationWarning explains the one-time nature of image bootstrap envs.
const InitializationWarning = "Credential environment variables only initialize an empty data directory on first boot. Changing them later does not alter users already inside the volume."

// LinkWarning explains when injected variables take effect.
const LinkWarning = "Database variables are injected when the app container is next created or redeployed."

// CreateInput describes a new optional service.
type CreateInput struct {
	Name          string
	Engine        string
	Image         string
	Username      string
	Password      string
	DatabaseName  string
	MemoryLimitMB int64
	CPUCores      float64
	PidsLimit     int64
	ExposePort    bool
}

// UpdateInput describes mutable service settings.
type UpdateInput struct {
	Image         *string
	Username      *string
	Password      *string
	DatabaseName  *string
	MemoryLimitMB *int64
	CPUCores      *float64
	PidsLimit     *int64
	ExposePort    *bool
}

// Status is non-secret runtime information for one service.
type Status struct {
	State       string `json:"state"`
	ContainerID string `json:"container_id,omitempty"`
	HostPort    int    `json:"host_port,omitempty"`
	Error       string `json:"error,omitempty"`
}

// Runtime is the Docker surface used by the manager.
type Runtime interface {
	EnsureInternalNetwork(ctx context.Context) (string, error)
	EnsureVolume(ctx context.Context, name string, labels map[string]string) error
	CreateService(ctx context.Context, spec docker.ServiceSpec) (docker.ContainerInfo, error)
	StartContainer(ctx context.Context, id string) error
	Inspect(ctx context.Context, id string) (docker.ContainerInfo, error)
	InspectPort(ctx context.Context, id string, port int) (docker.ContainerInfo, error)
	Stop(ctx context.Context, id string, timeout time.Duration) error
	Remove(ctx context.Context, id string) error
	RemoveVolume(ctx context.Context, name string) error
	Exec(ctx context.Context, id string, cmd, env []string, stdin io.Reader, stdout, stderr io.Writer) error
	CopyFromContainer(ctx context.Context, id, path string) (io.ReadCloser, error)
	CopyToContainer(ctx context.Context, id, path string, reader io.Reader) error
}

// Manager owns optional database services. It has no background loops.
type Manager struct {
	DB      *db.DB
	Runtime Runtime
	Secrets *secrets.Manager
	Logger  *slog.Logger
}

// New builds a service manager.
func New(database *db.DB, runtime Runtime, secretManager *secrets.Manager, logger *slog.Logger) *Manager {
	if logger == nil {
		logger = slog.Default()
	}
	return &Manager{DB: database, Runtime: runtime, Secrets: secretManager, Logger: logger}
}

// Create provisions a service row, volume, network and container.
func (m *Manager) Create(ctx context.Context, in CreateInput) (*db.Service, error) {
	name := strings.ToLower(strings.TrimSpace(in.Name))
	if err := ValidateName(name); err != nil {
		return nil, err
	}
	if err := ValidateEngine(in.Engine); err != nil {
		return nil, err
	}
	image := strings.TrimSpace(in.Image)
	if image == "" {
		image = DefaultImage(in.Engine)
	}
	password := in.Password
	if password == "" {
		generated, err := generatePassword()
		if err != nil {
			return nil, err
		}
		password = generated
	}
	username := strings.TrimSpace(in.Username)
	if username == "" {
		switch in.Engine {
		case db.ServicePostgres:
			username = "postgres"
		case db.ServiceMongoDB:
			username = "root"
		}
	}
	database := strings.TrimSpace(in.DatabaseName)
	if database == "" {
		switch in.Engine {
		case db.ServicePostgres, db.ServiceMongoDB:
			database = name
		case db.ServiceRedis:
			database = "0"
		}
	}
	id := db.NewID("svc")
	sealed, err := m.Secrets.SealInstance(secrets.ServicePasswordSecretName(id), secrets.ServicePasswordKind, []byte(password))
	if err != nil {
		return nil, err
	}
	service := &db.Service{
		ID:            id,
		Name:          name,
		Engine:        in.Engine,
		Image:         image,
		Username:      username,
		PasswordEnc:   sealed,
		DatabaseName:  database,
		MemoryLimitMB: in.MemoryLimitMB,
		CPUCores:      in.CPUCores,
		PidsLimit:     in.PidsLimit,
		ExposePort:    in.ExposePort,
		VolumeName:    VolumeName(id),
	}
	if err := m.DB.CreateService(ctx, service); err != nil {
		return nil, err
	}
	if err := m.Start(ctx, service); err != nil {
		cleanupCtx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		_ = m.Runtime.Remove(cleanupCtx, ContainerName(service.Name))
		_ = m.Runtime.RemoveVolume(cleanupCtx, service.VolumeName)
		_ = m.DB.DeleteService(cleanupCtx, service.ID)
		cancel()
		return nil, err
	}
	if err := m.Secrets.Refresh(ctx); err != nil {
		m.Logger.Warn("refresh redaction after service create failed", "service", service.ID, "err", err)
	}
	return service, nil
}

// Update changes mutable settings and restarts the service when needed.
func (m *Manager) Update(ctx context.Context, service *db.Service, in UpdateInput) (*db.Service, error) {
	if service == nil {
		return nil, errors.New("addons: service is required")
	}
	if in.Image != nil {
		service.Image = strings.TrimSpace(*in.Image)
		if service.Image == "" {
			service.Image = DefaultImage(service.Engine)
		}
	}
	if in.Username != nil {
		service.Username = strings.TrimSpace(*in.Username)
	}
	if in.DatabaseName != nil {
		service.DatabaseName = strings.TrimSpace(*in.DatabaseName)
	}
	if in.Password != nil {
		if strings.TrimSpace(*in.Password) == "" {
			return nil, errors.New("addons: updated password cannot be empty")
		}
		sealed, err := m.Secrets.SealInstance(secrets.ServicePasswordSecretName(service.ID), secrets.ServicePasswordKind, []byte(*in.Password))
		if err != nil {
			return nil, err
		}
		service.PasswordEnc = sealed
	}
	if in.MemoryLimitMB != nil {
		service.MemoryLimitMB = *in.MemoryLimitMB
	}
	if in.CPUCores != nil {
		service.CPUCores = *in.CPUCores
	}
	if in.PidsLimit != nil {
		service.PidsLimit = *in.PidsLimit
	}
	if in.ExposePort != nil {
		service.ExposePort = *in.ExposePort
	}
	if service.MemoryLimitMB < 0 || service.CPUCores < 0 || service.PidsLimit < 0 {
		return nil, errors.New("addons: resource limits cannot be negative")
	}
	if err := m.DB.UpdateService(ctx, service); err != nil {
		return nil, err
	}
	if err := m.Secrets.Refresh(ctx); err != nil {
		m.Logger.Warn("refresh redaction after service update failed", "service", service.ID, "err", err)
	}
	// Recreate the container so image, command, port and resource changes apply.
	_ = m.Runtime.Stop(ctx, ContainerName(service.Name), StopTimeout(service.Engine))
	_ = m.Runtime.Remove(ctx, ContainerName(service.Name))
	if err := m.Start(ctx, service); err != nil {
		return service, err
	}
	return service, nil
}

// Get returns a service by ID or name.
func (m *Manager) Get(ctx context.Context, idOrName string) (*db.Service, error) {
	service, err := m.DB.GetService(ctx, idOrName)
	if err == nil {
		return service, nil
	}
	if !errors.Is(err, db.ErrNotFound) {
		return nil, err
	}
	return m.DB.GetServiceByName(ctx, idOrName)
}

// List returns all services.
func (m *Manager) List(ctx context.Context) ([]db.Service, error) {
	return m.DB.ListServices(ctx)
}

// Status inspects a service container without changing it.
func (m *Manager) Status(ctx context.Context, service *db.Service) Status {
	if service == nil {
		return Status{State: "missing"}
	}
	info, err := m.Runtime.InspectPort(ctx, ContainerName(service.Name), DefaultPort(service.Engine))
	if err != nil {
		if docker.IsNotFound(err) {
			return Status{State: "not created"}
		}
		return Status{State: "error", Error: err.Error()}
	}
	state := "stopped"
	if info.Running {
		state = "running"
	} else if info.Restarting {
		state = "restarting"
	}
	return Status{State: state, ContainerID: info.ID, HostPort: info.HostPort}
}

// Start ensures the network, volume and container are present and running.
func (m *Manager) Start(ctx context.Context, service *db.Service) error {
	password, err := m.openPassword(service)
	if err != nil {
		return err
	}
	network, err := m.Runtime.EnsureInternalNetwork(ctx)
	if err != nil {
		return err
	}
	if err := m.Runtime.EnsureVolume(ctx, service.VolumeName, map[string]string{"drydock.service": service.ID}); err != nil {
		return err
	}
	if service.Engine == db.ServiceMongoDB {
		if err := m.Runtime.EnsureVolume(ctx, ConfigVolumeName(service.ID), map[string]string{"drydock.service": service.ID}); err != nil {
			return err
		}
	}
	info, err := m.Runtime.Inspect(ctx, ContainerName(service.Name))
	if err == nil {
		if info.Running {
			return nil
		}
		return m.Runtime.StartContainer(ctx, info.ID)
	}
	if !docker.IsNotFound(err) {
		return err
	}
	_, err = m.Runtime.CreateService(ctx, ServiceSpec(service, password, network))
	return err
}

// Stop stops a service container. A missing container is a no-op.
func (m *Manager) Stop(ctx context.Context, service *db.Service) error {
	info, err := m.Runtime.Inspect(ctx, ContainerName(service.Name))
	if err != nil {
		if docker.IsNotFound(err) {
			return nil
		}
		return err
	}
	return m.Runtime.Stop(ctx, info.ID, StopTimeout(service.Engine))
}

// Restart stops and starts a service.
func (m *Manager) Restart(ctx context.Context, service *db.Service) error {
	if err := m.Stop(ctx, service); err != nil {
		return err
	}
	return m.Start(ctx, service)
}

// Delete removes the container and row. The volume is retained unless
// deleteVolume is explicitly true.
func (m *Manager) Delete(ctx context.Context, service *db.Service, deleteVolume bool) error {
	info, err := m.Runtime.Inspect(ctx, ContainerName(service.Name))
	if err == nil {
		_ = m.Runtime.Stop(ctx, info.ID, StopTimeout(service.Engine))
		if err := m.Runtime.Remove(ctx, info.ID); err != nil {
			return err
		}
	} else if !docker.IsNotFound(err) {
		return err
	}
	if deleteVolume {
		if err := m.Runtime.RemoveVolume(ctx, service.VolumeName); err != nil {
			return err
		}
		if service.Engine == db.ServiceMongoDB {
			if err := m.Runtime.RemoveVolume(ctx, ConfigVolumeName(service.ID)); err != nil {
				return err
			}
		}
	}
	if err := m.DB.DeleteService(ctx, service.ID); err != nil {
		return err
	}
	if err := m.Secrets.Refresh(ctx); err != nil {
		m.Logger.Warn("refresh redaction after service delete failed", "service", service.ID, "err", err)
	}
	return nil
}

// Link associates a service with an application.
func (m *Manager) Link(ctx context.Context, projectID, serviceID string) error {
	if _, err := m.DB.GetProject(ctx, projectID); err != nil {
		return err
	}
	if _, err := m.DB.GetService(ctx, serviceID); err != nil {
		return err
	}
	return m.DB.LinkService(ctx, projectID, serviceID)
}

// Unlink removes an association.
func (m *Manager) Unlink(ctx context.Context, projectID, serviceID string) error {
	return m.DB.UnlinkService(ctx, projectID, serviceID)
}

// ProjectServices returns linked services for an application.
func (m *Manager) ProjectServices(ctx context.Context, projectID string) ([]db.Service, error) {
	return m.DB.ListProjectServices(ctx, projectID)
}

// LinkedProjectIDs returns project IDs linked to a service.
func (m *Manager) LinkedProjectIDs(ctx context.Context, serviceID string) ([]string, error) {
	return m.DB.ListServiceProjects(ctx, serviceID)
}

// HasLinks reports whether an app has linked services.
func (m *Manager) HasLinks(ctx context.Context, projectID string) (bool, error) {
	return m.DB.HasServiceLinks(ctx, projectID)
}

// EnsureInternalNetwork returns the shared service network.
func (m *Manager) EnsureInternalNetwork(ctx context.Context) (string, error) {
	return m.Runtime.EnsureInternalNetwork(ctx)
}

// EnvForProject decrypts linked service credentials and builds app env vars.
func (m *Manager) EnvForProject(ctx context.Context, projectID string) ([]string, error) {
	services, err := m.DB.ListProjectServices(ctx, projectID)
	if err != nil {
		return nil, err
	}
	sort.Slice(services, func(i, j int) bool { return services[i].Name < services[j].Name })
	canonicalSeen := make(map[string]bool)
	seen := make(map[string]bool)
	var out []string
	for i := range services {
		service := &services[i]
		password, err := m.openPassword(service)
		if err != nil {
			return nil, err
		}
		canonical := !canonicalSeen[service.Engine]
		canonicalSeen[service.Engine] = true
		for _, pair := range AppEnv(service, password, canonical) {
			key, _, _ := strings.Cut(pair, "=")
			if seen[key] {
				continue
			}
			seen[key] = true
			out = append(out, pair)
		}
	}
	return out, nil
}

func (m *Manager) openPassword(service *db.Service) (string, error) {
	plain, err := m.Secrets.OpenInstance(
		secrets.ServicePasswordSecretName(service.ID), secrets.ServicePasswordKind, service.PasswordEnc,
	)
	if err != nil {
		return "", err
	}
	return string(plain), nil
}

func generatePassword() (string, error) {
	var raw [24]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", fmt.Errorf("addons: generate password: %w", err)
	}
	return base64.RawURLEncoding.EncodeToString(raw[:]), nil
}
