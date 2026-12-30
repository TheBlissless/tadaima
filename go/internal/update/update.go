// Package update implements a self-contained GitHub Releases auto-updater.
// It checks releases/latest, verifies SHA-256 against checksums.txt, stages the
// new executable, swaps it in (Windows allows renaming a running .exe) and
// relaunches. No elevated permissions are required.
package update

import (
	"archive/zip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"tadaima/internal/config"
	"tadaima/internal/logx"
	"tadaima/internal/win32"
)

type release struct {
	TagName    string  `json:"tag_name"`
	Draft      bool    `json:"draft"`
	Prerelease bool    `json:"prerelease"`
	Assets     []asset `json:"assets"`
}

type asset struct {
	Name               string `json:"name"`
	BrowserDownloadURL string `json:"browser_download_url"`
	Size               int64  `json:"size"`
}

// Info describes the latest check result for the tray and dashboard.
type Info struct {
	CurrentVersion    string    `json:"current_version"`
	LatestVersion     string    `json:"latest_version,omitempty"`
	UpdateAvailable   bool      `json:"update_available"`
	Updating          bool      `json:"updating"`
	LastCheck         time.Time `json:"last_check,omitempty"`
	LastError         string    `json:"last_error,omitempty"`
	RestartPending    bool      `json:"restart_pending"`
}

type Updater struct {
	version string
	dir     string
	repo    string
	asset   string
	cfg     *config.Store
	log     *logx.Logger
	onState func(Info)

	beforeExit func()

	mu       sync.Mutex
	info     Info
	client   *http.Client
}

func New(version, dir, repo, assetName string, cfg *config.Store, log *logx.Logger, onState func(Info)) *Updater {
	log.Enter(version, dir, repo, assetName)
	defer log.Leave()
	u := &Updater{
		version: version,
		dir:     dir,
		repo:    repo,
		asset:   assetName,
		cfg:     cfg,
		log:     log,
		onState: onState,
		info:    Info{CurrentVersion: version},
		client:  &http.Client{Timeout: 60 * time.Second},
	}
	return u
}

func (u *Updater) Info() Info {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.info
}

// OnBeforeExit registers a callback run just before the updater terminates
// the process to relaunch the updated executable. os.Exit skips the normal
// tray shutdown, so without this the old process would leak its tray icon
// as a dead ghost next to the fresh instance.
func (u *Updater) OnBeforeExit(fn func()) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.beforeExit = fn
}

func (u *Updater) exitProcess() {
	u.mu.Lock()
	fn := u.beforeExit
	u.mu.Unlock()
	if fn != nil {
		fn()
	}
	os.Exit(0)
}

func (u *Updater) publish() {
	u.mu.Lock()
	info := u.info
	u.mu.Unlock()
	if u.onState != nil {
		u.onState(info)
	}
}

// Cleanup removes leftover files from a previous update.
func (u *Updater) Cleanup() {
	u.log.Enter()
	defer u.log.Leave()
	old := filepath.Join(u.dir, "tadaima.exe.old")
	for i := 0; i < 5; i++ {
		err := win32.DeleteFile(old)
		if err == nil {
			u.log.Info("removed previous executable %s", old)
			u.mu.Lock()
			u.info.RestartPending = false
			u.mu.Unlock()
			u.publish()
			return
		}
		if err != syscall.ERROR_FILE_NOT_FOUND && !errors.Is(err, os.ErrNotExist) {
			u.log.Warn("could not remove %s yet: %v", old, err)
		}
		time.Sleep(150 * time.Millisecond)
	}
	stage := filepath.Join(u.dir, ".update")
	_ = os.RemoveAll(stage)
	u.log.Trace("cleanup finished")
}

// StartLoop runs an immediate (delayed) check and then checks every 6 hours.
func (u *Updater) StartLoop(ctx context.Context) {
	u.log.Enter()
	defer u.log.Leave()
	select {
	case <-time.After(8 * time.Second):
	case <-ctx.Done():
		return
	}
	if u.cfg.Get().AutoUpdate {
		_, _ = u.Check(ctx, true)
	}
	t := time.NewTicker(6 * time.Hour)
	defer t.Stop()
	for {
		select {
		case <-t.C:
			if u.cfg.Get().AutoUpdate {
				_, _ = u.Check(ctx, true)
			}
		case <-ctx.Done():
			return
		}
	}
}

// Check queries GitHub Releases and installs the update when apply=true and a
// newer version is available.
func (u *Updater) Check(ctx context.Context, apply bool) (Info, error) {
	u.log.Enter(apply)
	defer u.log.Leave()

	u.mu.Lock()
	if u.info.Updating {
		info := u.info
		u.mu.Unlock()
		return info, errors.New("update already in progress")
	}
	u.info.Updating = true
	u.mu.Unlock()
	u.publish()
	defer func() {
		u.mu.Lock()
		u.info.Updating = false
		u.info.LastCheck = time.Now()
		u.mu.Unlock()
		u.publish()
	}()

	rel, err := u.fetchRelease(ctx)
	if err != nil {
		u.setError(err)
		return u.Info(), err
	}
	latest := strings.TrimPrefix(strings.TrimSpace(rel.TagName), "v")
	u.mu.Lock()
	u.info.LatestVersion = latest
	u.info.LastError = ""
	u.mu.Unlock()
	u.publish()
	u.log.Info("latest release tag=%s (current=%s)", rel.TagName, u.version)

	if compareVersions(latest, u.version) <= 0 {
		u.log.Info("already up to date")
		u.mu.Lock()
		u.info.UpdateAvailable = false
		u.mu.Unlock()
		u.publish()
		return u.Info(), nil
	}

	u.mu.Lock()
	u.info.UpdateAvailable = true
	u.mu.Unlock()
	u.publish()
	u.log.Info("update available: %s -> %s", u.version, latest)

	if !apply {
		return u.Info(), nil
	}
	if err := u.applyRelease(ctx, rel, latest); err != nil {
		u.setError(err)
		return u.Info(), err
	}
	return u.Info(), nil
}

func (u *Updater) setError(err error) {
	u.log.Err("update check", err)
	u.mu.Lock()
	u.info.LastError = err.Error()
	u.mu.Unlock()
	u.publish()
}

func (u *Updater) fetchRelease(ctx context.Context) (*release, error) {
	url := fmt.Sprintf("https://api.github.com/repos/%s/releases/latest", u.repo)
	u.log.Trace("GET %s", url)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "tadaima-updater")
	req.Header.Set("Accept", "application/vnd.github+json")
	resp, err := u.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	u.log.Trace("releases API HTTP %d", resp.StatusCode)
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("GitHub releases API HTTP %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	if err != nil {
		return nil, err
	}
	var rel release
	if err := json.Unmarshal(body, &rel); err != nil {
		return nil, fmt.Errorf("invalid release JSON: %w", err)
	}
	if rel.Draft || rel.Prerelease || rel.TagName == "" {
		return nil, errors.New("no stable release published yet")
	}
	return &rel, nil
}

func (u *Updater) applyRelease(ctx context.Context, rel *release, latest string) error {
	u.log.Enter(latest)
	defer u.log.Leave()

	zipAsset, err := pickAsset(rel.Assets, u.asset)
	if err != nil {
		return err
	}
	stageDir := filepath.Join(u.dir, ".update")
	if err := os.MkdirAll(stageDir, 0o755); err != nil {
		return err
	}
	zipPath := filepath.Join(stageDir, "download.zip")
	hash, err := u.download(ctx, zipAsset.BrowserDownloadURL, zipPath)
	if err != nil {
		return err
	}

	// Verify archive hash against checksums.txt in the same release.
	if sumAsset, serr := pickAsset(rel.Assets, "checksums.txt"); serr == nil {
		sumPath := filepath.Join(stageDir, "checksums.txt")
		if _, derr := u.download(ctx, sumAsset.BrowserDownloadURL, sumPath); derr != nil {
			return fmt.Errorf("checksum download: %w", derr)
		}
		expected, perr := lookupChecksum(sumPath, zipAsset.Name)
		if perr != nil {
			return perr
		}
		if !strings.EqualFold(hash, expected) {
			return fmt.Errorf("checksum mismatch for %s: got %s want %s", zipAsset.Name, hash, expected)
		}
		u.log.Info("SHA-256 verified for %s", zipAsset.Name)
	} else {
		u.log.Warn("no checksums.txt in release, skipping archive verification")
	}

	extractDir := filepath.Join(stageDir, "stage")
	_ = os.RemoveAll(extractDir)
	if err := os.MkdirAll(extractDir, 0o755); err != nil {
		return err
	}
	newExe, err := extractExe(zipPath, extractDir)
	if err != nil {
		return err
	}

	exePath, err := os.Executable()
	if err != nil {
		return err
	}
	exePath, err = filepath.Abs(exePath)
	if err != nil {
		return err
	}
	oldPath := exePath + ".old"
	_ = win32.DeleteFile(oldPath)

	u.log.Info("swapping executable: %s -> %s", exePath, oldPath)
	if err := win32.MoveFile(exePath, oldPath); err != nil {
		return fmt.Errorf("rename running exe: %w", err)
	}
	if err := win32.MoveFile(newExe, exePath); err != nil {
		// Roll back the running executable.
		if rerr := win32.MoveFile(oldPath, exePath); rerr != nil {
			u.log.Error("rollback failed: %v", rerr)
		}
		return fmt.Errorf("install new exe: %w", err)
	}

	cmd := exec.Command(exePath)
	if err := cmd.Start(); err != nil {
		if rerr := win32.MoveFile(oldPath, exePath); rerr != nil {
			u.log.Error("rollback failed: %v", rerr)
		}
		return fmt.Errorf("restart after update: %w", err)
	}
	u.log.Info("update to %s applied, new pid=%d", latest, cmd.Process.Pid)
	u.mu.Lock()
	u.info.RestartPending = true
	u.mu.Unlock()
	u.publish()
	u.exitProcess()
	return nil
}

func (u *Updater) download(ctx context.Context, rawURL, dest string) (string, error) {
	u.log.Enter(rawURL, dest)
	defer u.log.Leave()
	if !strings.HasPrefix(rawURL, "https://") {
		return "", fmt.Errorf("download URL must be HTTPS")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", "tadaima-updater")
	resp, err := u.client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("download HTTP %d", resp.StatusCode)
	}
	f, err := os.Create(dest)
	if err != nil {
		return "", err
	}
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(f, h), io.LimitReader(resp.Body, 64<<20))
	cerr := f.Close()
	if err != nil {
		return "", err
	}
	if cerr != nil {
		return "", cerr
	}
	sum := hex.EncodeToString(h.Sum(nil))
	u.log.Info("downloaded %s (%d bytes, sha256=%s)", rawURL, n, sum)
	return sum, nil
}

func pickAsset(assets []asset, name string) (asset, error) {
	for _, a := range assets {
		if strings.EqualFold(a.Name, name) {
			return a, nil
		}
	}
	if name != "" {
		return asset{}, fmt.Errorf("release asset %q not found", name)
	}
	for _, a := range assets {
		if strings.HasSuffix(strings.ToLower(a.Name), ".zip") {
			return a, nil
		}
	}
	return asset{}, errors.New("no zip asset in release")
}

func lookupChecksum(path, name string) (string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	for _, line := range strings.Split(string(data), "\n") {
		fields := strings.Fields(strings.TrimSpace(line))
		if len(fields) >= 2 && strings.EqualFold(strings.TrimPrefix(fields[1], "*"), name) {
			return fields[0], nil
		}
	}
	return "", fmt.Errorf("no checksum for %s", name)
}

func extractExe(zipPath, dest string) (string, error) {
	r, err := zip.OpenReader(zipPath)
	if err != nil {
		return "", err
	}
	defer r.Close()
	var exePath string
	for _, f := range r.File {
		clean := filepath.Clean(f.Name)
		if filepath.IsAbs(clean) || strings.Contains(clean, "..") {
			return "", fmt.Errorf("unsafe zip entry %q", f.Name)
		}
		base := strings.ToLower(filepath.Base(clean))
		if base != "tadaima.exe" && base != "icon.ico" && base != "icon-disabled.ico" {
			continue
		}
		target := filepath.Join(dest, filepath.Base(clean))
		if err := extractFile(f, target); err != nil {
			return "", err
		}
		if base == "tadaima.exe" {
			exePath = target
		}
	}
	if exePath == "" {
		return "", errors.New("tadaima.exe missing from update archive")
	}
	return exePath, nil
}

func extractFile(f *zip.File, dest string) error {
	rc, err := f.Open()
	if err != nil {
		return err
	}
	defer rc.Close()
	out, err := os.Create(dest)
	if err != nil {
		return err
	}
	_, err = io.Copy(out, io.LimitReader(rc, 64<<20))
	cerr := out.Close()
	if err != nil {
		return err
	}
	return cerr
}

// compareVersions compares dotted numeric versions (e.g. 1.2.0 vs 1.10.0).
func compareVersions(a, b string) int {
	pa := versionParts(a)
	pb := versionParts(b)
	for i := 0; i < len(pa) || i < len(pb); i++ {
		var va, vb int
		if i < len(pa) {
			va = pa[i]
		}
		if i < len(pb) {
			vb = pb[i]
		}
		if va < vb {
			return -1
		}
		if va > vb {
			return 1
		}
	}
	return 0
}

func versionParts(s string) []int {
	s = strings.TrimPrefix(strings.TrimSpace(s), "v")
	if i := strings.IndexAny(s, "-+"); i >= 0 {
		s = s[:i]
	}
	parts := strings.Split(s, ".")
	out := make([]int, 0, len(parts))
	for _, p := range parts {
		n, _ := strconv.Atoi(strings.TrimSpace(p))
		out = append(out, n)
	}
	return out
}
