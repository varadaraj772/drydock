package api

import (
	"errors"
	"net/http"

	"github.com/varadaraj772/drydock/internal/templates"
)

func (s *Server) handleListTemplates(w http.ResponseWriter, r *http.Request) {
	list, err := templates.All()
	if err != nil {
		s.serverError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"templates": list})
}

func (s *Server) handleGetTemplate(w http.ResponseWriter, r *http.Request) {
	template, err := templates.Get(r.PathValue("id"))
	if err != nil {
		s.writeTemplateError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"template": template})
}

type templateDeployRequest struct {
	Name   string `json:"name"`
	Domain string `json:"domain"`
	DryRun bool   `json:"dry_run"`
}

func (s *Server) handleDeployTemplate(w http.ResponseWriter, r *http.Request) {
	var req templateDeployRequest
	if err := decodeJSON(r, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	id := r.PathValue("id")
	input := templates.DeployInput{
		Name: req.Name, Domain: req.Domain, OwnerID: currentUser(r).ID,
	}
	if req.DryRun {
		plan, err := templates.Preview(id, input)
		if err != nil {
			s.writeTemplateError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"preview": plan})
		return
	}
	if s.templateSvc == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "template service is not configured"})
		return
	}
	result, err := s.templateSvc.Deploy(r.Context(), id, input)
	if err != nil {
		s.writeTemplateError(w, err)
		return
	}
	response := map[string]any{
		"project":           s.projectView(r.Context(), result.Project),
		"deployment":        deploymentDTOFrom(result.Deployment),
		"addons":            result.Addons,
		"env_keys":          result.EnvKeys,
		"generated_secrets": result.GeneratedSecrets,
	}
	writeJSON(w, http.StatusCreated, response)
}

func (s *Server) writeTemplateError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, templates.ErrNotFound):
		writeJSON(w, http.StatusNotFound, map[string]string{"error": err.Error()})
	case errors.Is(err, templates.ErrInvalid):
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
	case errors.Is(err, templates.ErrConflict):
		writeJSON(w, http.StatusConflict, map[string]string{"error": err.Error()})
	case errors.Is(err, templates.ErrUnavailable):
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": err.Error()})
	default:
		s.serverError(w, err)
	}
}
