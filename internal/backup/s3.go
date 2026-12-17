package backup

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/varadaraj772/drydock/internal/crypto"
	"github.com/varadaraj772/drydock/internal/db"
	"github.com/varadaraj772/drydock/internal/s3"
	"github.com/varadaraj772/drydock/internal/secrets"
)

// Upload status values recorded on backup_runs.
const (
	UploadStatusSuccess = "success"
	UploadStatusFailed  = "failed"
	UploadStatusSkipped = "skipped"
)

// S3TestResult describes a successful bucket connectivity probe.
type S3TestResult struct {
	OK         bool   `json:"ok"`
	Endpoint   string `json:"endpoint"`
	Region     string `json:"region"`
	Bucket     string `json:"bucket"`
	Prefix     string `json:"prefix"`
	Addressing string `json:"addressing"`
	PathStyle  bool   `json:"force_path_style"`
}

// PullResult summarizes one downloaded remote backup object.
type PullResult struct {
	Key     string `json:"key"`
	OutPath string `json:"out_path"`
	Bytes   int64  `json:"bytes"`
}

func normalizePrefix(prefix string) string {
	p := strings.TrimSpace(prefix)
	if p == "" {
		p = db.DefaultS3Prefix
	}
	p = strings.TrimLeft(p, "/")
	if !strings.HasSuffix(p, "/") {
		p += "/"
	}
	return p
}

func (m *Manager) newS3Client(ctx context.Context, cfg *db.BackupConfig) (*s3.Client, error) {
	if cfg == nil {
		return nil, errors.New("backup: config is required")
	}
	if len(cfg.S3AccessKeyEnc) == 0 || len(cfg.S3SecretKeyEnc) == 0 {
		return nil, errors.New("backup: S3 access key and secret key are not configured")
	}
	if m.Secrets == nil {
		return nil, errors.New("backup: secrets manager is required to decrypt S3 credentials")
	}
	access, err := m.Secrets.OpenInstance(
		secrets.BackupS3AccessKeyName, secrets.BackupS3AccessKeyKind, cfg.S3AccessKeyEnc,
	)
	if err != nil {
		return nil, fmt.Errorf("backup: decrypt S3 access key: %w", err)
	}
	secret, err := m.Secrets.OpenInstance(
		secrets.BackupS3SecretKeyName, secrets.BackupS3SecretKeyKind, cfg.S3SecretKeyEnc,
	)
	if err != nil {
		return nil, fmt.Errorf("backup: decrypt S3 secret key: %w", err)
	}
	defer crypto.Zero(access)
	defer crypto.Zero(secret)
	region := strings.TrimSpace(cfg.S3Region)
	if region == "" {
		region = db.DefaultS3Region
	}
	client, err := s3.NewClient(s3.Config{
		Endpoint:       strings.TrimSpace(cfg.S3Endpoint),
		Region:         region,
		Bucket:         strings.TrimSpace(cfg.S3Bucket),
		Prefix:         cfg.S3Prefix,
		AccessKey:      string(access),
		SecretKey:      string(secret),
		ForcePathStyle: cfg.S3ForcePathStyle,
	}, m.HTTPClient)
	if err != nil {
		return nil, err
	}
	return client, nil
}

// TestS3 verifies connectivity and credentials against the configured bucket.
// It works even when scheduled S3 uploads are disabled, so operators can
// validate settings before enabling them.
func (m *Manager) TestS3(ctx context.Context) (*S3TestResult, error) {
	if m == nil || m.DB == nil {
		return nil, errors.New("backup: database is required")
	}
	cfg, err := m.EnsureConfig(ctx)
	if err != nil {
		return nil, err
	}
	client, err := m.newS3Client(ctx, cfg)
	if err != nil {
		return nil, err
	}
	prefix := normalizePrefix(cfg.S3Prefix)
	if err := client.Probe(ctx, prefix); err != nil {
		return nil, err
	}
	normalized := client.Config()
	return &S3TestResult{
		OK:         true,
		Endpoint:   normalized.Endpoint,
		Region:     normalized.Region,
		Bucket:     normalized.Bucket,
		Prefix:     prefix,
		Addressing: client.Addressing(),
		PathStyle:  cfg.S3ForcePathStyle,
	}, nil
}

func (m *Manager) uploadRun(ctx context.Context, cfg *db.BackupConfig, snapshotPath string, servicePaths []string) (string, string, string) {
	client, err := m.newS3Client(ctx, cfg)
	if err != nil {
		return UploadStatusFailed, "", err.Error()
	}
	prefix := normalizePrefix(cfg.S3Prefix)
	snapshotKey := prefix + filepath.Base(snapshotPath)
	if err := client.PutFile(ctx, snapshotKey, snapshotPath); err != nil {
		return UploadStatusFailed, "", fmt.Sprintf("upload snapshot: %v", err)
	}
	// Verify the local snapshot still passes integrity checks after the
	// upload path started. A valid local file is never removed on failure.
	if err := db.ValidateBackup(ctx, snapshotPath); err != nil {
		return UploadStatusFailed, snapshotKey, fmt.Sprintf("verify snapshot after upload: %v", err)
	}
	for _, path := range servicePaths {
		key := prefix + filepath.Base(path)
		if err := client.PutFile(ctx, key, path); err != nil {
			return UploadStatusFailed, snapshotKey, fmt.Sprintf("upload service dump: %v", err)
		}
	}
	if _, err := m.pruneRemoteWithClient(ctx, client, cfg.S3RetentionCount); err != nil {
		return UploadStatusFailed, snapshotKey, fmt.Sprintf("prune remote backups: %v", err)
	}
	return UploadStatusSuccess, snapshotKey, ""
}

func (m *Manager) pruneRemoteWithClient(ctx context.Context, client *s3.Client, keep int) (int, error) {
	if keep <= 0 {
		return 0, errors.New("backup: S3 retention count must be at least 1")
	}
	cfg, err := m.EnsureConfig(ctx)
	if err != nil {
		return 0, err
	}
	prefix := normalizePrefix(cfg.S3Prefix)
	objects, err := client.ListObjects(ctx, prefix)
	if err != nil {
		return 0, err
	}
	plan := planRemotePrune(objects, prefix, keep)
	var errs []error
	removed := 0
	for _, object := range plan {
		if err := client.DeleteObject(ctx, object.Key); err != nil {
			errs = append(errs, fmt.Errorf("delete %s: %w", object.Key, err))
			continue
		}
		removed++
	}
	return removed, errors.Join(errs...)
}

// planRemotePrune is deterministic: timestamped sets are ordered newest first
// and older sets are deleted in descending timestamp order, with object keys
// sorted within each set. Objects that do not match Drydock backup filenames,
// or that are outside prefix, are never selected.
func planRemotePrune(objects []s3.Object, prefix string, keep int) []s3.Object {
	if keep <= 0 {
		return nil
	}
	prefix = normalizePrefix(prefix)
	sets := make(map[string][]s3.Object)
	for _, object := range objects {
		if !strings.HasPrefix(object.Key, prefix) {
			continue
		}
		relative := strings.TrimPrefix(object.Key, prefix)
		if strings.Contains(relative, "/") {
			continue
		}
		stamp, _, _, ok := parseBackupFilename(relative)
		if !ok {
			continue
		}
		sets[stamp] = append(sets[stamp], object)
	}
	stamps := make([]string, 0, len(sets))
	for stamp := range sets {
		stamps = append(stamps, stamp)
	}
	sort.Sort(sort.Reverse(sort.StringSlice(stamps)))
	if len(stamps) <= keep {
		return nil
	}
	var plan []s3.Object
	for _, stamp := range stamps[keep:] {
		group := sets[stamp]
		sort.Slice(group, func(i, j int) bool { return group[i].Key < group[j].Key })
		plan = append(plan, group...)
	}
	return plan
}

// Pull downloads a remote backup object. remote may be "latest", a key
// returned in backup_runs, or a bare Drydock backup filename under prefix.
func (m *Manager) Pull(ctx context.Context, remote, outPath string) (*PullResult, error) {
	if m == nil || m.DB == nil {
		return nil, errors.New("backup: database is required")
	}
	cfg, err := m.EnsureConfig(ctx)
	if err != nil {
		return nil, err
	}
	client, err := m.newS3Client(ctx, cfg)
	if err != nil {
		return nil, err
	}
	prefix := normalizePrefix(cfg.S3Prefix)
	target := strings.TrimSpace(remote)
	if target == "" || strings.EqualFold(target, "latest") {
		objects, err := client.ListObjects(ctx, prefix)
		if err != nil {
			return nil, err
		}
		target, err = latestRemoteBackup(objects, prefix)
		if err != nil {
			return nil, err
		}
	} else {
		target = strings.TrimLeft(target, "/")
		if !strings.HasPrefix(target, prefix) && !strings.Contains(target, "/") {
			target = prefix + target
		}
	}
	if strings.TrimSpace(outPath) == "" {
		outPath = filepath.Base(target)
	}
	if info, err := os.Stat(outPath); err == nil && info.IsDir() {
		outPath = filepath.Join(outPath, filepath.Base(target))
	}
	dir := filepath.Dir(outPath)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("backup: create pull directory: %w", err)
	}
	tmp, err := os.CreateTemp(dir, ".drydock-pull-*")
	if err != nil {
		return nil, fmt.Errorf("backup: create pull temp: %w", err)
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	n, err := client.GetObjectTo(ctx, target, tmp)
	if err != nil {
		_ = tmp.Close()
		return nil, err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return nil, fmt.Errorf("backup: sync pulled snapshot: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return nil, fmt.Errorf("backup: close pulled snapshot: %w", err)
	}
	if err := os.Chmod(tmpName, 0o600); err != nil {
		return nil, err
	}
	if err := os.Rename(tmpName, outPath); err != nil {
		return nil, fmt.Errorf("backup: publish pulled snapshot: %w", err)
	}
	return &PullResult{Key: target, OutPath: outPath, Bytes: n}, nil
}

func latestRemoteBackup(objects []s3.Object, prefix string) (string, error) {
	prefix = normalizePrefix(prefix)
	type candidate struct {
		key    string
		stamp  string
		sqlite bool
	}
	var all []candidate
	for _, object := range objects {
		if !strings.HasPrefix(object.Key, prefix) {
			continue
		}
		relative := strings.TrimPrefix(object.Key, prefix)
		if strings.Contains(relative, "/") {
			continue
		}
		stamp, kind, _, ok := parseBackupFilename(relative)
		if !ok {
			continue
		}
		all = append(all, candidate{key: object.Key, stamp: stamp, sqlite: kind == "sqlite"})
	}
	if len(all) == 0 {
		return "", errors.New("backup: no remote backup objects found under prefix")
	}
	sort.Slice(all, func(i, j int) bool {
		if all[i].stamp != all[j].stamp {
			return all[i].stamp > all[j].stamp
		}
		return all[i].key < all[j].key
	})
	for _, item := range all {
		if item.sqlite {
			return item.key, nil
		}
	}
	return all[0].key, nil
}
