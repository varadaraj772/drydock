package main

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/varadaraj772/drydock/internal/buildinfo"
)

const defaultRepo = "varadaraj772/drydock"

type releaseInfo struct {
	TagName string `json:"tag_name"`
}

func upgradeCmd(args []string) error {
	fs := flag.NewFlagSet("drydock upgrade", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	version := fs.String("version", "latest", "target release tag, or latest")
	repo := fs.String("repo", defaultRepo, "GitHub repository owner/name")
	current, err := os.Executable()
	if err != nil {
		return err
	}
	installDir := fs.String("install-dir", filepath.Dir(current), "directory containing drydock and drydockd")
	noRestart := fs.Bool("no-restart", false, "do not restart drydockd")
	force := fs.Bool("force", false, "reinstall the current version")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if runtime.GOOS != "linux" {
		return fmt.Errorf("self-upgrade is supported on Linux servers only")
	}
	arch := runtime.GOARCH
	if arch != "amd64" && arch != "arm64" {
		return fmt.Errorf("unsupported architecture %q", arch)
	}
	if !strings.Contains(*repo, "/") {
		return errors.New("repo must be owner/name")
	}

	client := &http.Client{Timeout: 2 * time.Minute}
	tag := *version
	if tag == "latest" {
		tag, err = latestTag(client, *repo)
		if err != nil {
			return err
		}
	}
	if !*force && buildinfo.Version == tag {
		fmt.Printf("drydock %s is already installed\n", tag)
		return nil
	}

	tmp, err := os.MkdirTemp("", "drydock-upgrade-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	base := "https://github.com/" + strings.Trim(*repo, "/") + "/releases/download/" + url.PathEscape(tag)
	checksumsPath := filepath.Join(tmp, "checksums.txt")
	if err := downloadFile(client, base+"/checksums.txt", checksumsPath, 0o600); err != nil {
		return err
	}
	checksums, err := readChecksums(checksumsPath)
	if err != nil {
		return err
	}
	assets := map[string]string{
		"drydock":  "drydock-linux-" + arch,
		"drydockd": "drydockd-linux-" + arch,
	}
	verified := make(map[string]string, 2)
	for bin, asset := range assets {
		dest := filepath.Join(tmp, asset)
		if err := downloadFile(client, base+"/"+asset, dest, 0o600); err != nil {
			return err
		}
		expected, ok := checksums[asset]
		if !ok {
			return fmt.Errorf("checksums.txt has no entry for %s", asset)
		}
		if err := verifySHA256(dest, expected); err != nil {
			return err
		}
		verified[bin] = dest
	}

	if err := os.MkdirAll(*installDir, 0o755); err != nil {
		return fmt.Errorf("install directory: %w", err)
	}
	for bin, src := range verified {
		if err := installBinary(src, filepath.Join(*installDir, bin)); err != nil {
			return err
		}
	}
	fmt.Printf("installed drydock %s in %s\n", tag, *installDir)

	if !*noRestart {
		if _, err := exec.LookPath("systemctl"); err == nil {
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, "systemctl", "restart", "drydockd")
			cmd.Stdout = os.Stdout
			cmd.Stderr = os.Stderr
			if err := cmd.Run(); err != nil {
				return fmt.Errorf("binaries installed but drydockd restart failed: %w", err)
			}
			fmt.Println("drydockd restarted")
		}
	}
	return nil
}

func latestTag(client *http.Client, repo string) (string, error) {
	req, err := http.NewRequest(http.MethodGet, "https://api.github.com/repos/"+strings.Trim(repo, "/")+"/releases/latest", nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2026-03-10")
	req.Header.Set("User-Agent", "drydock/1")
	resp, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return "", fmt.Errorf("GitHub latest release returned %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	var info releaseInfo
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&info); err != nil {
		return "", err
	}
	if info.TagName == "" {
		return "", errors.New("GitHub latest release has no tag")
	}
	return info.TagName, nil
}

func downloadFile(client *http.Client, address, dest string, mode os.FileMode) error {
	resp, err := client.Get(address)
	if err != nil {
		return fmt.Errorf("download %s: %w", address, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("download %s returned %d", address, resp.StatusCode)
	}
	f, err := os.OpenFile(dest, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, mode)
	if err != nil {
		return err
	}
	if _, err := io.Copy(f, io.LimitReader(resp.Body, 100<<20)); err != nil {
		f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

func readChecksums(path string) (map[string]string, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	out := make(map[string]string)
	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		fields := strings.Fields(scanner.Text())
		if len(fields) != 2 {
			continue
		}
		name := strings.TrimPrefix(fields[1], "*")
		out[name] = fields[0]
	}
	if err := scanner.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

func verifySHA256(path, expected string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return err
	}
	actual := hex.EncodeToString(h.Sum(nil))
	if !strings.EqualFold(actual, strings.TrimSpace(expected)) {
		return fmt.Errorf("SHA-256 mismatch for %s", filepath.Base(path))
	}
	return nil
}

func installBinary(src, dest string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	dir := filepath.Dir(dest)
	tmp, err := os.CreateTemp(dir, ".drydock-upgrade-*")
	if err != nil {
		return fmt.Errorf("create temporary binary: %w", err)
	}
	name := tmp.Name()
	defer os.Remove(name)
	if _, err := io.Copy(tmp, in); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Chmod(0o755); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(name, dest); err != nil {
		return fmt.Errorf("replace %s: %w", dest, err)
	}
	return nil
}
