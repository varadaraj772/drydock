package api

import (
	"net/http"

	diag "github.com/varadaraj772/drydock/internal/doctor"
)

func (s *Server) handleSystemDoctor(w http.ResponseWriter, r *http.Request) {
	report := diag.Run(r.Context(), diag.Options{
		Config:  s.opts.Config,
		Docker:  s.docker,
		Caddy:   s.caddy,
		Version: s.version,
	})
	writeJSON(w, http.StatusOK, report)
}
