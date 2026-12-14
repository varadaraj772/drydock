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
  build_memory_limit_mb: number;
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
  previous_healthy_image_ref?: string;
  previous_healthy_image_id?: string;
  previous_healthy_commit_sha?: string;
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
