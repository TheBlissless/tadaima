// Presence manager (PreMiD-style): the host downloads presence scripts
// (metadata.json + presence.js) from the store catalog, installs their
// manifests into the presence engine, and writes the scripts as FILES into
// the managed browser extension's folder — the universal Tadaima extension
// picks them up from there and registers them per site. No browser-side
// installation, no dynamic code execution: the scripts are plain extension
// package files, which is CSP-clean on every browser.
package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"tadaima/internal/logx"
	"tadaima/internal/presence"
)

const (
	manifestMaxBytes = 256 << 10 // one metadata.json
	scriptMaxBytes   = 4 << 20   // one presence.js
	tombstoneMaxAge  = 30 * 24 * time.Hour
	liveExtensionTTL = 3 * time.Minute // registration considered loaded until then
	registryFileName = "presences.json"
	scriptFileName   = "presence.js"
	metaFileName     = "metadata.json"
	indexFileName    = "index.json"
	stagingDirPrefix = ".staging-"
)

// Installed is one presence installed from the store catalog.
type Installed struct {
	ID          string    `json:"id"`
	Name        string    `json:"name"`
	Version     string    `json:"version"`
	Hosts       []string  `json:"hosts,omitempty"`
	InstalledAt time.Time `json:"installed_at"`
}

// tombstone marks a removed presence so a loaded script in an open tab
// learns to stop heartbeating.
type tombstone struct {
	ID        string    `json:"id"`
	RemovedAt time.Time `json:"removed_at"`
}

// Registration is the "I am loaded in the browser" call the universal
// Tadaima extension's background worker makes to the host.
type Registration struct {
	ID          string `json:"id"`
	Name        string `json:"name,omitempty"`
	Version     string `json:"version,omitempty"`
	ExtensionID string `json:"extension_id,omitempty"`
}

type liveExtension struct {
	Registration
	LastSeen time.Time
}

// BrowserInfo tells the dashboard whether the extension is connected.
type BrowserInfo struct {
	Loaded      bool      `json:"loaded"`
	ExtensionID string    `json:"extension_id,omitempty"`
	Version     string    `json:"version,omitempty"`
	LastSeen    time.Time `json:"last_seen,omitempty"`
}

// PresView is the dashboard-facing representation of one presence.
type PresView struct {
	ID          string   `json:"id"`
	Name        string   `json:"name"`
	Version     string   `json:"version"`
	Description string   `json:"description,omitempty"`
	Hosts       []string `json:"hosts,omitempty"`
	Enabled     bool     `json:"enabled"`
}

type registryFile struct {
	Installed map[string]Installed `json:"installed"`
	Removed   map[string]tombstone `json:"removed"`
}

// Manager owns the host-side presence store and the managed browser
// extension folder that the universal Tadaima extension is loaded from.
type Manager struct {
	mu      sync.Mutex
	dir     string // <app>/presences — host-side store (registry + tombstones)
	regPath string
	extDir  string // <app>/browser-extension/tadaima-extension — the managed extension folder
	engine  *presence.Engine
	http    *http.Client
	log     *logx.Logger

	installed map[string]Installed
	removed   map[string]tombstone
	rev       int // bumped on every install/remove/toggle — the extension refreshes on change

	liveMu sync.RWMutex
	live   map[string]liveExtension
}

func NewManager(dir, extDir string, engine *presence.Engine, log *logx.Logger) *Manager {
	log.Enter(dir, extDir)
	defer log.Leave()
	m := &Manager{
		dir:       dir,
		regPath:   filepath.Join(dir, registryFileName),
		extDir:    extDir,
		engine:    engine,
		http:      &http.Client{Timeout: 30 * time.Second},
		log:       log,
		installed: make(map[string]Installed),
		removed:   make(map[string]tombstone),
		live:      make(map[string]liveExtension),
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		log.Err("create presence store dir", err)
	}
	m.load()
	m.rewriteIndex() // heal the extension's index after crashes/edits
	return m
}

func (m *Manager) load() {
	data, err := os.ReadFile(m.regPath)
	if err != nil {
		if !os.IsNotExist(err) {
			m.log.Err("read presence registry", err)
		}
		return
	}
	var reg registryFile
	if err := json.Unmarshal(data, &reg); err != nil {
		m.log.Err("parse presence registry", err)
		return
	}
	if reg.Installed != nil {
		m.installed = reg.Installed
	}
	if reg.Removed != nil {
		m.removed = reg.Removed
	}
	now := time.Now()
	for id, ts := range m.removed {
		if now.Sub(ts.RemovedAt) > tombstoneMaxAge {
			delete(m.removed, id)
		}
	}
	m.log.Info("presence registry: %d installed", len(m.installed))
}

func (m *Manager) saveLocked() error {
	reg := registryFile{Installed: m.installed, Removed: m.removed}
	data, err := json.MarshalIndent(reg, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	tmp := m.regPath + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return err
	}
	if err := os.Rename(tmp, m.regPath); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

func (m *Manager) bumpRevLocked() {
	m.rev++
}

// Rev is the change counter the extension compares to refresh presences.
func (m *Manager) Rev() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.rev
}

/* ── Managed browser extension folder ─────────────────────── */

// ExtensionInstalled reports whether the managed extension folder exists
// (the dashboard's one-time extension setup creates it).
func (m *Manager) ExtensionInstalled() bool {
	_, err := os.Stat(filepath.Join(m.extDir, "manifest.json"))
	return err == nil
}

// ExtensionFolder is the folder the user points chrome://extensions'
// "Load unpacked" at.
func (m *Manager) ExtensionFolder() string {
	return m.extDir
}

// SetupExtension downloads the universal Tadaima extension's files from the
// repo into the managed folder (keeping any presences already installed —
// their scripts and index are rewritten after).
func (m *Manager) SetupExtension(ctx context.Context, cat *Catalog) (string, error) {
	m.log.Enter(cat.Extension.Path)
	defer m.log.Leave()
	base, err := resolveBaseURL(cat, catalogSource{path: cat.Extension.Path, baseURL: ""})
	if err != nil {
		return "", err
	}
	manifest, err := m.fetch(ctx, base+"/manifest.json", manifestMaxBytes)
	if err != nil {
		return "", fmt.Errorf("download extension manifest.json: %w", err)
	}
	files, err := manifestFileList(manifest)
	if err != nil {
		return "", fmt.Errorf("parse extension manifest.json: %w", err)
	}
	// presences/index.json is host-written by rewriteIndexLocked after the
	// swap, never downloaded.

	staging := filepath.Join(filepath.Dir(m.extDir), stagingDirPrefix+"extension")
	if err := os.RemoveAll(staging); err != nil {
		return "", err
	}
	if err := os.MkdirAll(staging, 0o755); err != nil {
		return "", err
	}
	if err := os.WriteFile(filepath.Join(staging, "manifest.json"), manifest, 0o644); err != nil {
		_ = os.RemoveAll(staging)
		return "", err
	}
	for _, rel := range files {
		if rel == "manifest.json" {
			continue
		}
		data, err := m.fetch(ctx, base+"/"+rel, scriptMaxBytes)
		if err != nil {
			_ = os.RemoveAll(staging)
			return "", fmt.Errorf("download %s: %w", rel, err)
		}
		dst := filepath.Join(staging, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			_ = os.RemoveAll(staging)
			return "", err
		}
		if err := os.WriteFile(dst, data, 0o644); err != nil {
			_ = os.RemoveAll(staging)
			return "", err
		}
	}
	if err := os.RemoveAll(m.extDir); err != nil {
		_ = os.RemoveAll(staging)
		return "", err
	}
	if err := os.Rename(staging, m.extDir); err != nil {
		_ = os.RemoveAll(staging)
		return "", err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.bumpRevLocked()
	m.rewriteIndexLocked() // restore presences + marker into the fresh folder
	m.log.Info("browser extension set up at %s (%d files)", m.extDir, len(files))
	return m.extDir, nil
}

/* ── Presence install / remove ────────────────────────────── */

// InstallPresence downloads metadata.json + presence.js for a catalog
// entry, installs the manifest into the engine, and writes the script into
// the managed extension folder.
func (m *Manager) InstallPresence(ctx context.Context, cat *Catalog, item PresenceItem) (*Installed, error) {
	id := strings.ToLower(strings.TrimSpace(item.ID))
	m.log.Enter(id, item.Path, item.BaseURL)
	defer m.log.Leave()
	if !validPresenceID(id) {
		return nil, errors.New("unsafe presence id")
	}
	base, err := resolveBaseURL(cat, catalogSource{path: item.Path, baseURL: item.BaseURL})
	if err != nil {
		return nil, err
	}
	meta, err := m.fetch(ctx, base+"/"+metaFileName, manifestMaxBytes)
	if err != nil {
		return nil, fmt.Errorf("download %s: %w", metaFileName, err)
	}
	script, err := m.fetch(ctx, base+"/"+scriptFileName, scriptMaxBytes)
	if err != nil {
		return nil, fmt.Errorf("download %s: %w", scriptFileName, err)
	}
	if _, err := m.engine.Install(meta, ""); err != nil {
		return nil, fmt.Errorf("install presence manifest: %w", err)
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	// Keep a host-side copy of the script so the managed extension folder
	// can be rebuilt any time (extension setup, repair).
	storeDir := filepath.Join(m.dir, id)
	if err := os.MkdirAll(storeDir, 0o755); err != nil {
		return nil, err
	}
	if err := os.WriteFile(filepath.Join(storeDir, scriptFileName), script, 0o644); err != nil {
		return nil, err
	}
	// Mirror the script into the managed extension folder (if set up).
	extReady := m.ExtensionInstalled()
	if extReady {
		presDir := filepath.Join(m.extDir, "presences", id)
		if err := os.MkdirAll(presDir, 0o755); err != nil {
			return nil, err
		}
		if err := os.WriteFile(filepath.Join(presDir, scriptFileName), script, 0o644); err != nil {
			return nil, err
		}
	}
	rec := Installed{
		ID:          id,
		Name:        item.Name,
		Version:     item.Version,
		Hosts:       item.Hosts,
		InstalledAt: time.Now(),
	}
	if rec.Name == "" {
		rec.Name = id
	}
	m.installed[id] = rec
	delete(m.removed, id)
	if err := m.saveLocked(); err != nil {
		return nil, err
	}
	m.bumpRevLocked()
	if extReady {
		m.rewriteIndexLocked()
	}
	m.log.Info("presence %s v%s installed (extension folder %v)", id, rec.Version, extReady)
	return &rec, nil
}

// RemovePresence uninstalls the manifest and deletes the script from the
// managed extension folder.
func (m *Manager) RemovePresence(id string) error {
	id = strings.ToLower(strings.TrimSpace(id))
	m.log.Enter(id)
	defer m.log.Leave()
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.installed[id]; !ok {
		// Also allow removing a hand-dropped plugin manifest.
		if err := m.engine.Remove(id); err != nil {
			return fmt.Errorf("unknown presence %q", id)
		}
		return nil
	}
	if err := m.engine.Remove(id); err != nil {
		m.log.Trace("presence manifest for %s: %v", id, err)
	}
	_ = os.RemoveAll(filepath.Join(m.extDir, "presences", id))
	_ = os.RemoveAll(filepath.Join(m.dir, id))
	delete(m.installed, id)
	m.removed[id] = tombstone{ID: id, RemovedAt: time.Now()}
	if err := m.saveLocked(); err != nil {
		return err
	}
	m.bumpRevLocked()
	m.rewriteIndexLocked()
	m.log.Info("presence %s removed", id)
	return nil
}

// PresenceToggled rewrites the extension's index (only enabled presences
// are listed) after the dashboard toggled one.
func (m *Manager) PresenceToggled() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.bumpRevLocked()
	m.rewriteIndexLocked()
}

/* ── Extension index ──────────────────────────────────────── */

// presenceIndexRel is the index file location inside the extension folder.
const presenceIndexRel = "presences/index.json"

// rewriteIndex writes presences/index.json into the managed extension
// folder, listing every installed AND enabled presence. The extension
// registers exactly these as content scripts.
func (m *Manager) rewriteIndex() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.rewriteIndexLocked()
}

func (m *Manager) rewriteIndexLocked() {
	if !m.ExtensionInstalled() {
		return
	}
	// Mirror any installed presence whose script is missing from the
	// extension folder (e.g. presences installed before extension setup).
	for _, v := range m.engine.List() {
		if !v.Enabled {
			continue
		}
		src := filepath.Join(m.dir, v.ID, scriptFileName)
		dst := filepath.Join(m.extDir, "presences", v.ID, scriptFileName)
		if _, err := os.Stat(src); err != nil {
			continue
		}
		if _, err := os.Stat(dst); err == nil {
			continue
		}
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			continue
		}
		if data, err := os.ReadFile(src); err == nil {
			if err := os.WriteFile(dst, data, 0o644); err == nil {
				m.log.Info("restored presence script %s into extension folder", v.ID)
			}
		}
	}
	type entry struct {
		ID      string   `json:"id"`
		Version string   `json:"version"`
		Hosts   []string `json:"hosts"`
	}
	idx := struct {
		Presences []entry `json:"presences"`
	}{Presences: []entry{}}
	for _, v := range m.engine.List() {
		if !v.Enabled {
			continue // disabled presences are not registered at all
		}
		idx.Presences = append(idx.Presences, entry{ID: v.ID, Version: v.Version, Hosts: v.Hosts})
	}
	data, err := json.MarshalIndent(idx, "", "  ")
	if err != nil {
		m.log.Err("marshal presence index", err)
		return
	}
	data = append(data, '\n')
	dst := filepath.Join(m.extDir, filepath.FromSlash(presenceIndexRel))
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		m.log.Err("presence index dir", err)
		return
	}
	if err := os.WriteFile(dst, data, 0o644); err != nil {
		m.log.Err("write presence index", err)
	}
}

/* ── Live extension registry ─────────────────────────────── */

// Register records a "loaded in the browser" heartbeat from the extension.
func (m *Manager) Register(reg Registration) {
	id := strings.ToLower(strings.TrimSpace(reg.ID))
	m.liveMu.Lock()
	if id != "" {
		m.live[id] = liveExtension{Registration: reg, LastSeen: time.Now()}
	}
	m.liveMu.Unlock()
}

func (m *Manager) liveInfo(id string) BrowserInfo {
	m.liveMu.RLock()
	defer m.liveMu.RUnlock()
	l, ok := m.live[id]
	if !ok || time.Since(l.LastSeen) > liveExtensionTTL {
		return BrowserInfo{}
	}
	return BrowserInfo{
		Loaded:      true,
		ExtensionID: l.ExtensionID,
		Version:     l.Version,
		LastSeen:    l.LastSeen,
	}
}

// ExtensionInfo is the dashboard's view of the browser extension.
type ExtensionInfo struct {
	Setup   bool        `json:"setup"` // managed folder exists on disk
	Folder  string      `json:"folder,omitempty"`
	Browser BrowserInfo `json:"browser"`
}

func (m *Manager) ExtensionView() ExtensionInfo {
	m.mu.Lock()
	setup := m.ExtensionInstalled()
	folder := m.extDir
	m.mu.Unlock()
	return ExtensionInfo{Setup: setup, Folder: folder, Browser: m.liveInfo("tadaima")}
}

/* ── Dashboard views ──────────────────────────────────────── */

// Views merges the engine's manifests with store install info.
func (m *Manager) Views() []PresView {
	out := make([]PresView, 0, 8)
	for _, p := range m.engine.List() {
		v := PresView{ID: p.ID, Name: p.Name, Version: p.Version, Description: p.Description, Hosts: p.Hosts, Enabled: p.Enabled}
		out = append(out, v)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

/* ── Downloads ─────────────────────────────────────────── */

func (m *Manager) fetch(ctx context.Context, url string, maxBytes int64) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "tadaima/"+Version)
	resp, err := m.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxBytes+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > maxBytes {
		return nil, fmt.Errorf("file exceeds %d bytes", maxBytes)
	}
	return data, nil
}

func validPresenceID(id string) bool {
	if id == "" || len(id) > 40 {
		return false
	}
	if strings.ContainsAny(id, `\/: `) {
		return false
	}
	for _, r := range id {
		if !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '-' || r == '_') {
			return false
		}
	}
	return true
}
