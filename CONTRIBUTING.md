# Contributing to Drydock

Thanks for taking the time to help. Drydock is a small, single-server PaaS, so
changes that keep it small, dependency-light and predictable are the easiest to
merge.

## Before you start

- Check [open issues](https://github.com/varadaraj772/drydock/issues) and the
  [README limitations](README.md#limitations). Multi-server clustering and
  replicated databases are intentionally out of scope.
- For anything larger than a small fix, open an issue first so we can agree on
  the approach.
- Report security problems privately, as described in
  [docs/SECURITY.md](docs/SECURITY.md). Do not open a public issue.

## Development setup

Requires Go 1.26 or newer. Node 22 or newer is only needed to rebuild the
dashboard.

```sh
make web         # build the embedded dashboard (the Go code embeds web/dist)
make build       # static drydock and drydockd in bin/
make vet         # go vet, with and without the integration tag
make test-race   # go test -race ./...
```

Integration tests need a live Docker daemon or Caddy admin socket. See the
Development section of the [README](README.md#development).

## Pull requests

1. Fork the repository and branch from `main`.
2. Keep the change focused. Add or update tests for behavior changes.
3. Run `make fmt`, `make vet` and `make test-race` before pushing.
4. Update `README.md` and `CHANGELOG.md` when user-visible behavior changes.
5. Open the pull request. CI runs vet, race tests and the installer syntax
   check on every pull request and must pass.

Commit messages follow a short conventional style, for example
`feat: add domain pre-flight check` or `fix: keep old container during drain`.

## Landing page

The landing page lives in `site/` and is deployed to GitHub Pages. Its
stylesheet is built from `site-build/`:

```sh
cd site-build && npm ci && npm run build
```

Commit the regenerated `site/assets/tailwind.css` together with any change to
the classes used in `site/index.html`.

## Code of conduct

Participation is governed by the [Code of Conduct](CODE_OF_CONDUCT.md).
