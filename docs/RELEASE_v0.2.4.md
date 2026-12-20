# Drydock v0.2.4

Embedded one-click application templates, template management across CLI, API,
MCP and dashboard, and persistent named volumes for application containers.

## Highlights

- Five curated presets bundled with `go:embed` and no runtime remote fetch:
  `uptime-kuma`, `pocketbase`, `umami`, `vaultwarden` and `n8n`.
- Strict JSON schema with image, port, health path, memory cap, CPU cores, PID
  limit, persistent container paths, environment defaults and required add-ons.
- Generated secrets for placeholders such as `{{secret:32}}` use `crypto/rand`,
  are stored with AES-256-GCM encryption in project environment variables and
  join the shared redaction index.
- Deploying a template creates the project, route, encrypted defaults and any
  required database add-on link, then triggers the standard blue/green image
  deployment pipeline. Existing compatible add-ons are reused; Umami provisions
  and links PostgreSQL when none is available.
- Persistent application volumes are stored in
  `project_build_configs.volumes_json` and mounted as deterministic named
  Docker volumes through deploys, reloads and rollbacks.

## Commands

```sh
drydock template list [--json]
drydock template show <id> [--json]
drydock template deploy <id> --name <project> [--domain <domain>] [--dry-run]
```

Dry-run previews are side-effect free and do not create database rows, Docker
containers, volumes or Caddy routes. An omitted domain defaults to
`<slug>.localhost`.

## API and MCP

```http
GET /api/templates
GET /api/templates/{id}
POST /api/templates/{id}/deploy
```

The MCP server adds read-only tool `list_templates`. The dashboard adds a
`Templates` view in `TemplatesPage.tsx` with resource caps, volumes, required
add-ons, environment defaults, project name and optional domain inputs and a
deploy action.

## Migration

SQLite schema version 9 adds `volumes_json` to `project_build_configs`. Opening
an older database applies the forward-only migration automatically. Existing
projects, routes, deployments, schedules, backups and encrypted secrets are
preserved.

## Verification

- `go test -race -count=1 ./...`
- `go vet ./...`
- `make build`
- `cd web && npm run build` with zero `*.map` files in `web/dist`
