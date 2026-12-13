// Package redact removes secret values from streams before they are persisted
// or broadcast. It is deliberately allocation-light and handles matches split
// across Write boundaries, which is essential for container log pipes.
package redact

import (
	"bytes"
	"encoding/base64"
	"io"
	"net/url"
	"sort"
	"strings"
	"sync"
)

// Replacement is what secrets are swapped for.
const Replacement = "[REDACTED]"

// Redactor is a streaming secret replacer. It is safe for concurrent use.
// The zero value is usable and performs no redaction.
type Redactor struct {
	mu          sync.Mutex
	root        *node
	maxLen      int
	pending     []byte
	replacement []byte
}

type node struct {
	children map[byte]*node
	terminal bool
}

// New builds a redactor for the supplied secrets. Encoded variants (base64 and
// URL escaped) are registered automatically.
func New(secrets ...string) *Redactor {
	r := &Redactor{replacement: []byte(Replacement)}
	r.SetSecrets(secrets)
	return r
}

// SetSecrets replaces the match set. Pending bytes are re-processed against
// the new trie on the next Write or Flush.
func (r *Redactor) SetSecrets(secrets []string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.setLocked(secrets)
}

func (r *Redactor) setLocked(secrets []string) {
	root := &node{children: make(map[byte]*node)}
	maxLen := 0
	seen := make(map[string]struct{}, len(secrets)*6)
	for _, s := range secrets {
		for _, v := range variants(s) {
			if v == "" {
				continue
			}
			if _, ok := seen[v]; ok {
				continue
			}
			seen[v] = struct{}{}
			insert(root, v)
			if len(v) > maxLen {
				maxLen = len(v)
			}
		}
	}
	r.root = root
	r.maxLen = maxLen
}

// Write appends p and returns the portion that is safe to emit. A trailing
// partial secret is held until the next call or Flush.
func (r *Redactor) Write(p []byte) []byte {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(p) == 0 {
		return nil
	}
	r.pending = append(r.pending, p...)
	return r.drainLocked(false)
}

// Flush emits all remaining bytes, resolving any held partial match as
// literal text.
func (r *Redactor) Flush() []byte {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.drainLocked(true)
}

func (r *Redactor) drainLocked(final bool) []byte {
	n := len(r.pending)
	if n == 0 {
		return nil
	}
	out := make([]byte, 0, n)
	safe := n
	if !final && r.maxLen > 1 {
		safe = n - (r.maxLen - 1)
		if safe < 0 {
			safe = 0
		}
	}
	i := 0
	for i < n {
		if r.root != nil {
			if length := r.longestMatch(r.pending[i:]); length > 0 && (final || i < safe) {
				out = append(out, r.replacement...)
				i += length
				continue
			}
		}
		if final || i < safe {
			out = append(out, r.pending[i])
			i++
			continue
		}
		break
	}
	if i >= n {
		r.pending = r.pending[:0]
	} else {
		r.pending = append(r.pending[:0], r.pending[i:]...)
	}
	return out
}

func (r *Redactor) longestMatch(b []byte) int {
	best := 0
	cur := r.root
	for i := 0; i < len(b); i++ {
		next, ok := cur.children[b[i]]
		if !ok {
			break
		}
		cur = next
		if cur.terminal {
			best = i + 1
		}
	}
	return best
}

// RedactString returns s with every registered secret replaced. It is intended
// for discrete messages (SSE events, structured log lines) rather than hot
// streams; use a Writer for streams.
func (r *Redactor) RedactString(s string) string {
	if s == "" {
		return s
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	// Process through a fresh drain without disturbing the stream state.
	savedPending := append([]byte(nil), r.pending...)
	defer func() { r.pending = savedPending }()
	r.pending = append(r.pending[:0], s...)
	return string(r.drainLocked(true))
}

// Writer redacts everything written to it before forwarding to dst.
type Writer struct {
	dst io.Writer
	r   *Redactor
	mu  sync.Mutex
}

// NewWriter wraps dst. The returned writer always reports len(p) so an
// upstream pipe is never blocked by redaction, but forwards write errors.
func NewWriter(dst io.Writer, secrets []string) *Writer {
	return &Writer{dst: dst, r: New(secrets...)}
}

// Write implements io.Writer.
func (w *Writer) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	out := w.r.Write(p)
	if len(out) > 0 {
		if _, err := w.dst.Write(out); err != nil {
			return len(p), err
		}
	}
	return len(p), nil
}

// Flush drains held bytes to the destination.
func (w *Writer) Flush() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	out := w.r.Flush()
	if len(out) > 0 {
		_, err := w.dst.Write(out)
		return err
	}
	return nil
}

// SetSecrets updates the match set.
func (w *Writer) SetSecrets(secrets []string) {
	w.r.SetSecrets(secrets)
}

// RedactString redacts one discrete message without disturbing the stream's
// pending buffer. Useful for SSE frames and structured fields.
func (w *Writer) RedactString(s string) string {
	return w.r.RedactString(s)
}

func insert(root *node, s string) {
	cur := root
	for i := 0; i < len(s); i++ {
		next, ok := cur.children[s[i]]
		if !ok {
			next = &node{children: make(map[byte]*node)}
			cur.children[s[i]] = next
		}
		cur = next
	}
	cur.terminal = true
}

func variants(secret string) []string {
	if secret == "" {
		return nil
	}
	out := []string{
		secret,
		base64.StdEncoding.EncodeToString([]byte(secret)),
		base64.RawStdEncoding.EncodeToString([]byte(secret)),
		base64.URLEncoding.EncodeToString([]byte(secret)),
		base64.RawURLEncoding.EncodeToString([]byte(secret)),
		url.QueryEscape(secret),
		url.PathEscape(secret),
	}
	// Preserve deterministic behaviour and drop duplicates.
	sort.Slice(out, func(i, j int) bool { return len(out[i]) > len(out[j]) })
	uniq := out[:0]
	seen := make(map[string]struct{}, len(out))
	for _, v := range out {
		if v == "" {
			continue
		}
		if _, ok := seen[v]; ok {
			continue
		}
		seen[v] = struct{}{}
		uniq = append(uniq, strings.Clone(v))
	}
	return uniq
}

// Buffer is a tiny helper used by callers that want a string result.
func Buffer(secrets []string, s string) string {
	if len(secrets) == 0 {
		return s
	}
	var b bytes.Buffer
	w := NewWriter(&b, secrets)
	_, _ = w.Write([]byte(s))
	_ = w.Flush()
	return b.String()
}
