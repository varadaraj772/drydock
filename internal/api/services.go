package api

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/varadaraj772/drydock/internal/addons"
	"github.com/varadaraj772/drydock/internal/db"
)

type serviceDTO struct {
	ID                 string    `json:"id"`
	Name               string    `json:"name"`
	Engine             string    `json:"engine"`
	Image              string    `json:"image"`
	Username           string    `json:"username,omitempty"`
	DatabaseName       string    `json:"database_name,omitempty"`
	MemoryLimitMB      int64     `json:"memory_limit_mb"`
	CPUCores           float64   `json:"cpu_cores"`
	PidsLimit          int64     `json:"pids_limit"`
	ExposePort         bool      `json:"expose_port"`
	VolumeName         string    `json:"volume_name"`
	PasswordConfigured bool      `json:"password_configured"`
	Host               string    `json:"host"`
	Port               int       `json:"port"`
	State              string    `json:"state"`
	ContainerID        string    `json:"container_id,omitempty"`
	HostPort           int       `json:"host_port,omitempty"`
	StatusError        string    `json:"status_error,omitempty"`
	LinkedProjects     []string  `json:"linked_projects"`
	Warning            string    `json:"warning"`
	CreatedAt          time.Time `json:"created_at"`
	UpdatedAt          time.Time `json:"updated_at"`
}

func (s *Server) serviceView(ctx context.Context, service *db.Service) serviceDTO {
	if service == nil {
		return serviceDTO{}
	}
	image := service.Image
	if image == "" {
		image = addons.DefaultImage(service.Engine)
	}
	status := s.services.Status(ctx, service)
	linked, _ := s.services.LinkedProjectIDs(ctx, service.ID)
	if linked == nil {
		linked = []string{}
	}
	return serviceDTO{
		ID: service.ID, Name: service.Name, Engine: service.Engine, Image: image,
		Username: service.Username, DatabaseName: service.DatabaseName,
		MemoryLimitMB: service.MemoryLimitMB, CPUCores: service.CPUCores,
		PidsLimit: service.PidsLimit, ExposePort: service.ExposePort,
		VolumeName: service.VolumeName, PasswordConfigured: len(service.PasswordEnc) > 0,
		Host: addons.Hostname(service.Name), Port: addons.DefaultPort(service.Engine),
		State: status.State, ContainerID: status.ContainerID, HostPort: status.HostPort,
		StatusError: status.Error, LinkedProjects: linked, Warning: addons.InitializationWarning,
		CreatedAt: service.CreatedAt, UpdatedAt: service.UpdatedAt,
	}
}

type serviceCreateRequest struct {
	Name          string  `json:"name"`
	Engine        string  `json:"engine"`
	Image         string  `json:"image"`
	Username      string  `json:"username"`
	Password      string  `json:"password"`
	DatabaseName  string  `json:"database_name"`
	MemoryLimitMB int64   `json:"memory_limit_mb"`
	CPUCores      float64 `json:"cpu_cores"`
	PidsLimit     int64   `json:"pids_limit"`
	ExposePort    bool    `json:"expose_port"`
}

type serviceUpdateRequest struct {
	Image         *string  `json:"image"`
	Username      *string  `json:"username"`
	Password      *string  `json:"password"`
	DatabaseName  *string  `json:"database_name"`
	MemoryLimitMB *int64   `json:"memory_limit_mb"`
	CPUCores      *float64 `json:"cpu_cores"`
	PidsLimit     *int64   `json:"pids_limit"`
	ExposePort    *bool    `json:"expose_port"`
}

func (s *Server) requireServices(w http.ResponseWriter) bool {
	if s.services == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "database services are not configured"})
		return false
	}
	return true
}

func (s *Server) handleListServices(w http.ResponseWriter, r *http.Request) {
	if !s.requireServices(w) {
		return
	}
	services, err := s.services.List(r.Context())
	if err != nil {
		s.serverError(w, err)
		return
	}
	out := make([]serviceDTO, 0, len(services))
	for i := range services {
		out = append(out, s.serviceView(r.Context(), &services[i]))
	}
	writeJSON(w, http.StatusOK, map[string]any{"services": out, "warning": addons.InitializationWarning})
}

func (s *Server) handleCreateService(w http.ResponseWriter, r *http.Request) {
	if !s.requireServices(w) {
		return
	}
	var req serviceCreateRequest
	if err := decodeJSON(r, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	service, err := s.services.Create(r.Context(), addons.CreateInput{
		Name: req.Name, Engine: req.Engine, Image: req.Image, Username: req.Username,
		Password: req.Password, DatabaseName: req.DatabaseName,
		MemoryLimitMB: req.MemoryLimitMB, CPUCores: req.CPUCores, PidsLimit: req.PidsLimit,
		ExposePort: req.ExposePort,
	})
	if err != nil {
		if strings.Contains(strings.ToLower(err.Error()), "unique") {
			writeJSON(w, http.StatusConflict, map[string]string{"error": "service name already exists"})
			return
		}
		s.serverError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{
		"service": s.serviceView(r.Context(), service),
		"warning": addons.InitializationWarning,
	})
}

func (s *Server) handleGetService(w http.ResponseWriter, r *http.Request) {
	if !s.requireServices(w) {
		return
	}
	service, err := s.services.Get(r.Context(), r.PathValue("id"))
	if err != nil {
		s.serverError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"service": s.serviceView(r.Context(), service)})
}

func (s *Server) handleUpdateService(w http.ResponseWriter, r *http.Request) {
	if !s.requireServices(w) {
		return
	}
	service, err := s.services.Get(r.Context(), r.PathValue("id"))
	if err != nil {
		s.serverError(w, err)
		return
	}
	var req serviceUpdateRequest
	if err := decodeJSON(r, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	service, err = s.services.Update(r.Context(), service, addons.UpdateInput{
		Image: req.Image, Username: req.Username, Password: req.Password,
		DatabaseName: req.DatabaseName, MemoryLimitMB: req.MemoryLimitMB,
		CPUCores: req.CPUCores, PidsLimit: req.PidsLimit, ExposePort: req.ExposePort,
	})
	if err != nil {
		s.serverError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"service": s.serviceView(r.Context(), service),
		"warning": addons.InitializationWarning,
	})
}

func (s *Server) handleDeleteService(w http.ResponseWriter, r *http.Request) {
	if !s.requireServices(w) {
		return
	}
	service, err := s.services.Get(r.Context(), r.PathValue("id"))
	if err != nil {
		s.serverError(w, err)
		return
	}
	deleteVolume, _ := strconv.ParseBool(r.URL.Query().Get("delete_volume"))
	if err := s.services.Delete(r.Context(), service, deleteVolume); err != nil {
		s.serverError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleServiceAction(w http.ResponseWriter, r *http.Request) {
	if !s.requireServices(w) {
		return
	}
	service, err := s.services.Get(r.Context(), r.PathValue("id"))
	if err != nil {
		s.serverError(w, err)
		return
	}
	switch r.PathValue("action") {
	case "start":
		err = s.services.Start(r.Context(), service)
	case "stop":
		err = s.services.Stop(r.Context(), service)
	case "restart":
		err = s.services.Restart(r.Context(), service)
	default:
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "unknown service action"})
		return
	}
	if err != nil {
		s.serverError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"service": s.serviceView(r.Context(), service)})
}

func (s *Server) handleServiceStatus(w http.ResponseWriter, r *http.Request) {
	if !s.requireServices(w) {
		return
	}
	service, err := s.services.Get(r.Context(), r.PathValue("id"))
	if err != nil {
		s.serverError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"service": s.serviceView(r.Context(), service)})
}

func (s *Server) handleProjectServices(w http.ResponseWriter, r *http.Request) {
	if !s.requireServices(w) {
		return
	}
	projectID := r.PathValue("id")
	if !s.projectAccess(w, r, projectID) {
		return
	}
	services, err := s.services.ProjectServices(r.Context(), projectID)
	if err != nil {
		s.serverError(w, err)
		return
	}
	out := make([]serviceDTO, 0, len(services))
	for i := range services {
		out = append(out, s.serviceView(r.Context(), &services[i]))
	}
	writeJSON(w, http.StatusOK, map[string]any{"services": out, "warning": addons.LinkWarning})
}

type serviceLinkRequest struct {
	ServiceID string `json:"service_id"`
}

func (s *Server) handleLinkService(w http.ResponseWriter, r *http.Request) {
	if !s.requireServices(w) {
		return
	}
	projectID := r.PathValue("id")
	if !s.projectAccess(w, r, projectID) {
		return
	}
	var req serviceLinkRequest
	if err := decodeJSON(r, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	if err := s.services.Link(r.Context(), projectID, req.ServiceID); err != nil {
		s.serverError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"status": "linked", "warning": addons.LinkWarning})
}

func (s *Server) handleUnlinkService(w http.ResponseWriter, r *http.Request) {
	if !s.requireServices(w) {
		return
	}
	projectID := r.PathValue("id")
	if !s.projectAccess(w, r, projectID) {
		return
	}
	if err := s.services.Unlink(r.Context(), projectID, r.PathValue("serviceID")); err != nil {
		if errors.Is(err, db.ErrNotFound) {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "service link not found"})
			return
		}
		s.serverError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
