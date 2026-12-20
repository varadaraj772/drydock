package db

import (
	"context"
	"database/sql"
	"fmt"
)

// migrations are append-only. PRAGMA user_version stores how many have run.
// Never edit a shipped migration; add a new one instead.
var migrations = [][]string{
	// 1: initial schema
	{
		`CREATE TABLE projects (
			id              TEXT PRIMARY KEY,
			name            TEXT NOT NULL UNIQUE,
			slug            TEXT NOT NULL UNIQUE,
			repo_url        TEXT NOT NULL DEFAULT '',
			branch          TEXT NOT NULL DEFAULT 'main',
			repo_dir        TEXT NOT NULL DEFAULT '',
			owner_id        TEXT,
			created_at      TEXT NOT NULL,
			updated_at      TEXT NOT NULL
		)`,

		`CREATE TABLE project_build_configs (
			project_id      TEXT PRIMARY KEY REFERENCES projects(id) ON DELETE CASCADE,
			build_mode      TEXT NOT NULL DEFAULT 'remote',
			dockerfile_path TEXT NOT NULL DEFAULT 'Dockerfile',
			install_cmd     TEXT NOT NULL DEFAULT '',
			build_cmd       TEXT NOT NULL DEFAULT '',
			start_cmd       TEXT NOT NULL DEFAULT '',
			output_dir      TEXT NOT NULL DEFAULT '',
			health_path     TEXT NOT NULL DEFAULT '/',
			container_port  INTEGER NOT NULL DEFAULT 3000,
			memory_bytes    INTEGER NOT NULL DEFAULT 536870912,
			nano_cpus       INTEGER NOT NULL DEFAULT 1000000000,
			updated_at      TEXT NOT NULL
		)`,

		`CREATE TABLE env_vars (
			id              TEXT PRIMARY KEY,
			project_id      TEXT NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
			key             TEXT NOT NULL,
			value_enc       BLOB NOT NULL,
			is_build_time   INTEGER NOT NULL DEFAULT 0,
			created_at      TEXT NOT NULL,
			updated_at      TEXT NOT NULL,
			UNIQUE(project_id, key)
		)`,
		`CREATE INDEX env_vars_project_idx ON env_vars(project_id)`,

		`CREATE TABLE project_routes (
			project_id            TEXT PRIMARY KEY REFERENCES projects(id) ON DELETE CASCADE,
			host                  TEXT NOT NULL,
			caddy_id              TEXT NOT NULL,
			current_deployment_id TEXT,
			created_at            TEXT NOT NULL,
			updated_at            TEXT NOT NULL
		)`,

		`CREATE TABLE secrets (
			name            TEXT PRIMARY KEY,
			kind            TEXT NOT NULL,
			ciphertext      BLOB NOT NULL,
			created_at      TEXT NOT NULL,
			updated_at      TEXT NOT NULL
		)`,

		`CREATE TABLE settings (
			key             TEXT PRIMARY KEY,
			value           BLOB NOT NULL,
			updated_at      TEXT NOT NULL
		)`,

		`CREATE TABLE users (
			id              TEXT PRIMARY KEY,
			email           TEXT NOT NULL UNIQUE,
			name            TEXT NOT NULL DEFAULT '',
			role            TEXT NOT NULL DEFAULT 'member',
			github_id       INTEGER,
			created_at      TEXT NOT NULL,
			updated_at      TEXT NOT NULL
		)`,

		`CREATE TABLE project_members (
			project_id      TEXT NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
			user_id         TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
			role            TEXT NOT NULL DEFAULT 'owner',
			created_at      TEXT NOT NULL,
			PRIMARY KEY(project_id, user_id)
		)`,

		`CREATE TABLE sessions (
			id              TEXT PRIMARY KEY,
			user_id         TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
			token_hash      BLOB NOT NULL UNIQUE,
			expires_at      TEXT NOT NULL,
			created_at      TEXT NOT NULL
		)`,
		`CREATE INDEX sessions_expires_idx ON sessions(expires_at)`,

		`CREATE TABLE deployments (
			id                    TEXT PRIMARY KEY,
			project_id            TEXT NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
			status                TEXT NOT NULL,
			commit_sha            TEXT NOT NULL DEFAULT '',
			image_ref             TEXT NOT NULL DEFAULT '',
			image_id              TEXT NOT NULL DEFAULT '',
			container_id          TEXT NOT NULL DEFAULT '',
			host_port             INTEGER NOT NULL DEFAULT 0,
			previous_deployment_id TEXT,
			error                 TEXT NOT NULL DEFAULT '',
			created_at            TEXT NOT NULL,
			updated_at            TEXT NOT NULL
		)`,
		`CREATE INDEX deployments_project_idx ON deployments(project_id, created_at DESC)`,

		`CREATE TABLE deployment_logs (
			id              INTEGER PRIMARY KEY AUTOINCREMENT,
			deployment_id   TEXT NOT NULL REFERENCES deployments(id) ON DELETE CASCADE,
			seq             INTEGER NOT NULL,
			stream          TEXT NOT NULL DEFAULT 'stdout',
			line            TEXT NOT NULL,
			created_at      TEXT NOT NULL,
			UNIQUE(deployment_id, seq)
		)`,
		`CREATE INDEX deployment_logs_deployment_idx ON deployment_logs(deployment_id, seq)`,

		`CREATE TABLE images (
			id              TEXT PRIMARY KEY,
			project_id      TEXT NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
			image_ref       TEXT NOT NULL,
			image_id        TEXT NOT NULL DEFAULT '',
			pinned          INTEGER NOT NULL DEFAULT 0,
			last_used_at    TEXT,
			created_at      TEXT NOT NULL,
			UNIQUE(project_id, image_ref)
		)`,
		`CREATE INDEX images_project_idx ON images(project_id, created_at DESC)`,

		`CREATE TABLE github_apps (
			id                  TEXT PRIMARY KEY,
			app_id              INTEGER NOT NULL,
			slug                TEXT NOT NULL DEFAULT '',
			pem_enc             BLOB NOT NULL,
			webhook_secret_enc  BLOB NOT NULL,
			client_id           TEXT NOT NULL DEFAULT '',
			client_secret_enc   BLOB,
			created_at          TEXT NOT NULL,
			updated_at          TEXT NOT NULL
		)`,
	},
	// 2: env key metadata survives JSON/TOML restore even before secret values
	{
		`CREATE TABLE env_key_metadata (
			project_id      TEXT NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
			key             TEXT NOT NULL,
			is_build_time   INTEGER NOT NULL DEFAULT 0,
			created_at      TEXT NOT NULL,
			updated_at      TEXT NOT NULL,
			PRIMARY KEY(project_id, key)
		)`,
		`INSERT INTO env_key_metadata (project_id, key, is_build_time, created_at, updated_at)
		 SELECT project_id, key, is_build_time, created_at, updated_at FROM env_vars`,
	},
	// 3: dashboard auth, GitHub installations and webhook replay protection
	{
		`ALTER TABLE users ADD COLUMN password_hash TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE projects ADD COLUMN repo_full_name TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE projects ADD COLUMN installation_id INTEGER`,
		`ALTER TABLE projects ADD COLUMN auto_deploy INTEGER NOT NULL DEFAULT 1`,
		`CREATE INDEX project_members_user_idx ON project_members(user_id)`,
		`CREATE TABLE github_installations (
			id                TEXT PRIMARY KEY,
			installation_id   INTEGER NOT NULL UNIQUE,
			account_login     TEXT NOT NULL DEFAULT '',
			account_type      TEXT NOT NULL DEFAULT '',
			created_at        TEXT NOT NULL,
			updated_at        TEXT NOT NULL
		)`,
		`CREATE TABLE github_webhook_deliveries (
			delivery_id     TEXT PRIMARY KEY,
			processed_at    TEXT NOT NULL
		)`,
	},
	// 4: optional stateful database add-ons and app links
	{
		`CREATE TABLE services (
			id               TEXT PRIMARY KEY,
			name             TEXT NOT NULL UNIQUE,
			engine           TEXT NOT NULL,
			image            TEXT NOT NULL DEFAULT '',
			username         TEXT NOT NULL DEFAULT '',
			password_enc     BLOB NOT NULL,
			database_name    TEXT NOT NULL DEFAULT '',
			memory_limit_mb  INTEGER NOT NULL DEFAULT 0,
			cpu_cores        REAL NOT NULL DEFAULT 0,
			pids_limit       INTEGER NOT NULL DEFAULT 0,
			expose_port      INTEGER NOT NULL DEFAULT 0,
			volume_name      TEXT NOT NULL,
			created_at       TEXT NOT NULL,
			updated_at       TEXT NOT NULL
		)`,
		`CREATE TABLE app_service_links (
			project_id      TEXT NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
			service_id      TEXT NOT NULL REFERENCES services(id) ON DELETE CASCADE,
			created_at      TEXT NOT NULL,
			PRIMARY KEY(project_id, service_id)
		)`,
		`CREATE INDEX app_service_links_service_idx ON app_service_links(service_id)`,
	},
	// 5: build memory guard and instant rollback checkpoints
	{
		`ALTER TABLE project_build_configs ADD COLUMN build_memory_limit_mb INTEGER NOT NULL DEFAULT 0`,
		`ALTER TABLE projects ADD COLUMN previous_healthy_image_ref TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE projects ADD COLUMN previous_healthy_image_id TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE projects ADD COLUMN previous_healthy_commit_sha TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE projects ADD COLUMN previous_healthy_config TEXT NOT NULL DEFAULT ''`,
	},
	// 6: prebuilt OCI image sources, registry credentials, notifications,
	// per-app runtime caps, webhook overrides and failure diagnostics
	{
		`ALTER TABLE projects ADD COLUMN source_type TEXT NOT NULL DEFAULT 'git'`,
		`ALTER TABLE projects ADD COLUMN image_ref TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE projects ADD COLUMN registry_id TEXT`,
		`CREATE TABLE registries (
			id              TEXT PRIMARY KEY,
			name            TEXT NOT NULL UNIQUE,
			host            TEXT NOT NULL,
			username        TEXT NOT NULL DEFAULT '',
			password_enc    BLOB NOT NULL,
			created_at      TEXT NOT NULL,
			updated_at      TEXT NOT NULL
		)`,
		`CREATE TABLE notification_targets (
			id              TEXT PRIMARY KEY,
			name            TEXT NOT NULL UNIQUE,
			kind            TEXT NOT NULL,
			url_enc         BLOB NOT NULL,
			chat_id         TEXT NOT NULL DEFAULT '',
			enabled         INTEGER NOT NULL DEFAULT 1,
			created_at      TEXT NOT NULL,
			updated_at      TEXT NOT NULL
		)`,
		`ALTER TABLE project_build_configs ADD COLUMN memory_limit_mb INTEGER NOT NULL DEFAULT 0`,
		`ALTER TABLE project_build_configs ADD COLUMN cpu_cores REAL NOT NULL DEFAULT 0`,
		`ALTER TABLE project_build_configs ADD COLUMN pids_limit INTEGER NOT NULL DEFAULT 0`,
		`UPDATE project_build_configs SET memory_limit_mb = memory_bytes / 1048576 WHERE memory_limit_mb = 0`,
		`UPDATE project_build_configs SET cpu_cores = nano_cpus / 1000000000.0 WHERE cpu_cores = 0`,
		`ALTER TABLE projects ADD COLUMN webhook_branch TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE projects ADD COLUMN webhook_secret_enc BLOB`,
		`ALTER TABLE deployments ADD COLUMN failure_reason TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE deployments ADD COLUMN failure_exit_code INTEGER NOT NULL DEFAULT 0`,
		`ALTER TABLE deployments ADD COLUMN failure_oom_killed INTEGER NOT NULL DEFAULT 0`,
	},
	// 7: scheduled backup configuration/history and bounded project metrics
	{
		`CREATE TABLE backup_config (
			id                  INTEGER PRIMARY KEY CHECK (id = 1),
			enabled             INTEGER NOT NULL DEFAULT 0,
			interval            TEXT NOT NULL DEFAULT '24h',
			backup_dir          TEXT NOT NULL DEFAULT '',
			retention_count     INTEGER NOT NULL DEFAULT 7,
			include_services    INTEGER NOT NULL DEFAULT 1,
			last_run_at         TEXT NOT NULL DEFAULT '',
			last_status         TEXT NOT NULL DEFAULT '',
			last_error          TEXT NOT NULL DEFAULT '',
			updated_at          TEXT NOT NULL
		)`,
		`CREATE TABLE backup_runs (
			id              TEXT PRIMARY KEY,
			started_at      TEXT NOT NULL,
			finished_at     TEXT NOT NULL,
			status          TEXT NOT NULL,
			snapshot_path   TEXT NOT NULL DEFAULT '',
			snapshot_size   INTEGER NOT NULL DEFAULT 0,
			service_files   INTEGER NOT NULL DEFAULT 0,
			pruned          INTEGER NOT NULL DEFAULT 0,
			error           TEXT NOT NULL DEFAULT '',
			created_at      TEXT NOT NULL
		)`,
		`CREATE INDEX backup_runs_started_idx ON backup_runs(started_at DESC)`,
		`CREATE TABLE project_metrics (
			id              INTEGER PRIMARY KEY AUTOINCREMENT,
			project_id      TEXT NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
			timestamp       TEXT NOT NULL,
			cpu_percent     REAL NOT NULL DEFAULT 0,
			memory_rss_mb   REAL NOT NULL DEFAULT 0,
			memory_limit_mb REAL NOT NULL DEFAULT 0,
			event_type      TEXT NOT NULL DEFAULT 'sample',
			detail          TEXT NOT NULL DEFAULT ''
		)`,
		`CREATE INDEX project_metrics_project_time_idx ON project_metrics(project_id, timestamp DESC)`,
	},
	// 8: encrypted off-site S3 backup configuration and upload tracking
	{
		`ALTER TABLE backup_config ADD COLUMN s3_enabled INTEGER NOT NULL DEFAULT 0`,
		`ALTER TABLE backup_config ADD COLUMN s3_endpoint TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE backup_config ADD COLUMN s3_region TEXT NOT NULL DEFAULT 'auto'`,
		`ALTER TABLE backup_config ADD COLUMN s3_bucket TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE backup_config ADD COLUMN s3_prefix TEXT NOT NULL DEFAULT 'drydock/'`,
		`ALTER TABLE backup_config ADD COLUMN s3_access_key_encrypted BLOB`,
		`ALTER TABLE backup_config ADD COLUMN s3_secret_key_encrypted BLOB`,
		`ALTER TABLE backup_config ADD COLUMN s3_retention_count INTEGER NOT NULL DEFAULT 14`,
		`ALTER TABLE backup_config ADD COLUMN s3_force_path_style INTEGER NOT NULL DEFAULT 0`,
		`ALTER TABLE backup_runs ADD COLUMN upload_status TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE backup_runs ADD COLUMN upload_error TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE backup_runs ADD COLUMN remote_key TEXT NOT NULL DEFAULT ''`,
	},
	// 9: persistent container volume mounts for one-click app templates
	{
		`ALTER TABLE project_build_configs ADD COLUMN volumes_json TEXT NOT NULL DEFAULT '[]'`,
	},
	// 10: multi-node servers, SSH/agent transports and project server assignment
	{
		`CREATE TABLE servers (
			id                     TEXT PRIMARY KEY,
			name                   TEXT NOT NULL UNIQUE,
			mode                   TEXT NOT NULL,
			host                   TEXT NOT NULL DEFAULT '',
			ssh_port               INTEGER NOT NULL DEFAULT 22,
			ssh_user               TEXT NOT NULL DEFAULT '',
			ssh_key_encrypted      BLOB,
			agent_token_hash       BLOB,
			status                 TEXT NOT NULL DEFAULT 'pending',
			last_seen_at           TEXT NOT NULL DEFAULT '',
			created_at             TEXT NOT NULL,
			ssh_known_hosts        TEXT NOT NULL DEFAULT '',
			ssh_host_fingerprint   TEXT NOT NULL DEFAULT ''
		)`,
		`CREATE INDEX servers_mode_idx ON servers(mode)`,
		`CREATE INDEX servers_agent_token_idx ON servers(agent_token_hash)`,
		`ALTER TABLE projects ADD COLUMN server_id TEXT NOT NULL DEFAULT 'local'`,
		`INSERT INTO servers
			(id, name, mode, host, ssh_port, ssh_user, status, last_seen_at, created_at)
			VALUES ('local', 'local', 'local', '', 22, '', 'online',
				strftime('%Y-%m-%dT%H:%M:%fZ', 'now'),
				strftime('%Y-%m-%dT%H:%M:%fZ', 'now'))`,
	},
	// 11: template capability additions and cleanup marker for failed initial
	// template deployments
	{
		`ALTER TABLE project_build_configs ADD COLUMN cap_add_json TEXT NOT NULL DEFAULT '[]'`,
		`ALTER TABLE projects ADD COLUMN template_initial_pending INTEGER NOT NULL DEFAULT 0`,
	},
}

func migrate(ctx context.Context, conn *sql.DB) error {
	var current int
	if err := conn.QueryRowContext(ctx, `PRAGMA user_version`).Scan(&current); err != nil {
		return fmt.Errorf("db: read schema version: %w", err)
	}
	if current > len(migrations) {
		return fmt.Errorf("db: schema version %d is newer than this binary supports (%d)", current, len(migrations))
	}
	for i := current; i < len(migrations); i++ {
		tx, err := conn.BeginTx(ctx, nil)
		if err != nil {
			return fmt.Errorf("db: begin migration %d: %w", i+1, err)
		}
		for _, stmt := range migrations[i] {
			if _, err := tx.ExecContext(ctx, stmt); err != nil {
				_ = tx.Rollback()
				return fmt.Errorf("db: migration %d: %w", i+1, err)
			}
		}
		// user_version cannot be parameterised.
		if _, err := tx.ExecContext(ctx, fmt.Sprintf(`PRAGMA user_version = %d`, i+1)); err != nil {
			_ = tx.Rollback()
			return fmt.Errorf("db: set schema version %d: %w", i+1, err)
		}
		if err := tx.Commit(); err != nil {
			return fmt.Errorf("db: commit migration %d: %w", i+1, err)
		}
	}
	return nil
}

// SchemaVersion reports the applied migration count.
func (d *DB) SchemaVersion(ctx context.Context) (int, error) {
	var v int
	if err := d.reader.QueryRowContext(ctx, `PRAGMA user_version`).Scan(&v); err != nil {
		return 0, err
	}
	return v, nil
}
