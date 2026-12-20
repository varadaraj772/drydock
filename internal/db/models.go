package db

import "time"

// Build modes supported by a project.
const (
	BuildModeRemote = "remote"
	BuildModeLocal  = "local"
)

// Project source types. Git projects build from a repository; image projects
// deploy a prebuilt OCI image reference directly.
const (
	SourceGit   = "git"
	SourceImage = "image"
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

// Supported optional database service engines.
const (
	ServicePostgres = "postgres"
	ServiceRedis    = "redis"
	ServiceMongoDB  = "mongodb"
)

// Multi-node server modes and statuses.
const (
	ServerModeLocal = "local"
	ServerModeSSH   = "ssh"
	ServerModeAgent = "agent"

	ServerStatusPending = "pending"
	ServerStatusOnline  = "online"
	ServerStatusOffline = "offline"
	ServerStatusError   = "error"
)

// Server is one managed Docker/Caddy node. Encrypted key material and the
// agent token hash are never returned by API, CLI or MCP responses.
type Server struct {
	ID                 string
	Name               string
	Mode               string
	Host               string
	SSHPort            int
	SSHUser            string
	SSHKeyEnc          []byte
	AgentTokenHash     []byte
	Status             string
	LastSeenAt         time.Time
	CreatedAt          time.Time
	SSHKnownHosts      string
	SSHHostFingerprint string
}

// Service is an opt-in stateful database container managed outside the
// blue/green application lifecycle.
type Service struct {
	ID            string
	Name          string
	Engine        string
	Image         string
	Username      string
	PasswordEnc   []byte
	DatabaseName  string
	MemoryLimitMB int64
	CPUCores      float64
	PidsLimit     int64
	ExposePort    bool
	VolumeName    string
	CreatedAt     time.Time
	UpdatedAt     time.Time
}

// AppServiceLink binds a service to an application.
type AppServiceLink struct {
	ProjectID string
	ServiceID string
	CreatedAt time.Time
}

// BackupConfig is the persisted scheduled backup configuration and last run
// status. There is at most one row.
type BackupConfig struct {
	Enabled          bool
	Interval         string
	Dir              string
	RetentionCount   int
	IncludeServices  bool
	S3Enabled        bool
	S3Endpoint       string
	S3Region         string
	S3Bucket         string
	S3Prefix         string
	S3AccessKeyEnc   []byte
	S3SecretKeyEnc   []byte
	S3RetentionCount int
	S3ForcePathStyle bool
	LastRunAt        time.Time
	LastStatus       string
	LastError        string
	UpdatedAt        time.Time
}

// BackupRun records one scheduled-format backup execution.
type BackupRun struct {
	ID           string    `json:"id"`
	StartedAt    time.Time `json:"started_at"`
	FinishedAt   time.Time `json:"finished_at"`
	Status       string    `json:"status"`
	SnapshotPath string    `json:"snapshot_path,omitempty"`
	SnapshotSize int64     `json:"snapshot_size"`
	ServiceFiles int       `json:"service_files"`
	Pruned       int       `json:"pruned"`
	Error        string    `json:"error,omitempty"`
	UploadStatus string    `json:"upload_status,omitempty"`
	UploadError  string    `json:"upload_error,omitempty"`
	RemoteKey    string    `json:"remote_key,omitempty"`
	CreatedAt    time.Time `json:"created_at,omitempty"`
}

// MetricSample is one lightweight container sample or lifecycle event.
type MetricSample struct {
	ID            int64
	ProjectID     string
	Timestamp     time.Time
	CPUPercent    float64
	MemoryRSSMB   float64
	MemoryLimitMB float64
	EventType     string
	Detail        string
}

// Project is a deployable application.
type Project struct {
	ID                      string
	Name                    string
	Slug                    string
	RepoURL                 string
	RepoFullName            string
	Branch                  string
	RepoDir                 string
	OwnerID                 string
	InstallationID          *int64
	AutoDeploy              bool
	WebhookBranch           string
	WebhookSecretEnc        []byte
	SourceType              string
	ImageRef                string
	RegistryID              string
	PreviousHealthyImageRef string
	PreviousHealthyImageID  string
	PreviousHealthyCommit   string
	PreviousHealthyConfig   string
	ServerID                string
	TemplateInitialPending  bool
	CreatedAt               time.Time
	UpdatedAt               time.Time
}

// Registry is an encrypted container registry credential. PasswordEnc is an
// AES-GCM envelope and is never returned by the API.
type Registry struct {
	ID          string
	Name        string
	Host        string
	Username    string
	PasswordEnc []byte
	CreatedAt   time.Time
	UpdatedAt   time.Time
}

// NotificationTarget is an encrypted outbound webhook destination.
type NotificationTarget struct {
	ID        string
	Name      string
	Kind      string
	URLEnc    []byte
	ChatID    string
	Enabled   bool
	CreatedAt time.Time
	UpdatedAt time.Time
}

// BuildConfig holds per-project build and runtime overrides. Empty override
// fields mean Railpack auto-detection decides.
type BuildConfig struct {
	ProjectID          string
	BuildMode          string
	DockerfilePath     string
	InstallCmd         string
	BuildCmd           string
	StartCmd           string
	OutputDir          string
	HealthPath         string
	ContainerPort      int
	MemoryBytes        int64
	NanoCPUs           int64
	MemoryLimitMB      int64
	CPUCores           float64
	PidsLimit          int64
	BuildMemoryLimitMB int64
	Volumes            []string
	CapAdd             []string
	UpdatedAt          time.Time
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
	FailureReason        string
	FailureExitCode      int
	FailureOOMKilled     bool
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
	ID           string
	Email        string
	Name         string
	Role         string
	PasswordHash string
	GitHubID     *int64
	CreatedAt    time.Time
	UpdatedAt    time.Time
}

// Session is a persisted login session.
type Session struct {
	ID        string
	UserID    string
	TokenHash []byte
	ExpiresAt time.Time
	CreatedAt time.Time
}

// GitHubInstallation is one installation of the instance GitHub App.
type GitHubInstallation struct {
	ID             string
	InstallationID int64
	AccountLogin   string
	AccountType    string
	CreatedAt      time.Time
	UpdatedAt      time.Time
}

// ProjectMember grants a user access to a project.
type ProjectMember struct {
	ProjectID string
	UserID    string
	Role      string
	CreatedAt time.Time
}
