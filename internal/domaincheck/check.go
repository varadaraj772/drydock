// Package domaincheck inspects DNS, inbound ports, the Caddy admin API and the
// live TLS certificate for a domain. It is shared by the CLI, API and MCP.
package domaincheck

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net"
	"sort"
	"strings"
	"time"
)

// CaddyProbe is the Caddy admin surface used by a domain check.
type CaddyProbe interface {
	Ping(context.Context) error
}

// Options configures Run. Zero values select production defaults. Lookup,
// Dial and Roots are injectable for tests.
type Options struct {
	Domain      string
	ExpectedIPs []string
	Caddy       CaddyProbe
	Timeout     time.Duration
	Now         func() time.Time
	Resolver    *net.Resolver
	Dialer      *net.Dialer
	Lookup      func(context.Context, string) ([]net.IPAddr, error)
	Dial        func(context.Context, string, string) (net.Conn, error)
	Roots       *x509.CertPool
}

// DNSReport is the resolved and expected address comparison.
type DNSReport struct {
	A          []string `json:"a"`
	AAAA       []string `json:"aaaa"`
	Expected   []string `json:"expected"`
	Matched    []string `json:"matched"`
	Unexpected []string `json:"unexpected"`
	Matches    bool     `json:"matches"`
	Error      string   `json:"error,omitempty"`
}

// PortReport is one inbound TCP probe.
type PortReport struct {
	Port  int    `json:"port"`
	Open  bool   `json:"open"`
	Error string `json:"error,omitempty"`
}

// CaddyReport is the Caddy admin API readiness result.
type CaddyReport struct {
	Checked   bool   `json:"checked"`
	Reachable bool   `json:"reachable"`
	Error     string `json:"error,omitempty"`
}

// TLSReport is the live certificate summary.
type TLSReport struct {
	Ready         bool       `json:"ready"`
	Issuer        string     `json:"issuer,omitempty"`
	Subject       string     `json:"subject,omitempty"`
	NotBefore     *time.Time `json:"not_before,omitempty"`
	NotAfter      *time.Time `json:"not_after,omitempty"`
	DaysRemaining int        `json:"days_remaining,omitempty"`
	HostnameValid bool       `json:"hostname_valid"`
	ChainValid    bool       `json:"chain_valid"`
	Error         string     `json:"error,omitempty"`
}

// Report is the complete domain diagnostic.
type Report struct {
	Domain      string       `json:"domain"`
	GeneratedAt time.Time    `json:"generated_at"`
	OK          bool         `json:"ok"`
	DNS         DNSReport    `json:"dns"`
	Ports       []PortReport `json:"ports"`
	Caddy       CaddyReport  `json:"caddy"`
	TLS         TLSReport    `json:"tls"`
}

// Normalize validates and canonicalises a hostname. Schemes and paths are
// stripped so an operator can paste a URL.
func Normalize(raw string) (string, error) {
	domain := strings.TrimSpace(strings.ToLower(raw))
	domain = strings.TrimPrefix(domain, "https://")
	domain = strings.TrimPrefix(domain, "http://")
	if i := strings.IndexAny(domain, "/?#"); i >= 0 {
		domain = domain[:i]
	}
	domain = strings.TrimSuffix(domain, ".")
	if domain == "" {
		return "", errors.New("domaincheck: domain is required")
	}
	if strings.ContainsAny(domain, " \t\r\n") {
		return "", errors.New("domaincheck: domain cannot contain whitespace")
	}
	if ip := net.ParseIP(domain); ip != nil {
		return ip.String(), nil
	}
	if strings.Contains(domain, ":") {
		host, _, err := net.SplitHostPort(domain)
		if err != nil {
			return "", errors.New("domaincheck: domain cannot contain a port")
		}
		domain = strings.Trim(host, "[]")
		if ip := net.ParseIP(domain); ip != nil {
			return ip.String(), nil
		}
	}
	if !strings.Contains(domain, ".") && domain != "localhost" {
		return "", errors.New("domaincheck: domain must contain a dot")
	}
	for _, label := range strings.Split(domain, ".") {
		if label == "" || len(label) > 63 {
			return "", errors.New("domaincheck: domain has an empty or overlong label")
		}
		for _, r := range label {
			if (r < 'a' || r > 'z') && (r < '0' || r > '9') && r != '-' {
				return "", fmt.Errorf("domaincheck: invalid character %q in domain", r)
			}
		}
	}
	return domain, nil
}

// LocalIPs returns non-loopback interface addresses, used as the default
// expected DNS answers on a single-node host.
func LocalIPs() []string {
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		return nil
	}
	seen := make(map[string]struct{})
	var out []string
	for _, addr := range addrs {
		var ip net.IP
		switch v := addr.(type) {
		case *net.IPNet:
			ip = v.IP
		case *net.IPAddr:
			ip = v.IP
		}
		if ip == nil || ip.IsLoopback() || ip.IsLinkLocalUnicast() || ip.IsUnspecified() {
			continue
		}
		value := ip.String()
		if _, ok := seen[value]; ok {
			continue
		}
		seen[value] = struct{}{}
		out = append(out, value)
	}
	sort.Strings(out)
	return out
}

// Run evaluates a domain. It never mutates the host.
func Run(ctx context.Context, opts Options) Report {
	now := opts.Now
	if now == nil {
		now = time.Now
	}
	timeout := opts.Timeout
	if timeout <= 0 {
		timeout = 5 * time.Second
	}
	report := Report{Domain: strings.TrimSpace(opts.Domain), GeneratedAt: now().UTC()}
	domain, err := Normalize(opts.Domain)
	if err != nil {
		report.DNS.Error = err.Error()
		return report
	}
	report.Domain = domain

	expected := normalizeIPs(opts.ExpectedIPs)
	if len(expected) == 0 {
		expected = LocalIPs()
	}
	report.DNS.Expected = expected

	lookup := opts.Lookup
	if lookup == nil {
		resolver := opts.Resolver
		if resolver == nil {
			resolver = net.DefaultResolver
		}
		lookup = resolver.LookupIPAddr
	}
	resolveCtx, cancel := context.WithTimeout(ctx, timeout)
	addrs, err := lookup(resolveCtx, domain)
	cancel()
	if err != nil {
		report.DNS.Error = err.Error()
	} else {
		report.DNS.A, report.DNS.AAAA = splitIPs(addrs)
		report.DNS.Matched, report.DNS.Unexpected = compare(report.DNS.A, report.DNS.AAAA, expected)
		report.DNS.Matches = len(expected) == 0 || (len(report.DNS.Unexpected) == 0 && len(report.DNS.Matched) > 0)
	}

	dialer := opts.Dialer
	if dialer == nil {
		dialer = &net.Dialer{Timeout: timeout}
	}
	dial := opts.Dial
	if dial == nil {
		dial = dialer.DialContext
	}
	for _, port := range []int{80, 443} {
		report.Ports = append(report.Ports, probePort(ctx, dial, domain, port))
	}

	if opts.Caddy != nil {
		report.Caddy.Checked = true
		pingCtx, pingCancel := context.WithTimeout(ctx, timeout)
		if err := opts.Caddy.Ping(pingCtx); err != nil {
			report.Caddy.Error = err.Error()
		} else {
			report.Caddy.Reachable = true
		}
		pingCancel()
	} else {
		report.Caddy.Reachable = true
	}

	report.TLS = probeTLS(ctx, dial, opts.Roots, domain, timeout, now())

	report.OK = report.DNS.Error == "" && report.DNS.Matches &&
		len(report.Ports) == 2 && report.Ports[0].Open && report.Ports[1].Open &&
		report.Caddy.Reachable && report.TLS.Ready && report.TLS.HostnameValid && report.TLS.ChainValid
	return report
}

func normalizeIPs(values []string) []string {
	seen := make(map[string]struct{})
	var out []string
	for _, value := range values {
		for _, part := range strings.Split(value, ",") {
			part = strings.TrimSpace(part)
			if part == "" {
				continue
			}
			ip := net.ParseIP(part)
			if ip == nil {
				continue
			}
			normalized := ip.String()
			if _, ok := seen[normalized]; ok {
				continue
			}
			seen[normalized] = struct{}{}
			out = append(out, normalized)
		}
	}
	sort.Strings(out)
	return out
}

func splitIPs(addrs []net.IPAddr) ([]string, []string) {
	seen4 := make(map[string]struct{})
	seen6 := make(map[string]struct{})
	var v4, v6 []string
	for _, addr := range addrs {
		ip := addr.IP
		if ip == nil {
			continue
		}
		value := ip.String()
		if v := ip.To4(); v != nil {
			if _, ok := seen4[value]; ok {
				continue
			}
			seen4[value] = struct{}{}
			v4 = append(v4, value)
		} else {
			if _, ok := seen6[value]; ok {
				continue
			}
			seen6[value] = struct{}{}
			v6 = append(v6, value)
		}
	}
	sort.Strings(v4)
	sort.Strings(v6)
	return v4, v6
}

func compare(a, aaaa, expected []string) (matched, unexpected []string) {
	expectedSet := make(map[string]struct{}, len(expected))
	for _, value := range expected {
		expectedSet[value] = struct{}{}
	}
	seen := make(map[string]struct{})
	for _, value := range append(append([]string(nil), a...), aaaa...) {
		if _, ok := seen[value]; ok {
			continue
		}
		seen[value] = struct{}{}
		if _, ok := expectedSet[value]; ok {
			matched = append(matched, value)
		} else {
			unexpected = append(unexpected, value)
		}
	}
	sort.Strings(matched)
	sort.Strings(unexpected)
	return matched, unexpected
}

func probePort(ctx context.Context, dial func(context.Context, string, string) (net.Conn, error), domain string, port int) PortReport {
	result := PortReport{Port: port}
	dialCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	conn, err := dial(dialCtx, "tcp", net.JoinHostPort(domain, fmt.Sprint(port)))
	if err != nil {
		result.Error = err.Error()
		return result
	}
	result.Open = true
	_ = conn.Close()
	return result
}

func probeTLS(ctx context.Context, dial func(context.Context, string, string) (net.Conn, error), roots *x509.CertPool, domain string, timeout time.Duration, now time.Time) TLSReport {
	var report TLSReport
	dialCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	raw, err := dial(dialCtx, "tcp", net.JoinHostPort(domain, "443"))
	if err != nil {
		report.Error = err.Error()
		return report
	}
	defer raw.Close()
	conn := tls.Client(raw, &tls.Config{
		ServerName:         domain,
		MinVersion:         tls.VersionTLS12,
		InsecureSkipVerify: true, // capture certificate details even when untrusted
	})
	handshakeCtx, handshakeCancel := context.WithTimeout(ctx, timeout)
	defer handshakeCancel()
	if err := conn.HandshakeContext(handshakeCtx); err != nil {
		report.Error = err.Error()
		return report
	}
	report.Ready = true
	state := conn.ConnectionState()
	if len(state.PeerCertificates) == 0 {
		report.Error = "server presented no certificate"
		return report
	}
	leaf := state.PeerCertificates[0]
	report.Issuer = leaf.Issuer.String()
	report.Subject = leaf.Subject.String()
	notBefore, notAfter := leaf.NotBefore.UTC(), leaf.NotAfter.UTC()
	report.NotBefore = &notBefore
	report.NotAfter = &notAfter
	report.DaysRemaining = int(leaf.NotAfter.Sub(now).Hours() / 24)
	if err := leaf.VerifyHostname(domain); err == nil {
		report.HostnameValid = true
	} else {
		report.Error = err.Error()
	}
	intermediates := x509.NewCertPool()
	for _, cert := range state.PeerCertificates[1:] {
		intermediates.AddCert(cert)
	}
	if _, err := leaf.Verify(x509.VerifyOptions{DNSName: domain, Intermediates: intermediates, Roots: roots}); err == nil {
		report.ChainValid = true
	}
	if !report.ChainValid && report.Error == "" {
		report.Error = "certificate chain is not trusted"
	}
	return report
}
