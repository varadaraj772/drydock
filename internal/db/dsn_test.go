package db

import (
	"net/url"
	"slices"
	"testing"
	"time"
)

func parseDSN(t *testing.T, raw string) url.Values {
	t.Helper()
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatalf("parse dsn: %v", err)
	}
	return u.Query()
}

func TestWriterDSN(t *testing.T) {
	q := parseDSN(t, writerDSN("/var/lib/drydock/drydock.db", 5*time.Second))
	if q.Get("_txlock") != "immediate" {
		t.Errorf("_txlock = %q", q.Get("_txlock"))
	}
	if q.Get("_busy_timeout") != "5000" {
		t.Errorf("_busy_timeout = %q", q.Get("_busy_timeout"))
	}
	for _, pragma := range []string{
		"journal_mode(WAL)",
		"synchronous(NORMAL)",
		"foreign_keys(1)",
		"temp_store(MEMORY)",
		"cache_size(-8000)",
	} {
		if !slices.Contains(q["_pragma"], pragma) {
			t.Errorf("missing pragma %q in %v", pragma, q["_pragma"])
		}
	}
}

func TestReaderDSN(t *testing.T) {
	q := parseDSN(t, readerDSN("/var/lib/drydock/drydock.db", 5*time.Second))
	if q.Get("mode") != "ro" {
		t.Errorf("mode = %q", q.Get("mode"))
	}
	if q.Get("_txlock") != "deferred" {
		t.Errorf("_txlock = %q", q.Get("_txlock"))
	}
	if !slices.Contains(q["_pragma"], "query_only(1)") {
		t.Errorf("missing query_only: %v", q["_pragma"])
	}
}
