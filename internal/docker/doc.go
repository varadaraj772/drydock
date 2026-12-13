// Package docker wraps the Docker Engine API for Drydock.
//
// Implemented in Milestone 2: per-project bridge networks, hardened container
// creation (CapDrop ALL, no-new-privileges, memory and CPU limits) and image
// lifecycle operations. All calls go through the Docker SDK over
// /var/run/docker.sock; no shell is ever invoked.
package docker
