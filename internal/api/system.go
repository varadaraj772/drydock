package api

import (
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/varadaraj772/drydock/internal/db"
	"github.com/varadaraj772/drydock/internal/docker"
	"github.com/varadaraj772/drydock/internal/node"
	"github.com/varadaraj772/drydock/internal/prune"
	"github.com/varadaraj772/drydock/internal/state"
)

type pruneRequest struct {
	DryRun            bool   `json:"dry_run"`
	IncludeBuildCache bool   `json:"include_build_cache"`
	Server            string `json:"server"`
}

func (s *Server) handleSystemPrune(w http.ResponseWriter, r *http.Request) {
	var req pruneRequest
	if r.ContentLength != 0 {
		if err := decodeJSON(r, &req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
	}
	runtime, serverID, cleanup, err := s.pruneRuntime(r, strings.TrimSpace(req.Server))
	if err != nil {
		status := http.StatusInternalServerError
		if errors.Is(err, db.ErrNotFound) {
			status = http.StatusNotFound
		} else if errors.Is(err, node.ErrUnavailable) {
			status = http.StatusServiceUnavailable
		}
		writeJSON(w, status, map[string]string{"error": err.Error()})
		return
	}
	if cleanup != nil {
		defer cleanup()
	}
	report, err := prune.Run(r.Context(), s.db, runtime, prune.Options{
		DryRun: req.DryRun, IncludeBuildCache: req.IncludeBuildCache,
		ServerID: serverID, Logger: s.log,
	})
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error(), "report": report})
		return
	}
	writeJSON(w, http.StatusOK, report)
}

func (s *Server) pruneRuntime(r *http.Request, target string) (prune.Runtime, string, func(), error) {
	if target == "" || target == db.ServerModeLocal {
		if s.docker == nil {
			return nil, "", nil, errors.New("Docker client is not configured")
		}
		return prune.NewDockerRuntime(s.docker), db.ServerModeLocal, nil, nil
	}
	ctx := r.Context()
	server, err := s.db.GetServer(ctx, target)
	if errors.Is(err, db.ErrNotFound) {
		server, err = s.db.GetServerByName(ctx, target)
	}
	if err != nil {
		if errors.Is(err, db.ErrNotFound) {
			return nil, "", nil, fmt.Errorf("%w: server %s", db.ErrNotFound, target)
		}
		return nil, "", nil, err
	}
	if server.Mode == db.ServerModeLocal {
		if s.docker == nil {
			return nil, "", nil, errors.New("Docker client is not configured")
		}
		return prune.NewDockerRuntime(s.docker), db.ServerModeLocal, nil, nil
	}
	if s.nodes == nil {
		return nil, "", nil, fmt.Errorf("%w: node manager is not configured", node.ErrUnavailable)
	}
	var client node.NodeClient
	if server.Mode == db.ServerModeAgent {
		registered, ok := s.nodes.Lookup(server.ID)
		if !ok || registered == nil {
			return nil, "", nil, fmt.Errorf("%w: agent node %s is offline", node.ErrUnavailable, server.Name)
		}
		client = registered
	} else {
		client, err = s.nodes.Get(ctx, server.ID)
		if err != nil {
			return nil, "", nil, err
		}
	}
	dockerHTTP := client.DockerHTTPClient()
	if dockerHTTP == nil {
		return nil, "", nil, fmt.Errorf("%w: node %s has no Docker client", node.ErrUnavailable, server.Name)
	}
	dockerClient, err := docker.NewFromHTTPClient(dockerHTTP)
	if err != nil {
		return nil, "", nil, err
	}
	cleanup := func() { _ = dockerClient.Close() }
	return prune.NewDockerRuntime(dockerClient), server.ID, cleanup, nil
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
