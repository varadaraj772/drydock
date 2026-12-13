# Drydock dashboard

The dashboard is a React + TypeScript + Vite + Tailwind CSS application,
compiled to `web/dist` and embedded into the daemon with `//go:embed` in
Milestone 3.

Planned standards:

- `lucide-react` icons only, no inline SVGs
- no decorative badges and no pulsing live indicators
- no em dashes or en dashes in UI copy
- semantic action colors:
  - green: create, deploy
  - orange: update, redeploy
  - red: delete, rollback
- light and dark themes with accessible contrast

Milestone 1 does not ship UI files yet; the Go API exposes `/healthz` and
`/api/v1/health`.
