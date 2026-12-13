package redact_test

import (
	"bytes"
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/varadaraj772/drydock/internal/redact"
)

func TestWriterReplacesInSingleWrite(t *testing.T) {
	var dst bytes.Buffer
	w := redact.NewWriter(&dst, []string{"supersecretvalue"})
	src := "connecting with token=supersecretvalue to db"
	n, err := w.Write([]byte(src))
	if err != nil {
		t.Fatal(err)
	}
	if n != len(src) {
		t.Fatalf("Write returned %d, want %d", n, len(src))
	}
	if err := w.Flush(); err != nil {
		t.Fatal(err)
	}
	want := "connecting with token=[REDACTED] to db"
	if dst.String() != want {
		t.Fatalf("got %q, want %q", dst.String(), want)
	}
}

func TestWriterHandlesEverySplitPoint(t *testing.T) {
	secret := "hunter2-super-secret"
	input := "prefix " + secret + " suffix"
	want := "prefix [REDACTED] suffix"

	for split := 1; split < len(input); split++ {
		t.Run(fmt.Sprintf("split_%d", split), func(t *testing.T) {
			var dst bytes.Buffer
			w := redact.NewWriter(&dst, []string{secret})
			if _, err := w.Write([]byte(input[:split])); err != nil {
				t.Fatal(err)
			}
			if _, err := w.Write([]byte(input[split:])); err != nil {
				t.Fatal(err)
			}
			if err := w.Flush(); err != nil {
				t.Fatal(err)
			}
			if dst.String() != want {
				t.Fatalf("got %q, want %q", dst.String(), want)
			}
		})
	}
}

func TestWriterByteAtATime(t *testing.T) {
	secret := "YWJjZGVmZ2hpams=" // base64 of abcdefghijk
	var dst bytes.Buffer
	w := redact.NewWriter(&dst, []string{secret})
	input := "a=" + secret + "&z=1"
	for i := 0; i < len(input); i++ {
		if _, err := w.Write([]byte{input[i]}); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Flush(); err != nil {
		t.Fatal(err)
	}
	if got := dst.String(); got != "a=[REDACTED]&z=1" {
		t.Fatalf("got %q", got)
	}
}

func TestEncodedVariants(t *testing.T) {
	secret := "p@ss word/with+chars"
	r := redact.New(secret)
	raw := "raw=" + secret
	encoded := "b64=" + "cEBzcyB3b3JkL3dpdGgrY2hhcnM="
	urlEncoded := "url=" + "p%40ss+word%2Fwith%2Bchars"
	for _, in := range []string{raw, encoded, urlEncoded} {
		if got := r.RedactString(in); strings.Contains(got, "p@ss") || strings.Contains(got, "cEBz") || strings.Contains(got, "p%40ss") {
			t.Fatalf("variant leaked: %q -> %q", in, got)
		}
	}
}

func TestOverlappingSecretsPreferLongest(t *testing.T) {
	r := redact.New("abc", "abcdef")
	if got := r.RedactString("xabcdefy"); got != "x[REDACTED]y" {
		t.Fatalf("got %q", got)
	}
}

func TestPartialSecretAtFlushIsLiteral(t *testing.T) {
	var dst bytes.Buffer
	w := redact.NewWriter(&dst, []string{"secretvalue"})
	if _, err := w.Write([]byte("this is secre")); err != nil {
		t.Fatal(err)
	}
	if err := w.Flush(); err != nil {
		t.Fatal(err)
	}
	if got := dst.String(); got != "this is secre" {
		t.Fatalf("got %q", got)
	}
}

func TestNoSecretsPassesThrough(t *testing.T) {
	var dst bytes.Buffer
	w := redact.NewWriter(&dst, nil)
	input := "nothing to hide"
	if _, err := w.Write([]byte(input)); err != nil {
		t.Fatal(err)
	}
	if err := w.Flush(); err != nil {
		t.Fatal(err)
	}
	if dst.String() != input {
		t.Fatalf("got %q", dst.String())
	}
}

func TestRedactStringDoesNotDisturbStream(t *testing.T) {
	var dst bytes.Buffer
	w := redact.NewWriter(&dst, []string{"tokensecret"})
	if _, err := w.Write([]byte("value=tok")); err != nil {
		t.Fatal(err)
	}
	if got := w.RedactString("inline tokensecret x"); got != "inline [REDACTED] x" {
		t.Fatalf("RedactString = %q", got)
	}
	if _, err := w.Write([]byte("ensecret done")); err != nil {
		t.Fatal(err)
	}
	if err := w.Flush(); err != nil {
		t.Fatal(err)
	}
	if got := dst.String(); got != "value=[REDACTED] done" {
		t.Fatalf("stream corrupted: %q", got)
	}
}

// rString reaches the writer's redactor through the public helper type.
func TestRedactorConcurrentWrites(t *testing.T) {
	r := redact.New("concurrentsecret")
	var (
		wg  sync.WaitGroup
		mu  sync.Mutex
		got []string
	)
	for i := 0; i < 32; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			out := r.RedactString("a concurrentsecret b")
			mu.Lock()
			got = append(got, out)
			mu.Unlock()
		}()
	}
	wg.Wait()
	for _, s := range got {
		if s != "a [REDACTED] b" {
			t.Fatalf("got %q", s)
		}
	}
}

func TestSetSecretsUpdates(t *testing.T) {
	var dst bytes.Buffer
	w := redact.NewWriter(&dst, []string{"one"})
	if _, err := w.Write([]byte("two ")); err != nil {
		t.Fatal(err)
	}
	w.SetSecrets([]string{"two"})
	if _, err := w.Write([]byte("two")); err != nil {
		t.Fatal(err)
	}
	if err := w.Flush(); err != nil {
		t.Fatal(err)
	}
	if got := dst.String(); got != "two [REDACTED]" {
		t.Fatalf("got %q", got)
	}
}
