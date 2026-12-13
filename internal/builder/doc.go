// Package builder implements Drydock's three-tier build pipeline.
//
// Implemented in Milestone 2 and 3: Dockerfile builds through BuildKit,
// Railpack auto-detection with cache keys, and generated GitHub Actions
// workflows for remote builds. Railpack is executed with explicit argument
// slices, never through a shell.
package builder
