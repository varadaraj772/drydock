package addons

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/varadaraj772/drydock/internal/db"
	"github.com/varadaraj772/drydock/internal/docker"
)

// Backup streams a native engine backup to outPath.
func (m *Manager) Backup(ctx context.Context, service *db.Service, outPath string) (int64, error) {
	if service == nil {
		return 0, errors.New("addons: service is required")
	}
	if strings.TrimSpace(outPath) == "" {
		return 0, errors.New("addons: backup destination is required")
	}
	if _, err := os.Stat(outPath); err == nil {
		return 0, fmt.Errorf("addons: backup destination %s already exists", outPath)
	} else if !errors.Is(err, os.ErrNotExist) {
		return 0, err
	}
	info, err := m.requireRunning(ctx, service)
	if err != nil {
		return 0, err
	}
	password, err := m.openPassword(service)
	if err != nil {
		return 0, err
	}
	dir := filepath.Dir(outPath)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return 0, err
	}
	tmp, err := os.CreateTemp(dir, ".drydock-service-backup-*")
	if err != nil {
		return 0, err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)

	switch service.Engine {
	case db.ServicePostgres, db.ServiceMongoDB:
		cmd, env := BackupCommand(service, password)
		var stderr bytes.Buffer
		if err := m.Runtime.Exec(ctx, info.ID, cmd, env, nil, tmp, &stderr); err != nil {
			tmp.Close()
			if msg := strings.TrimSpace(stderr.String()); msg != "" {
				return 0, fmt.Errorf("%w: %s", err, msg)
			}
			return 0, err
		}
	case db.ServiceRedis:
		if err := m.Runtime.Exec(ctx, info.ID, RedisSaveCommand(password), nil, nil, io.Discard, io.Discard); err != nil {
			tmp.Close()
			return 0, err
		}
		if err := WaitForBGSave(ctx, m, service, password, 30*time.Second); err != nil {
			tmp.Close()
			return 0, err
		}
		reader, err := m.Runtime.CopyFromContainer(ctx, info.ID, "/data")
		if err != nil {
			tmp.Close()
			return 0, err
		}
		_, copyErr := io.Copy(tmp, reader)
		closeErr := reader.Close()
		if copyErr != nil {
			tmp.Close()
			return 0, copyErr
		}
		if closeErr != nil {
			tmp.Close()
			return 0, closeErr
		}
	default:
		tmp.Close()
		return 0, fmt.Errorf("addons: backup is not supported for %s", service.Engine)
	}

	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return 0, err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return 0, err
	}
	if err := tmp.Close(); err != nil {
		return 0, err
	}
	if err := os.Rename(tmpName, outPath); err != nil {
		return 0, err
	}
	if dirHandle, err := os.Open(dir); err == nil {
		_ = dirHandle.Sync()
		_ = dirHandle.Close()
	}
	stat, err := os.Stat(outPath)
	if err != nil {
		return 0, err
	}
	return stat.Size(), nil
}

// Restore streams a native engine backup from inPath.
func (m *Manager) Restore(ctx context.Context, service *db.Service, inPath string) error {
	if service == nil {
		return errors.New("addons: service is required")
	}
	file, err := os.Open(inPath)
	if err != nil {
		return err
	}
	defer file.Close()
	info, err := m.Runtime.Inspect(ctx, ContainerName(service.Name))
	if err != nil {
		if docker.IsNotFound(err) {
			return errors.New("addons: service container does not exist; start it first")
		}
		return err
	}
	password, err := m.openPassword(service)
	if err != nil {
		return err
	}
	switch service.Engine {
	case db.ServicePostgres, db.ServiceMongoDB:
		if !info.Running {
			return errors.New("addons: service must be running for restore")
		}
		cmd, env := RestoreCommand(service, password)
		var stderr bytes.Buffer
		if err := m.Runtime.Exec(ctx, info.ID, cmd, env, file, io.Discard, &stderr); err != nil {
			if msg := strings.TrimSpace(stderr.String()); msg != "" {
				return fmt.Errorf("%w: %s", err, msg)
			}
			return err
		}
		return nil
	case db.ServiceRedis:
		if err := m.Runtime.Stop(ctx, info.ID, StopTimeout(service.Engine)); err != nil {
			return err
		}
		// The archive from /data is rebased with its base directory, so extract
		// at / to recreate /data exactly.
		if err := m.Runtime.CopyToContainer(ctx, info.ID, "/", file); err != nil {
			_ = m.Runtime.StartContainer(ctx, info.ID)
			return err
		}
		return m.Runtime.StartContainer(ctx, info.ID)
	default:
		return fmt.Errorf("addons: restore is not supported for %s", service.Engine)
	}
}

func (m *Manager) requireRunning(ctx context.Context, service *db.Service) (docker.ContainerInfo, error) {
	info, err := m.Runtime.Inspect(ctx, ContainerName(service.Name))
	if err != nil {
		if docker.IsNotFound(err) {
			return docker.ContainerInfo{}, errors.New("addons: service container does not exist; start it first")
		}
		return docker.ContainerInfo{}, err
	}
	if !info.Running {
		return docker.ContainerInfo{}, errors.New("addons: service container is not running")
	}
	return info, nil
}

// WaitForBGSave can be used by callers that need Redis persistence to settle.
// It is exported for tests and operator tooling; backups call BGSAVE inside the
// container and archive /data immediately after the command returns.
func WaitForBGSave(ctx context.Context, m *Manager, service *db.Service, password string, timeout time.Duration) error {
	info, err := m.requireRunning(ctx, service)
	if err != nil {
		return err
	}
	deadline := time.Now().Add(timeout)
	for {
		var out bytes.Buffer
		if err := m.Runtime.Exec(ctx, info.ID,
			[]string{"redis-cli", "-a", password, "--no-auth-warning", "INFO", "persistence"},
			nil, nil, &out, io.Discard); err != nil {
			return err
		}
		if !strings.Contains(out.String(), "rdb_bgsave_in_progress:1") {
			return nil
		}
		if !time.Now().Before(deadline) {
			return errors.New("addons: redis background save timed out")
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(250 * time.Millisecond):
		}
	}
}
