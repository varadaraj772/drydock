export interface User {
  id: string;
  email: string;
  name: string;
  role: string;
  created_at: string;
}

export interface SetupStatus {
  initialized: boolean;
  needs_setup: boolean;
  github_connected: boolean;
  version: string;
}

export interface BuildConfig {
  mode: string;
  dockerfile_path: string;
  install_cmd: string;
  build_cmd: string;
  start_cmd: string;
  output_dir: string;
  health_path: string;
  container_port: number;
  memory_bytes: number;
  nano_cpus: number;
  memory_limit_mb: number;
  cpu_cores: number;
  pids_limit: number;
  build_memory_limit_mb: number;
  volumes: string[];
}

export interface RouteInfo {
  host: string;
  current_deployment_id?: string;
}

export interface Deployment {
  id: string;
  project_id: string;
  status: string;
  commit_sha: string;
  image_ref: string;
  image_id: string;
  container_id: string;
  host_port: number;
  previous_deployment_id?: string;
  error?: string;
  failure_reason?: string;
  failure_exit_code?: number;
  failure_oom_killed?: boolean;
  created_at: string;
  updated_at: string;
}

export interface Project {
  id: string;
  name: string;
  slug: string;
  repo_url: string;
  repo_full_name: string;
  branch: string;
  owner_id: string;
  installation_id?: number;
  auto_deploy: boolean;
  webhook_branch?: string;
  webhook_enabled: boolean;
  source_type: "git" | "image";
  image_ref?: string;
  registry_id?: string;
  previous_healthy_image_ref?: string;
  previous_healthy_image_id?: string;
  previous_healthy_commit_sha?: string;
  server_id?: string;
  build: BuildConfig;
  route?: RouteInfo;
  active_deployment?: Deployment;
  created_at: string;
  updated_at: string;
}

export interface Service {
  id: string;
  name: string;
  engine: "postgres" | "redis" | "mongodb";
  image: string;
  username?: string;
  database_name?: string;
  memory_limit_mb: number;
  cpu_cores: number;
  pids_limit: number;
  expose_port: boolean;
  volume_name: string;
  password_configured: boolean;
  host: string;
  port: number;
  state: string;
  container_id?: string;
  host_port?: number;
  status_error?: string;
  linked_projects: string[];
  warning: string;
  created_at: string;
  updated_at: string;
}

export interface EnvKey {
  key: string;
  build_time: boolean;
}

export interface LogEntry {
  seq: number;
  stream: string;
  line: string;
  created_at: string;
}

export interface GitHubInstallation {
  id: number;
  account_login: string;
  account_type: string;
}

export interface GitHubStatus {
  connected: boolean;
  app_id?: number;
  slug?: string;
  installations: GitHubInstallation[];
}

export interface GitHubRepo {
  full_name: string;
  name: string;
  private: boolean;
  default_branch: string;
  html_url: string;
  clone_url: string;
}

export interface SystemInfo {
  version: string;
  github_connected: boolean;
  panel_domain: string;
  user: User;
}

export interface Registry {
  id: string;
  name: string;
  host: string;
  username?: string;
  password_configured: boolean;
  created_at: string;
  updated_at: string;
}

export interface NotificationTarget {
  id: string;
  name: string;
  kind: "generic" | "discord" | "slack" | "telegram";
  chat_id?: string;
  enabled: boolean;
  configured: boolean;
  created_at: string;
  updated_at: string;
}

export interface DomainCheckReport {
  domain: string;
  generated_at: string;
  ok: boolean;
  dns: {
    a: string[] | null;
    aaaa: string[] | null;
    expected: string[] | null;
    matched: string[] | null;
    unexpected: string[] | null;
    matches: boolean;
    error?: string;
  };
  ports: { port: number; open: boolean; error?: string }[] | null;
  caddy: { checked: boolean; reachable: boolean; error?: string };
  tls: {
    ready: boolean;
    issuer?: string;
    subject?: string;
    not_before?: string;
    not_after?: string;
    days_remaining?: number;
    hostname_valid: boolean;
    chain_valid: boolean;
    error?: string;
  };
}

export interface BackupConfig {
  backup_enabled: boolean;
  backup_interval: string;
  backup_dir: string;
  backup_retention_count: number;
  backup_include_services: boolean;
  s3_enabled: boolean;
  s3_endpoint: string;
  s3_region: string;
  s3_bucket: string;
  s3_prefix: string;
  s3_access_key?: string;
  s3_secret_key?: string;
  s3_access_key_configured: boolean;
  s3_secret_key_configured: boolean;
  s3_retention_count: number;
  s3_force_path_style: boolean;
  last_run_at?: string;
  last_status?: string;
  last_error?: string;
  updated_at: string;
}

export interface BackupRun {
  id: string;
  started_at: string;
  finished_at: string;
  status: string;
  snapshot_path?: string;
  snapshot_size: number;
  service_files: number;
  pruned: number;
  error?: string;
  upload_status?: string;
  upload_error?: string;
  remote_key?: string;
}

export interface PruneReport {
  dry_run: boolean;
  include_build_cache: boolean;
  protected_images: number;
  dangling_images: number;
  images_removed: number;
  images_reclaimable: number;
  reclaimable_bytes: number;
  reclaimed_bytes: number;
  build_cache_reclaimable_bytes: number;
  build_cache_reclaimed_bytes: number;
  errors?: string[] | null;
}

export interface AppTemplate {
  id: string;
  name: string;
  description: string;
  category: string;
  image: string;
  port: number;
  health_path: string;
  memory_limit_mb: number;
  cpu_cores: number;
  pids_limit: number;
  cap_add?: string[];
  volumes: string[];
  env_defaults: Record<string, string>;
  required_addons: string[];
}

export interface TemplateDeployResponse {
  project: Project;
  deployment?: Deployment;
  addons?: {
    engine: string;
    name: string;
    service_id: string;
    created: boolean;
    reused: boolean;
  }[] | null;
  env_keys?: string[] | null;
  generated_secrets?: string[] | null;
}

export interface S3TestResult {
  ok: boolean;
  endpoint: string;
  region: string;
  bucket: string;
  prefix: string;
  addressing: string;
  force_path_style: boolean;
}

export interface BackupSnapshot {
  name: string;
  path: string;
  size: number;
  kind: string;
  service?: string;
  timestamp: string;
}

export interface BackupsResponse {
  config: BackupConfig;
  runs: BackupRun[] | null;
  snapshots: BackupSnapshot[] | null;
}

export interface MetricPoint {
  timestamp: string;
  cpu_percent: number;
  memory_rss_mb: number;
  memory_limit_mb: number;
  event_type: string;
  detail?: string;
}

export interface ProjectMetricsReport {
  project_id: string;
  window: string;
  from: string;
  to: string;
  summary: {
    cpu_avg: number;
    cpu_max: number;
    memory_avg_mb: number;
    memory_max_mb: number;
    memory_limit_mb: number;
    sample_count: number;
    event_count: number;
    crash_count: number;
    rollback_count: number;
  };
  samples: MetricPoint[] | null;
  events: MetricPoint[] | null;
  truncated: boolean;
}

export interface ComposePreview {
  services: {
    name: string;
    kind: string;
    source_type: string;
    image?: string;
    build: boolean;
    build_context?: string;
    dockerfile?: string;
    ports?: { host?: number; container: number; protocol?: string }[] | null;
    container_port: number;
    environment?: string[] | null;
    volumes?: string[] | null;
    memory_mb?: number;
    cpus?: number;
  }[] | null;
  addons: {
    name: string;
    kind: string;
    engine: string;
    image: string;
    ports?: { host?: number; container: number; protocol?: string }[] | null;
    environment?: string[] | null;
    volumes?: string[] | null;
    memory_mb?: number;
    cpus?: number;
  }[] | null;
  warnings?: string[] | null;
}
