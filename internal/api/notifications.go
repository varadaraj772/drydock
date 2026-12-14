package api

import (
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/varadaraj772/drydock/internal/db"
	"github.com/varadaraj772/drydock/internal/notify"
)

type notificationDTO struct {
	ID         string    `json:"id"`
	Name       string    `json:"name"`
	Kind       string    `json:"kind"`
	ChatID     string    `json:"chat_id,omitempty"`
	Enabled    bool      `json:"enabled"`
	Configured bool      `json:"configured"`
	CreatedAt  time.Time `json:"created_at"`
	UpdatedAt  time.Time `json:"updated_at"`
}

func notificationDTOFrom(t *db.NotificationTarget) notificationDTO {
	if t == nil {
		return notificationDTO{}
	}
	return notificationDTO{
		ID: t.ID, Name: t.Name, Kind: t.Kind, ChatID: t.ChatID, Enabled: t.Enabled,
		Configured: len(t.URLEnc) > 0, CreatedAt: t.CreatedAt, UpdatedAt: t.UpdatedAt,
	}
}

func (s *Server) requireNotifications(w http.ResponseWriter) bool {
	if s.notifier == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "notifications are not configured"})
		return false
	}
	return true
}

func (s *Server) handleListNotifications(w http.ResponseWriter, r *http.Request) {
	if !s.requireNotifications(w) {
		return
	}
	targets, err := s.notifier.List(r.Context())
	if err != nil {
		s.serverError(w, err)
		return
	}
	out := make([]notificationDTO, 0, len(targets))
	for i := range targets {
		out = append(out, notificationDTOFrom(&targets[i]))
	}
	writeJSON(w, http.StatusOK, map[string]any{"notifications": out})
}

type notificationRequest struct {
	Name    string `json:"name"`
	Kind    string `json:"kind"`
	URL     string `json:"url"`
	ChatID  string `json:"chat_id"`
	Enabled *bool  `json:"enabled"`
}

func (s *Server) handleCreateNotification(w http.ResponseWriter, r *http.Request) {
	if !s.requireNotifications(w) {
		return
	}
	var req notificationRequest
	if err := decodeJSON(r, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	enabled := true
	if req.Enabled != nil {
		enabled = *req.Enabled
	}
	target, err := s.notifier.Create(r.Context(), notify.CreateInput{
		Name: req.Name, Kind: req.Kind, URL: req.URL, ChatID: req.ChatID, Enabled: enabled,
	})
	if err != nil {
		if strings.Contains(strings.ToLower(err.Error()), "unique") {
			writeJSON(w, http.StatusConflict, map[string]string{"error": "notification name already exists"})
			return
		}
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"notification": notificationDTOFrom(target)})
}

type notificationUpdateRequest struct {
	Name    *string `json:"name"`
	Kind    *string `json:"kind"`
	URL     *string `json:"url"`
	ChatID  *string `json:"chat_id"`
	Enabled *bool   `json:"enabled"`
}

func (s *Server) handleUpdateNotification(w http.ResponseWriter, r *http.Request) {
	if !s.requireNotifications(w) {
		return
	}
	var req notificationUpdateRequest
	if err := decodeJSON(r, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	target, err := s.notifier.Update(r.Context(), r.PathValue("id"), notify.UpdateInput{
		Name: req.Name, Kind: req.Kind, URL: req.URL, ChatID: req.ChatID, Enabled: req.Enabled,
	})
	if err != nil {
		if errors.Is(err, db.ErrNotFound) {
			s.serverError(w, err)
			return
		}
		if strings.Contains(strings.ToLower(err.Error()), "unique") {
			writeJSON(w, http.StatusConflict, map[string]string{"error": "notification name already exists"})
			return
		}
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"notification": notificationDTOFrom(target)})
}

func (s *Server) handleDeleteNotification(w http.ResponseWriter, r *http.Request) {
	if !s.requireNotifications(w) {
		return
	}
	if err := s.notifier.Delete(r.Context(), r.PathValue("id")); err != nil {
		s.serverError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleTestNotification(w http.ResponseWriter, r *http.Request) {
	if !s.requireNotifications(w) {
		return
	}
	if err := s.notifier.Test(r.Context(), r.PathValue("id")); err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"sent": true})
}
