package api

import (
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/varadaraj772/drydock/internal/db"
	"github.com/varadaraj772/drydock/internal/registry"
)

type registryDTO struct {
	ID                 string    `json:"id"`
	Name               string    `json:"name"`
	Host               string    `json:"host"`
	Username           string    `json:"username,omitempty"`
	PasswordConfigured bool      `json:"password_configured"`
	CreatedAt          time.Time `json:"created_at"`
	UpdatedAt          time.Time `json:"updated_at"`
}

func registryDTOFrom(r *db.Registry) registryDTO {
	if r == nil {
		return registryDTO{}
	}
	return registryDTO{
		ID: r.ID, Name: r.Name, Host: r.Host, Username: r.Username,
		PasswordConfigured: len(r.PasswordEnc) > 0,
		CreatedAt:          r.CreatedAt, UpdatedAt: r.UpdatedAt,
	}
}

func (s *Server) requireRegistries(w http.ResponseWriter) bool {
	if s.registries == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "registry credentials are not configured"})
		return false
	}
	return true
}

func (s *Server) handleListRegistries(w http.ResponseWriter, r *http.Request) {
	if !s.requireRegistries(w) {
		return
	}
	records, err := s.registries.List(r.Context())
	if err != nil {
		s.serverError(w, err)
		return
	}
	out := make([]registryDTO, 0, len(records))
	for i := range records {
		out = append(out, registryDTOFrom(&records[i]))
	}
	writeJSON(w, http.StatusOK, map[string]any{"registries": out})
}

type registryRequest struct {
	Name     string `json:"name"`
	Host     string `json:"host"`
	Username string `json:"username"`
	Password string `json:"password"`
}

func (s *Server) handleCreateRegistry(w http.ResponseWriter, r *http.Request) {
	if !s.requireRegistries(w) {
		return
	}
	var req registryRequest
	if err := decodeJSON(r, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	record, err := s.registries.Create(r.Context(), registry.CreateInput{
		Name: req.Name, Host: req.Host, Username: req.Username, Password: req.Password,
	})
	if err != nil {
		if strings.Contains(strings.ToLower(err.Error()), "unique") {
			writeJSON(w, http.StatusConflict, map[string]string{"error": "registry name already exists"})
			return
		}
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"registry": registryDTOFrom(record)})
}

type registryUpdateRequest struct {
	Name     *string `json:"name"`
	Host     *string `json:"host"`
	Username *string `json:"username"`
	Password *string `json:"password"`
}

func (s *Server) handleUpdateRegistry(w http.ResponseWriter, r *http.Request) {
	if !s.requireRegistries(w) {
		return
	}
	var req registryUpdateRequest
	if err := decodeJSON(r, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	record, err := s.registries.Update(r.Context(), r.PathValue("id"), registry.UpdateInput{
		Name: req.Name, Host: req.Host, Username: req.Username, Password: req.Password,
	})
	if err != nil {
		if errors.Is(err, db.ErrNotFound) {
			s.serverError(w, err)
			return
		}
		if strings.Contains(strings.ToLower(err.Error()), "unique") {
			writeJSON(w, http.StatusConflict, map[string]string{"error": "registry name already exists"})
			return
		}
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"registry": registryDTOFrom(record)})
}

func (s *Server) handleDeleteRegistry(w http.ResponseWriter, r *http.Request) {
	if !s.requireRegistries(w) {
		return
	}
	if err := s.registries.Delete(r.Context(), r.PathValue("id")); err != nil {
		s.serverError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
