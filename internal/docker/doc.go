// Package docker wraps the Docker Engine API for Drydock.
//
// It creates per-project bridge networks, hardened app containers with
// explicit resource limits, loopback-only published ports, and the image and
// cache operations used by garbage collection. All calls use the Docker SDK
// over the Docker socket; no shell is ever invoked.
package docker
