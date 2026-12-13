package db

import (
	"crypto/rand"
	"encoding/hex"
	"time"
)

// NewID returns a prefixed, URL-safe identifier such as prj_9f2c4a1b7d3e.
// Only lowercase hex is used so IDs are safe in URLs, Docker names and Caddy
// @id values without escaping.
func NewID(prefix string) string {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		// crypto/rand failure is unrecoverable for identifier generation.
		panic("db: crypto/rand unavailable: " + err.Error())
	}
	if prefix == "" {
		return hex.EncodeToString(b[:])
	}
	return prefix + "_" + hex.EncodeToString(b[:])
}

// Now returns the canonical timestamp format used by Drydock.
func Now() string {
	return time.Now().UTC().Format(time.RFC3339Nano)
}

// ParseTime parses a timestamp written by Now.
func ParseTime(s string) (time.Time, error) {
	return time.Parse(time.RFC3339Nano, s)
}
