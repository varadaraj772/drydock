package api

import (
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/varadaraj772/drydock/internal/backup"
	"github.com/varadaraj772/drydock/internal/db"
	"github.com/varadaraj772/drydock/internal/metrics"
	"github.com/varadaraj772/drydock/internal/pipeline"
)

func (s *Server) handleProjectReload(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !s.projectAccess(w, r, id) {
		return
	}
	if s.pipeline == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "deployment engine is not configured"})
		return
	}
	dep, err := s.pipeline.ReloadProject(r.Context(), id)
	if err != nil {
		if errors.Is(err, pipeline.ErrNoLocalImage) {
			writeJSON(w, http.StatusConflict, map[string]string{
				"error": "project has no active or checkpointed local image; deploy it once before reloading",
				"code":  "no_local_image",
			})
			return
		}
		s.serverError(w, err)
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]any{"deployment": deploymentDTOFrom(dep)})
}

func (s *Server) handleProjectMetrics(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !s.projectAccess(w, r, id) {
		return
	}
	if _, err := s.db.GetProject(r.Context(), id); err != nil {
		s.serverError(w, err)
		return
	}
	report, err := metrics.Query(r.Context(), s.db, id, strings.TrimSpace(r.URL.Query().Get("window")))
	if err != nil {
		if errors.Is(err, metrics.ErrInvalidWindow) {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		s.serverError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, report)
}

type backupConfigDTO struct {
	Enabled         bool      `json:"backup_enabled"`
	Interval        string    `json:"backup_interval"`
	Dir             string    `json:"backup_dir"`
	RetentionCount  int       `json:"backup_retention_count"`
	IncludeServices bool      `json:"backup_include_services"`
	LastRunAt       time.Time `json:"last_run_at,omitempty"`
	LastStatus      string    `json:"last_status,omitempty"`
	LastError       string    `json:"last_error,omitempty"`
	UpdatedAt       time.Time `json:"updated_at"`
}

func backupConfigDTOFrom(cfg *db.BackupConfig) backupConfigDTO {
	if cfg == nil {
		return backupConfigDTO{}
	}
	return backupConfigDTO{
		Enabled: cfg.Enabled, Interval: cfg.Interval, Dir: cfg.Dir,
		RetentionCount: cfg.RetentionCount, IncludeServices: cfg.IncludeServices,
		LastRunAt: cfg.LastRunAt, LastStatus: cfg.LastStatus, LastError: cfg.LastError,
		UpdatedAt: cfg.UpdatedAt,
	}
}

type backupRunDTO struct {
	ID           string    `json:"id"`
	StartedAt    time.Time `json:"started_at"`
	FinishedAt   time.Time `json:"finished_at"`
	Status       string    `json:"status"`
	SnapshotPath string    `json:"snapshot_path,omitempty"`
	SnapshotSize int64     `json:"snapshot_size"`
	ServiceFiles int       `json:"service_files"`
	Pruned       int       `json:"pruned"`
	Error        string    `json:"error,omitempty"`
}

func (s *Server) requireBackups(w http.ResponseWriter) bool {
	if s.backups == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "backup manager is not configured"})
		return false
	}
	return true
}

func (s *Server) handleListBackups(w http.ResponseWriter, r *http.Request) {
	if !s.requireBackups(w) {
		return
	}
	cfg, err := s.backups.Config(r.Context())
	if err != nil {
		s.serverError(w, err)
		return
	}
	runs, err := s.db.ListBackupRuns(r.Context(), 25)
	if err != nil {
		s.serverError(w, err)
		return
	}
	snapshots, err := s.backups.ListSnapshots(r.Context())
	if err != nil {
		s.serverError(w, err)
		return
	}
	runDTOs := make([]backupRunDTO, 0, len(runs))
	for _, run := range runs {
		runDTOs = append(runDTOs, backupRunDTO{
			ID: run.ID, StartedAt: run.StartedAt, FinishedAt: run.FinishedAt,
			Status: run.Status, SnapshotPath: run.SnapshotPath, SnapshotSize: run.SnapshotSize,
			ServiceFiles: run.ServiceFiles, Pruned: run.Pruned, Error: run.Error,
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"config":    backupConfigDTOFrom(cfg),
		"runs":      runDTOs,
		"snapshots": snapshots,
	})
}

func (s *Server) handleGetBackupConfig(w http.ResponseWriter, r *http.Request) {
	if !s.requireBackups(w) {
		return
	}
	cfg, err := s.backups.Config(r.Context())
	if err != nil {
		s.serverError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"config": backupConfigDTOFrom(cfg)})
}

type backupConfigRequest struct {
	Enabled         *bool   `json:"backup_enabled"`
	Interval        *string `json:"backup_interval"`
	Dir             *string `json:"backup_dir"`
	RetentionCount  *int    `json:"backup_retention_count"`
	IncludeServices *bool   `json:"backup_include_services"`
}

func (s *Server) handleUpdateBackupConfig(w http.ResponseWriter, r *http.Request) {
	if !s.requireBackups(w) {
		return
	}
	var req backupConfigRequest
	if err := decodeJSON(r, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	cfg, err := s.backups.UpdateSchedule(r.Context(), backup.ScheduleInput{
		Enabled: req.Enabled, Interval: req.Interval, Dir: req.Dir,
		RetentionCount: req.RetentionCount, IncludeServices: req.IncludeServices,
	})
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"config": backupConfigDTOFrom(cfg)})
}

func (s *Server) handleRunBackup(w http.ResponseWriter, r *http.Request) {
	if !s.requireBackups(w) {
		return
	}
	result, err := s.backups.RunScheduled(r.Context())
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error(), "result": result})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"result": result})
}
