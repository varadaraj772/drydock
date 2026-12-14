// Package logstream persists redacted deployment logs and fans them out to
// live SSE subscribers.
package logstream

import (
	"bytes"
	"context"
	"strings"
	"sync"
	"time"

	"github.com/varadaraj772/drydock/internal/db"
	"github.com/varadaraj772/drydock/internal/redact"
)

// MaxLineBytes bounds one persisted log line and the partial-line buffer.
const MaxLineBytes = 16 << 10

// Hub broadcasts persisted log entries to connected clients.
type Hub struct {
	mu   sync.Mutex
	next int
	subs map[string]map[int]chan db.LogEntry
}

// NewHub builds an empty hub.
func NewHub() *Hub {
	return &Hub{subs: make(map[string]map[int]chan db.LogEntry)}
}

// Subscribe registers a subscriber for one deployment.
func (h *Hub) Subscribe(deploymentID string) (<-chan db.LogEntry, func()) {
	ch := make(chan db.LogEntry, 1024)
	h.mu.Lock()
	if h.subs[deploymentID] == nil {
		h.subs[deploymentID] = make(map[int]chan db.LogEntry)
	}
	id := h.next
	h.next++
	h.subs[deploymentID][id] = ch
	h.mu.Unlock()
	return ch, func() {
		h.mu.Lock()
		if set := h.subs[deploymentID]; set != nil {
			delete(set, id)
			if len(set) == 0 {
				delete(h.subs, deploymentID)
			}
		}
		h.mu.Unlock()
	}
}

// Publish sends an entry without blocking slow consumers.
func (h *Hub) Publish(entry db.LogEntry) {
	h.mu.Lock()
	subs := h.subs[entry.DeploymentID]
	for _, ch := range subs {
		select {
		case ch <- entry:
		default:
		}
	}
	h.mu.Unlock()
}

// Sink is a streaming, redacting, sequence-aware log writer.
type Sink struct {
	db           *db.DB
	hub          *Hub
	redactor     *redact.Redactor
	deploymentID string
	stream       string

	mu      sync.Mutex
	pending []byte
	err     error
	closed  bool
}

// NewSink creates a log sink for one deployment stream.
func NewSink(database *db.DB, hub *Hub, redactor *redact.Redactor, deploymentID, stream string) *Sink {
	if stream == "" {
		stream = "stdout"
	}
	return &Sink{db: database, hub: hub, redactor: redactor, deploymentID: deploymentID, stream: stream}
}

// Write implements io.Writer and always accepts the bytes.
func (s *Sink) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := s.redactor.Write(p)
	s.pending = append(s.pending, out...)
	s.flushLocked(false)
	return len(p), nil
}

// WriteLine writes a discrete, fully redacted line such as a stage event.
func (s *Sink) WriteLine(line string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return
	}
	line = s.redactor.RedactString(line)
	s.persistLocked(line)
}

// Close flushes any trailing partial line.
func (s *Sink) Close() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return
	}
	s.pending = append(s.pending, s.redactor.Flush()...)
	s.flushLocked(true)
	s.closed = true
}

// Err reports the last persistence error, if any.
func (s *Sink) Err() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.err
}

func (s *Sink) flushLocked(final bool) {
	for {
		idx := bytes.IndexByte(s.pending, '\n')
		if idx < 0 {
			break
		}
		line := string(s.pending[:idx])
		s.pending = append(s.pending[:0], s.pending[idx+1:]...)
		s.persistLocked(strings.TrimSuffix(line, "\r"))
	}
	if final && len(s.pending) > 0 {
		s.persistLocked(strings.TrimSuffix(string(s.pending), "\r"))
		s.pending = s.pending[:0]
	}
	// Bound the pending buffer for a stream that never emits a newline.
	if len(s.pending) > MaxLineBytes {
		line := string(s.pending[:len(s.pending)-MaxLineBytes])
		s.pending = append(s.pending[:0], s.pending[len(s.pending)-MaxLineBytes:]...)
		s.persistLocked(line)
	}
}

func (s *Sink) persistLocked(line string) {
	if len(line) > MaxLineBytes {
		line = line[:MaxLineBytes] + " [truncated]"
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	entry, err := s.db.AppendLog(ctx, s.deploymentID, s.stream, line)
	if err != nil {
		s.err = err
		return
	}
	if s.hub != nil {
		s.hub.Publish(*entry)
	}
}
