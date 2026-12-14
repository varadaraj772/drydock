package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"strings"

	"github.com/varadaraj772/drydock/internal/caddy"
	"github.com/varadaraj772/drydock/internal/config"
	"github.com/varadaraj772/drydock/internal/domaincheck"
)

const domainUsage = `Usage:
  drydock domain check DOMAIN [--json] [--expect-ip IP]...

Check DNS A/AAAA records, inbound ports 80 and 443, the Caddy admin API and
the live TLS certificate. Repeat --expect-ip to compare against host addresses.
`

func domainCmd(cfg config.Config, args []string) error {
	if len(args) == 0 || args[0] == "help" || args[0] == "--help" || args[0] == "-h" {
		fmt.Print(domainUsage)
		return nil
	}
	if args[0] != "check" {
		return fmt.Errorf("unknown domain command %q", args[0])
	}
	fs := flag.NewFlagSet("drydock domain check", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	jsonOut := fs.Bool("json", false, "emit JSON diagnostics")
	var expected []string
	fs.Func("expect-ip", "expected host IP; repeatable", func(value string) error {
		expected = append(expected, value)
		return nil
	})
	fs.StringVar(&cfg.CaddySocket, "caddy-socket", cfg.CaddySocket, "Caddy admin Unix socket")
	positional, err := parseServiceArgs(fs, args[1:])
	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if len(positional) != 1 {
		return errors.New("usage: drydock domain check DOMAIN [--json] [--expect-ip IP]")
	}
	report := domaincheck.Run(context.Background(), domaincheck.Options{
		Domain: positional[0], ExpectedIPs: expected, Caddy: caddy.New(cfg.CaddySocket),
	})
	if *jsonOut {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(report); err != nil {
			return err
		}
	} else {
		fmt.Printf("Domain check: %s\n", report.Domain)
		fmt.Printf("  DNS      A=%s AAAA=%s matches=%t\n",
			strings.Join(report.DNS.A, ","), strings.Join(report.DNS.AAAA, ","), report.DNS.Matches)
		if report.DNS.Error != "" {
			fmt.Printf("           %s\n", report.DNS.Error)
		}
		for _, port := range report.Ports {
			state := "closed"
			if port.Open {
				state = "open"
			}
			fmt.Printf("  Port %-3d %s\n", port.Port, state)
		}
		caddyState := "ready"
		if !report.Caddy.Reachable {
			caddyState = report.Caddy.Error
		}
		fmt.Printf("  Caddy    %s\n", caddyState)
		tlsState := "ready"
		if !report.TLS.Ready {
			tlsState = report.TLS.Error
		}
		fmt.Printf("  TLS      %s\n", tlsState)
		if report.TLS.Ready {
			expires := "unknown"
			if report.TLS.NotAfter != nil {
				expires = report.TLS.NotAfter.Format("2006-01-02")
			}
			fmt.Printf("           issuer=%s subject=%s expires=%s (%d days)\n",
				report.TLS.Issuer, report.TLS.Subject, expires, report.TLS.DaysRemaining)
		}
		fmt.Printf("\nresult: %s\n", map[bool]string{true: "ok", false: "attention required"}[report.OK])
	}
	if !report.OK {
		return errors.New("domain check did not pass")
	}
	return nil
}
