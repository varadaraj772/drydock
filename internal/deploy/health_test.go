package deploy_test

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"testing"

	"github.com/varadaraj772/drydock/internal/deploy"
)

func portFromURL(t *testing.T, raw string) int {
	t.Helper()
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	port, err := strconv.Atoi(u.Port())
	if err != nil {
		t.Fatal(err)
	}
	return port
}

func TestHTTPProberRequires200(t *testing.T) {
	ok := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/health" {
			t.Errorf("path = %q", r.URL.Path)
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer ok.Close()
	prober := deploy.DefaultProber(deploy.HealthHTTP, "/health")
	if err := prober.Probe(context.Background(), portFromURL(t, ok.URL)); err != nil {
		t.Fatalf("200 health failed: %v", err)
	}

	bad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer bad.Close()
	if err := prober.Probe(context.Background(), portFromURL(t, bad.URL)); err == nil {
		t.Fatal("503 health passed")
	}
}

func TestTCPProber(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	prober := deploy.DefaultProber(deploy.HealthTCP, "")
	if err := prober.Probe(context.Background(), port); err != nil {
		t.Fatalf("open port failed probe: %v", err)
	}
	ln.Close()
	if err := prober.Probe(context.Background(), port); err == nil {
		t.Fatal("closed port passed probe")
	}
}

func TestProberRejectsInvalidPort(t *testing.T) {
	for _, prober := range []deploy.Prober{
		deploy.DefaultProber(deploy.HealthHTTP, "/"),
		deploy.DefaultProber(deploy.HealthTCP, ""),
	} {
		if err := prober.Probe(context.Background(), 0); err == nil {
			t.Fatal("port 0 accepted")
		}
	}
}
