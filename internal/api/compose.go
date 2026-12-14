package api

import (
	"net/http"
	"strings"

	"github.com/varadaraj772/drydock/internal/compose"
)

type composeRequest struct {
	Compose      string `json:"compose"`
	DomainSuffix string `json:"domain_suffix"`
}

func (s *Server) parseComposeRequest(w http.ResponseWriter, r *http.Request) (*compose.Plan, string, bool) {
	var req composeRequest
	if err := decodeJSON(r, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return nil, "", false
	}
	if strings.TrimSpace(req.Compose) == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "compose document is required"})
		return nil, "", false
	}
	plan, err := compose.Parse([]byte(req.Compose))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return nil, "", false
	}
	return plan, strings.TrimSpace(req.DomainSuffix), true
}

func (s *Server) handleComposePreview(w http.ResponseWriter, r *http.Request) {
	plan, _, ok := s.parseComposeRequest(w, r)
	if !ok {
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"preview": plan.Preview})
}

func (s *Server) handleComposeApply(w http.ResponseWriter, r *http.Request) {
	plan, suffix, ok := s.parseComposeRequest(w, r)
	if !ok {
		return
	}
	importer := compose.Importer{DB: s.db, Secrets: s.secrets, Services: s.services, Logger: s.log}
	result, err := importer.Apply(r.Context(), plan, suffix)
	if err != nil {
		writeJSON(w, http.StatusMultiStatus, map[string]any{
			"error": err.Error(), "result": result, "preview": plan.Preview,
		})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"result": result, "preview": plan.Preview})
}
