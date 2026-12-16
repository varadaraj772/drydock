# Drydock dashboard

React 19, TypeScript, Vite and Tailwind CSS 4. The production build is written
to `web/dist` and embedded into `drydockd` through `web/embed.go`.

```sh
npm install
npm run dev     # proxies /api and /healthz to 127.0.0.1:8080
npm run build   # writes web/dist
```

`web/dist` is ignored. `make build` rebuilds it and embeds the result into
`drydockd`, so a Go-only build always ships a working dashboard.

## UI rules

- `lucide-react` icons only. The isometric berth mark in `Logo.tsx` is the
  single inline SVG; `public/favicon.svg` mirrors it.
- Status is expressed with text and typographic pills, never colored dots.
- No pulsing or glowing indicators.
- Monospace is limited to code, logs, commit SHAs and environment variables.
- No em dashes or en dashes in copy.
- Semantic actions: green for create, deploy and save-new; orange for update
  and restore; red for delete, rollback and prune.
- Keyboard focus is visible and reduced motion is respected.

## Views

- Setup wizard and login
- Project list with current release status
- Project detail with deploy, image deploy, config reload, workflow download,
  deployment history, failure diagnostics, resource timeline sparklines, live
  SSE logs, rollback, environment variables, domain checks, resource caps and
  push webhook settings
- Compose import with preview and explicit apply
- GitHub App connection, installation and repository browser
- Database services with lifecycle, app links, backup and restore
- System & GC with garbage collection and TOML export/restore
- Settings with account, instance, registry credentials, notification targets,
  backup schedule, retention and recent snapshot list
