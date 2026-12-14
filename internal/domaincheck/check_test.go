package domaincheck_test

import (
	"context"
	"crypto/x509"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/varadaraj772/drydock/internal/domaincheck"
)

type caddyStub struct {
	err error
}

func (c caddyStub) Ping(context.Context) error { return c.err }

func TestNormalize(t *testing.T) {
	cases := map[string]string{
		"https://App.Example.com/path?x=1": "app.example.com",
		"app.example.com:443":              "app.example.com",
		"  example.com.  ":                 "example.com",
	}
	for input, want := range cases {
		got, err := domaincheck.Normalize(input)
		if err != nil {
			t.Fatalf("Normalize(%q): %v", input, err)
		}
		if got != want {
			t.Fatalf("Normalize(%q) = %q, want %q", input, got, want)
		}
	}
	for _, input := range []string{"", "no-dot", "bad host", "app..example.com", "https://"} {
		if _, err := domaincheck.Normalize(input); err == nil {
			t.Fatalf("Normalize(%q) accepted invalid domain", input)
		}
	}
}

func TestRunReportsDNSportsCaddyAndTLS(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	defer server.Close()
	address := server.Listener.Addr().String()
	roots := x509.NewCertPool()
	roots.AddCert(server.Certificate())

	report := domaincheck.Run(context.Background(), domaincheck.Options{
		Domain:      "example.com",
		ExpectedIPs: []string{"127.0.0.1"},
		Caddy:       caddyStub{},
		Timeout:     2 * time.Second,
		Lookup: func(context.Context, string) ([]net.IPAddr, error) {
			return []net.IPAddr{{IP: net.ParseIP("127.0.0.1")}}, nil
		},
		Dial: func(ctx context.Context, network, addr string) (net.Conn, error) {
			var dialer net.Dialer
			return dialer.DialContext(ctx, "tcp", address)
		},
		Roots: roots,
		Now:   func() time.Time { return time.Now() },
	})
	if !report.DNS.Matches {
		t.Fatalf("DNS did not match: %+v", report.DNS)
	}
	if len(report.Ports) != 2 || !report.Ports[0].Open || !report.Ports[1].Open {
		t.Fatalf("ports not open: %+v", report.Ports)
	}
	if !report.Caddy.Reachable {
		t.Fatalf("caddy not reachable: %+v", report.Caddy)
	}
	if !report.TLS.Ready || !report.TLS.HostnameValid {
		t.Fatalf("TLS not ready: %+v", report.TLS)
	}
	if report.TLS.Issuer == "" || report.TLS.Subject == "" || report.TLS.NotAfter == nil {
		t.Fatalf("missing certificate details: %+v", report.TLS)
	}
	if !report.OK {
		t.Fatalf("report not OK: %+v", report)
	}
}

func TestRunReportsDNSMismatch(t *testing.T) {
	report := domaincheck.Run(context.Background(), domaincheck.Options{
		Domain:      "example.com",
		ExpectedIPs: []string{"10.0.0.1"},
		Lookup: func(context.Context, string) ([]net.IPAddr, error) {
			return []net.IPAddr{{IP: net.ParseIP("10.0.0.2")}}, nil
		},
		Dial: func(ctx context.Context, network, addr string) (net.Conn, error) {
			return nil, context.DeadlineExceeded
		},
		Timeout: time.Second,
	})
	if report.DNS.Matches {
		t.Fatal("mismatched DNS was reported as matching")
	}
	if len(report.DNS.Unexpected) != 1 || report.DNS.Unexpected[0] != "10.0.0.2" {
		t.Fatalf("unexpected addresses = %+v", report.DNS.Unexpected)
	}
	if report.OK {
		t.Fatal("failing report is OK")
	}
}
