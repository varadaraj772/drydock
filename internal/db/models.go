package db

import "time"

// Build modes supported by a project.
const (
	BuildModeRemote = "remote"
	BuildModeLocal  = "local"
)

// Deployment lifecycle states. The state machine is enforced in the deploy
// engine; the database stores the current label.
const (
	DeployQueued         = "QUEUED"
	DeployBuilding       = "BUILDING"
	DeployPulling        = "PULLING"
	DeployStarting       = "STARTING_CANDIDATE"
	DeployHealthChecking = "HEALTH_CHECKING"
	DeploySwitchingProxy = "SWITCHING_PROXY"
	DeployDrainingOld    = "DRAINING_OLD"
	DeployActive         = "ACTIVE"
	DeployRolledBack     = "ROLLED_BACK"
	DeployFailed         = "FAILED"
	DeployCancelled      = "CANCELLED"
	DeploySuperseded     = "SUPERSEDED"
)

// Project is a deployable application.
type Project struct {
	ID        string
	Name      string
	Slug      string
	RepoURL   string
	Branch    string
	RepoDir   string
	OwnerID   string
	CreatedAt time.Time
	UpdatedAt time.Time
}

// BuildConfig holds per-project build and runtime overrides. Empty override
// fields mean Railpack auto-detection decides.
type BuildConfig struct {
	ProjectID      string
	BuildMode      string
	DockerfilePath string
	InstallCmd     string
	BuildCmd       string
	StartCmd       string
	OutputDir      string
	HealthPath     string
	ContainerPort  int
	MemoryBytes    int64
	NanoCPUs       int64
	UpdatedAt      time.Time
}

// EnvVar is a project environment variable. ValueEnc is the AES-GCM envelope;
// it is never logged or returned by the API in this form.
type EnvVar struct {
	ID          string
	ProjectID   string
	Key         string
	ValueEnc    []byte
	IsBuildTime bool
	CreatedAt   time.Time
	UpdatedAt   time.Time
}

// EnvKey is non-secret metadata for an environment variable.
type EnvKey struct {
	Key         string
	IsBuildTime bool
}

// SecretMaterial is an encrypted instance secret such as a GitHub App key.
type SecretMaterial struct {
	Name       string
	Kind       string
	Ciphertext []byte
	CreatedAt  time.Time
	UpdatedAt  time.Time
}

// Deployment records one attempt to run a project revision.
type Deployment struct {
	ID                   string
	ProjectID            string
	Status               string
	CommitSHA            string
	ImageRef             string
	ImageID              string
	ContainerID          string
	HostPort             int
	PreviousDeploymentID string
	Error                string
	CreatedAt            time.Time
	UpdatedAt            time.Time
}

// LogEntry is one persisted, already-redacted log line.
type LogEntry struct {
	ID           int64
	DeploymentID string
	Seq          int64
	Stream       string
	Line         string
	CreatedAt    time.Time
}

// Image tracks image references kept for rollback.
type Image struct {
	ID         string
	ProjectID  string
	ImageRef   string
	ImageID    string
	Pinned     bool
	LastUsedAt *time.Time
	CreatedAt  time.Time
}

// Route is the persistent pointer between a hostname and a project.
type Route struct {
	ProjectID           string
	Host                string
	CaddyID             string
	CurrentDeploymentID string
	CreatedAt           time.Time
	UpdatedAt           time.Time
}

// GitHubApp stores the encrypted credentials for the instance GitHub App.
type GitHubApp struct {
	ID               string
	AppID            int64
	Slug             string
	PEMEnc           []byte
	WebhookSecretEnc []byte
	ClientID         string
	ClientSecretEnc  []byte
	CreatedAt        time.Time
	UpdatedAt        time.Time
}

// User is a dashboard account.
type User struct {
	ID        string
	Email     string
	Name      string
	Role      string
	GitHubID  *int64
	CreatedAt time.Time
	UpdatedAt time.Time
}
