package api

import (
	"net/http"
	"strings"

	"github.com/varadaraj772/drydock/internal/prune"
	"github.com/varadaraj772/drydock/internal/state"
)

type pruneRequest struct {
	DryRun            bool `json:"dry_run"`
	IncludeBuildCache bool `json:"include_build_cache"`
}

func (s *Server) handleSystemPrune(w http.ResponseWriter, r *http.Request) {
	if s.docker == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "Docker client is not configured"})
		return
	}
	var req pruneRequest
	if r.ContentLength != 0 {
		if err := decodeJSON(r, &req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
	}
	report, err := prune.Run(r.Context(), s.db, prune.NewDockerRuntime(s.docker), prune.Options{
		DryRun: req.DryRun, IncludeBuildCache: req.IncludeBuildCache,
		ServerID: "local", Logger: s.log,
	})
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error(), "report": report})
		return
	}
	writeJSON(w, http.StatusOK, report)
}

type gcRequest struct {
	ProjectID string `json:"project_id"`
}

func (s *Server) handleGC(w http.ResponseWriter, r *http.Request) {
	if s.gc == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "garbage collector is not configured"})
		return
	}
	var req gcRequest
	if r.ContentLength != 0 {
		_ = decodeJSON(r, &req)
	}
	if strings.TrimSpace(req.ProjectID) != "" {
		result, err := s.gc.PruneProject(r.Context(), req.ProjectID, 3)
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error(), "result": result})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"results": []any{result}})
		return
	}
	results, err := s.gc.PruneAll(r.Context())
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error(), "results": results})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"results": results})
}

func (s *Server) handleStateExport(w http.ResponseWriter, r *http.Request) {
	snapshot, err := state.BuildSnapshot(r.Context(), s.db)
	if err != nil {
		s.serverError(w, err)
		return
	}
	data, err := state.Encode(snapshot)
	if err != nil {
		s.serverError(w, err)
		return
	}
	w.Header().Set("Content-Type", "application/toml; charset=utf-8")
	w.Header().Set("Content-Disposition", `attachment; filename="drydock.toml"`)
	_, _ = w.Write(data)
}

func (s *Server) handleStateRestore(w http.ResponseWriter, r *http.Request) {
	body, err := readAllLimited(r.Body, 5<<20)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid body"})
		return
	}
	snapshot, err := state.Decode(body)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	report, err := state.NewRestorer(s.db).Restore(r.Context(), snapshot)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error(), "report": report})
		return
	}
	if s.opts.TOMLPath != "" {
		mirror := state.NewMirror(s.db, s.opts.TOMLPath)
		if err := mirror.Sync(r.Context()); err != nil {
			s.log.Warn("state mirror after restore failed", "err", err)
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"projects": report.Projects, "builds": report.Builds,
		"routes": report.Routes, "env_keys": report.EnvKeys,
	})
}
