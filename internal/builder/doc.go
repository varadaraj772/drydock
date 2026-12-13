// Package builder implements Drydock's three-tier build pipeline.
//
// Dockerfile builds use BuildKit, Railpack handles zero-config detection with
// persistent cache keys, and remote builds use generated GitHub Actions
// workflows. Railpack is executed with explicit argument slices, never through
// a shell.
package builder
