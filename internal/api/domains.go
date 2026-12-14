package api

import (
	"net/http"
	"strings"

	"github.com/varadaraj772/drydock/internal/domaincheck"
)

func (s *Server) handleDomainCheck(w http.ResponseWriter, r *http.Request) {
	domain := strings.TrimSpace(r.URL.Query().Get("domain"))
	if domain == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "domain is required"})
		return
	}
	expected := r.URL.Query()["expected_ips"]
	var caddyProbe domaincheck.CaddyProbe
	if s.caddy != nil {
		caddyProbe = s.caddy
	}
	report := domaincheck.Run(r.Context(), domaincheck.Options{
		Domain: domain, ExpectedIPs: expected, Caddy: caddyProbe,
	})
	writeJSON(w, http.StatusOK, report)
}
