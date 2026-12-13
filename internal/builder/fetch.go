package builder

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"
)

// FetchRequest describes a repository source download.
type FetchRequest struct {
	FullName string
	Ref      string
	Token    string
	Dest     string
	// URL overrides the computed archive URL, for tests and GitHub Enterprise.
	URL string
}

const maxSourceBytes = 1 << 30 // 1 GiB uncompressed

// Fetch downloads a GitHub source tarball and extracts it safely.
func (b *Builder) Fetch(ctx context.Context, req FetchRequest) error {
	if req.Dest == "" {
		return errors.New("builder: fetch destination is required")
	}
	if req.URL == "" {
		full := strings.TrimSpace(req.FullName)
		parts := strings.Split(full, "/")
		if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
			return fmt.Errorf("builder: invalid repository %q", full)
		}
		ref := req.Ref
		if ref == "" {
			ref = "main"
		}
		if req.Token != "" {
			req.URL = "https://api.github.com/repos/" + url.PathEscape(parts[0]) + "/" + url.PathEscape(parts[1]) +
				"/tarball/" + url.PathEscape(ref)
		} else {
			req.URL = "https://codeload.github.com/" + url.PathEscape(parts[0]) + "/" + url.PathEscape(parts[1]) +
				"/tar.gz/" + url.PathEscape(ref)
		}
	}
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodGet, req.URL, nil)
	if err != nil {
		return err
	}
	httpReq.Header.Set("User-Agent", "drydock/1")
	httpReq.Header.Set("Accept", "application/vnd.github+json")
	if req.Token != "" {
		httpReq.Header.Set("Authorization", "Bearer "+req.Token)
	}
	client := b.opts.HTTPClient
	if client == nil {
		client = &http.Client{Timeout: 5 * time.Minute}
	}
	resp, err := client.Do(httpReq)
	if err != nil {
		return fmt.Errorf("builder: download source: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return fmt.Errorf("builder: source download returned %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	if err := os.RemoveAll(req.Dest); err != nil {
		return err
	}
	if err := os.MkdirAll(req.Dest, 0o755); err != nil {
		return err
	}
	if err := extractTarGz(resp.Body, req.Dest); err != nil {
		os.RemoveAll(req.Dest)
		return err
	}
	return nil
}

func extractTarGz(r io.Reader, dest string) error {
	gz, err := gzip.NewReader(io.LimitReader(r, maxSourceBytes))
	if err != nil {
		return fmt.Errorf("builder: source is not gzip: %w", err)
	}
	defer gz.Close()
	tr := tar.NewReader(gz)
	var total int64
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("builder: read source archive: %w", err)
		}
		name := path.Clean(strings.TrimPrefix(hdr.Name, "./"))
		if name == "." || name == "" {
			continue
		}
		if strings.HasPrefix(name, "../") || strings.HasPrefix(name, "/") {
			return fmt.Errorf("builder: unsafe archive path %q", hdr.Name)
		}
		parts := strings.SplitN(name, "/", 2)
		if len(parts) < 2 {
			continue // GitHub's top-level directory
		}
		rel := parts[1]
		target := filepath.Join(dest, filepath.FromSlash(rel))
		if !strings.HasPrefix(target, filepath.Clean(dest)+string(os.PathSeparator)) {
			return fmt.Errorf("builder: archive path escapes destination")
		}
		switch hdr.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(target, 0o755); err != nil {
				return err
			}
		case tar.TypeReg:
			total += hdr.Size
			if total > maxSourceBytes {
				return errors.New("builder: source archive exceeds size limit")
			}
			if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
				return err
			}
			mode := os.FileMode(hdr.Mode) & 0o777
			if mode == 0 {
				mode = 0o644
			}
			f, err := os.OpenFile(target, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, mode)
			if err != nil {
				return err
			}
			if _, err := io.CopyN(f, tr, hdr.Size); err != nil {
				f.Close()
				return err
			}
			if err := f.Close(); err != nil {
				return err
			}
		case tar.TypeSymlink, tar.TypeLink:
			// Symlinks can escape the build directory. Docker build contexts
			// and Railpack do not need them for supported frameworks.
			continue
		}
	}
}
