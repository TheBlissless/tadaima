// Extension manager: downloads extension packages from the store catalog,
// materialises "Load unpacked"-ready folders, tracks what is installed
// (extensions.json), and exposes per-extension self state so loaded browser
// extensions can pick up enable/disable changes and self-uninstall after a
// dashboard removal (tombstones).
package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"tadaima/internal/logx"
	"tadaima/internal/presence"
)

const (
	manifestMaxBytes = 256 << 10 // one manifest.json
	fileMaxBytes     = 4 << 20   // any other extension file (icons, scripts)
	maxFiles         = 64
	tombstoneMaxAge  = 30 * 24 * time.Hour // self-uninstall signal expiry
	liveExtensionTTL = 3 * time.Minute     // registration considered loaded until then
	registryFileName = "extensions.json"
	stagingDirPrefix = ".staging-"
)

// Installed is one extension folder materialised from the store catalog.
type Installed struct {
	ID                string    `json:"id"`
	Name              string    `json:"name"`
	Version           string    `json:"version"`
	Folder            string    `json:"folder"`
	Hosts             []string  `json:"hosts,omitempty"`
	FirefoxAddonID    string    `json:"firefox_addon_id,omitempty"`
	FirefoxInstallURL string    `json:"firefox_install_url,omitempty"`
	InstalledAt       time.Time `json:"installed_at"`
}

// tombstone marks an extension that was removed from the dashboard; a loaded
// browser extension that sees it uninstalls itself from the browser.
type tombstone struct {
	ID        string    `json:"id"`
	RemovedAt time.Time `json:"removed_at"`
}

// Registration is the "I am loaded in the browser" call an extension's
// background worker makes to the host.
type Registration struct {
	ID          string `json:"id"`
	Name        string `json:"name,omitempty"`
	Version     string `json:"version,omitempty"`
	ExtensionID string `json:"extension_id,omitempty"`
	Browser     string `json:"browser,omitempty"`
}

type liveExtension struct {
	Registration
	LastSeen time.Time `json:"last_seen"`
}

// SelfState is the per-extension state returned to browser extensions.
type SelfState struct {
	Managed   bool `json:"managed"`   // installed through the dashboard
	Installed bool `json:"installed"` // same as managed (kept for clarity)
	Enabled   bool `json:"enabled"`   // host-side presence enable state
	Uninstall bool `json:"uninstall"` // tombstoned: remove yourself from the browser
}

// BrowserInfo tells the dashboard whether the extension is loaded.
type BrowserInfo struct {
	Loaded      bool      `json:"loaded"`
	ExtensionID string    `json:"extension_id,omitempty"`
	Version     string    `json:"version,omitempty"`
	LastSeen    time.Time `json:"last_seen,omitempty"`
}

// ExtView is the dashboard-facing representation of one extension/presence.
type ExtView struct {
	ID             string      `json:"id"`
	Name           string      `json:"name"`
	Version        string      `json:"version"`
	Description    string      `json:"description,omitempty"`
	Hosts          []string    `json:"hosts,omitempty"`
	Enabled        bool        `json:"enabled"`
	StoreInstalled bool        `json:"store_installed"` // extension folder installed from the store
	Folder         string      `json:"folder,omitempty"`
	Browser        BrowserInfo `json:"browser"`
}

type registryFile struct {
	Installed map[string]Installed `json:"installed"`
	Removed   map[string]tombstone `json:"removed"`
}

// Manager owns the local extension folders and the extensions.json registry.
type Manager struct {
	mu      sync.Mutex
	dir     string // <app>/extensions — one folder per extension
	regPath string // <app>/extensions.json
	engine  *presence.Engine
	http    *http.Client
	log     *logx.Logger

	// Firefox, when set, receives the ExtensionSettings policy updates that
	// silently deploy extensions into the user's Firefox.
	Firefox FirefoxRegistry

	installed map[string]Installed
	removed   map[string]tombstone

	liveMu sync.RWMutex
	live   map[string]liveExtension
}

func NewManager(dir, regPath string, engine *presence.Engine, log *logx.Logger) *Manager {
	log.Enter(dir, regPath)
	defer log.Leave()
	m := &Manager{
		dir:       dir,
		regPath:   regPath,
		engine:    engine,
		http:      &http.Client{Timeout: 30 * time.Second},
		log:       log,
		installed: make(map[string]Installed),
		removed:   make(map[string]tombstone),
		live:      make(map[string]liveExtension),
	}
	m.load()
	return m
}

// applyFirefoxPolicy writes (or removes) one add-on's entry in the per-user
// Firefox ExtensionSettings policy, preserving foreign entries.
func (m *Manager) applyFirefoxPolicy(addonID, installURL string) error {
	if m.Firefox == nil || addonID == "" {
		return nil
	}
	existing, err := m.Firefox.ReadExtensionSettings()
	if err != nil {
		return fmt.Errorf("read Firefox policy: %w", err)
	}
	var lines []string
	if installURL == "" {
		lines = removeFirefoxPolicyLines(existing, addonID)
	} else {
		lines = mergeFirefoxPolicyLines(existing, addonID, installURL)
	}
	if err := m.Firefox.WriteExtensionSettings(lines); err != nil {
		return fmt.Errorf("write Firefox policy: %w", err)
	}
	m.log.Info("Firefox ExtensionSettings policy updated for %s", addonID)
	return nil
}

func (m *Manager) load() {
	data, err := os.ReadFile(m.regPath)
	if err != nil {
		if !os.IsNotExist(err) {
			m.log.Err("read extension registry", err)
		}
		return
	}
	var reg registryFile
	if err := json.Unmarshal(data, &reg); err != nil {
		m.log.Err("parse extension registry", err)
		return
	}
	if reg.Installed != nil {
		m.installed = reg.Installed
	}
	if reg.Removed != nil {
		m.removed = reg.Removed
	}
	// Drop extensions whose folder vanished (manual delete) and tombstones
	// that expired before any extension ever saw them.
	now := time.Now()
	pruned := false
	for id, inst := range m.installed {
		if _, err := os.Stat(inst.Folder); err != nil {
			delete(m.installed, id)
			pruned = true
		}
	}
	for id, ts := range m.removed {
		if now.Sub(ts.RemovedAt) > tombstoneMaxAge {
			delete(m.removed, id)
			pruned = true
		}
	}
	if pruned {
		_ = m.saveLocked()
	}
	m.log.Info("extension registry: %d installed, %d tombstone(s)", len(m.installed), len(m.removed))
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

/* ── Store install / remove ─────────────────────────────────── */

// InstallExtension downloads the extension package for a catalog entry into
// <app>/extensions/<id>/ and (unless the presence is built-in) installs its
// presence manifest. It is idempotent: installing again overwrites the files
// (an update).
func (m *Manager) InstallExtension(ctx context.Context, cat *Catalog, item ExtensionItem) (*Installed, error) {
	id := strings.ToLower(strings.TrimSpace(item.ID))
	m.log.Enter(id, item.Path, item.BaseURL)
	defer m.log.Leave()
	if !validExtensionID(id) {
		return nil, errors.New("unsafe extension id")
	}
	base, err := resolveBaseURL(cat, item)
	if err != nil {
		return nil, err
	}

	// 1. manifest.json decides which files make up the extension.
	manifest, err := m.fetch(ctx, base+"/manifest.json", manifestMaxBytes)
	if err != nil {
		return nil, fmt.Errorf("download manifest.json: %w", err)
	}
	files, err := manifestFileList(manifest)
	if err != nil {
		return nil, fmt.Errorf("parse manifest.json: %w", err)
	}
	m.log.Trace("extension %s files: %v", id, files)

	// 2. Download everything into a staging folder, then swap in one move.
	staging := filepath.Join(m.dir, stagingDirPrefix+id)
	if err := os.RemoveAll(staging); err != nil {
		return nil, err
	}
	// The already-downloaded manifest.json is the first file of the folder.
	if err := os.MkdirAll(staging, 0o755); err != nil {
		return nil, err
	}
	if err := os.WriteFile(filepath.Join(staging, "manifest.json"), manifest, 0o644); err != nil {
		_ = os.RemoveAll(staging)
		return nil, err
	}
	for _, rel := range files {
		if rel == "manifest.json" {
			continue // already written above
		}
		data, err := m.fetch(ctx, base+"/"+rel, fileMaxBytes)
		if err != nil {
			_ = os.RemoveAll(staging)
			return nil, fmt.Errorf("download %s: %w", rel, err)
		}
		dst := filepath.Join(staging, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			_ = os.RemoveAll(staging)
			return nil, err
		}
		if err := os.WriteFile(dst, data, 0o644); err != nil {
			_ = os.RemoveAll(staging)
			return nil, err
		}
	}
	folder := filepath.Join(m.dir, id)
	if err := os.RemoveAll(folder); err != nil {
		_ = os.RemoveAll(staging)
		return nil, err
	}
	if err := os.Rename(staging, folder); err != nil {
		_ = os.RemoveAll(staging)
		return nil, err
	}

	// 3. Host-side presence manifest.
	if len(item.Presence) > 0 {
		if _, err := m.engine.Install(item.Presence, ""); err != nil {
			return nil, fmt.Errorf("install presence manifest: %w", err)
		}
	}

	// 4. Silent Firefox deployment via the per-user ExtensionSettings policy.
	var addonID, installURL string
	if err := validateFirefoxSpec(item.Firefox); err != nil {
		return nil, fmt.Errorf("invalid firefox spec: %w", err)
	}
	if item.Firefox != nil {
		addonID = strings.TrimSpace(item.Firefox.AddonID)
		installURL = item.Firefox.InstallURL
		if err := m.applyFirefoxPolicy(addonID, installURL); err != nil {
			return nil, err
		}
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	rec := Installed{
		ID:                id,
		Name:              item.Name,
		Version:           item.Version,
		Folder:            folder,
		Hosts:             item.Hosts,
		FirefoxAddonID:    addonID,
		FirefoxInstallURL: installURL,
		InstalledAt:       time.Now(),
	}
	if rec.Name == "" {
		rec.Name = id
	}
	m.installed[id] = rec
	delete(m.removed, id) // reinstall clears any uninstall tombstone
	if err := m.saveLocked(); err != nil {
		return nil, err
	}
	m.log.Info("extension %s v%s installed to %s (%d files)", id, rec.Version, folder, len(files))
	return &rec, nil
}

// RemoveExtension deletes the folder and registry entry for an extension,
// removes its presence manifest, drops its Firefox policy (so a force-
// installed add-on stops being re-installed), and tombstones it so a loaded
// browser extension uninstalls itself from the browser.
func (m *Manager) RemoveExtension(id string) error {
	id = strings.ToLower(strings.TrimSpace(id))
	m.log.Enter(id)
	defer m.log.Leave()
	m.mu.Lock()
	defer m.mu.Unlock()
	rec, ok := m.installed[id]
	if !ok {
		return fmt.Errorf("unknown extension %q", id)
	}
	if rec.FirefoxAddonID != "" {
		if err := m.applyFirefoxPolicy(rec.FirefoxAddonID, ""); err != nil {
			// The policy must be gone before the tombstone tells the add-on
			// to uninstall itself, or Firefox would just re-install it.
			return err
		}
	}
	if err := os.RemoveAll(rec.Folder); err != nil {
		return err
	}
	if err := m.engine.Remove(id); err != nil {
		m.log.Trace("presence manifest for %s: %v", id, err)
	}
	delete(m.installed, id)
	m.removed[id] = tombstone{ID: id, RemovedAt: time.Now()}
	if err := m.saveLocked(); err != nil {
		return err
	}
	m.log.Info("extension %s removed (tombstoned for self-uninstall)", id)
	return nil
}

func (m *Manager) Folder(id string) (string, error) {
	id = strings.ToLower(strings.TrimSpace(id))
	m.mu.Lock()
	defer m.mu.Unlock()
	rec, ok := m.installed[id]
	if !ok {
		return "", fmt.Errorf("unknown extension %q", id)
	}
	return rec.Folder, nil
}

/* ── Self state (browser extensions) ───────────────────────── */

func (m *Manager) Self(id string) SelfState {
	id = strings.ToLower(strings.TrimSpace(id))
	m.mu.Lock()
	_, managed := m.installed[id]
	_, tombstoned := m.removed[id]
	m.mu.Unlock()
	return SelfState{
		Managed:   managed,
		Installed: managed,
		Enabled:   m.engine.IsEnabled(id),
		Uninstall: !managed && tombstoned,
	}
}

// Register records a "loaded in the browser" heartbeat from an extension and
// answers with its self state.
func (m *Manager) Register(reg Registration) SelfState {
	id := strings.ToLower(strings.TrimSpace(reg.ID))
	m.liveMu.Lock()
	if id != "" {
		m.live[id] = liveExtension{Registration: reg, LastSeen: time.Now()}
	}
	m.liveMu.Unlock()
	return m.Self(id)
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

/* ── Dashboard views ────────────────────────────────────────── */

// Views merges presence manifests, installed extension folders and live
// registrations into the dashboard's list.
func (m *Manager) Views() []ExtView {
	m.mu.Lock()
	installed := make(map[string]Installed, len(m.installed))
	for k, v := range m.installed {
		installed[k] = v
	}
	m.mu.Unlock()

	out := make([]ExtView, 0, len(installed)+8)
	seen := make(map[string]bool)
	for _, p := range m.engine.List() {
		seen[p.ID] = true
		v := ExtView{
			ID:          p.ID,
			Name:        p.Name,
			Version:     p.Version,
			Description: p.Description,
			Hosts:       p.Hosts,
			Enabled:     p.Enabled,
		}
		if inst, ok := installed[p.ID]; ok {
			v.StoreInstalled = true
			v.Folder = inst.Folder
			if inst.Name != "" {
				v.Name = inst.Name
			}
			if inst.Version != "" {
				v.Version = inst.Version
			}
		}
		v.Browser = m.liveInfo(p.ID)
		out = append(out, v)
	}
	// Extensions installed from the store whose presence manifest is missing
	// (e.g. removed by hand) still show up.
	for id, inst := range installed {
		if seen[id] {
			continue
		}
		out = append(out, ExtView{
			ID:             id,
			Name:           inst.Name,
			Version:        inst.Version,
			Hosts:          inst.Hosts,
			Enabled:        false,
			StoreInstalled: true,
			Folder:         inst.Folder,
			Browser:        m.liveInfo(id),
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

/* ── Downloads ─────────────────────────────────────────────── */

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

func validExtensionID(id string) bool {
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

// resolveBaseURL turns a catalog entry into the HTTPS directory its files
// are downloaded from.
func resolveBaseURL(cat *Catalog, item ExtensionItem) (string, error) {
	base := strings.TrimSpace(item.BaseURL)
	if base == "" {
		base = strings.TrimSuffix(strings.TrimSpace(cat.RawBase), "/")
		if base == "" {
			return "", errors.New("catalog has no raw_base and entry has no base_url")
		}
		if p := strings.Trim(strings.TrimSpace(item.Path), "/"); p != "" {
			base += "/" + p
		}
	}
	if !strings.HasPrefix(base, "https://") {
		return "", errors.New("extension files must be served over HTTPS")
	}
	return strings.TrimSuffix(base, "/"), nil
}

// manifestFileList derives the complete file set of an extension from its
// manifest.json, so catalog entries never list files by hand.
func manifestFileList(data []byte) ([]string, error) {
	var m map[string]any
	if err := json.Unmarshal(data, &m); err != nil {
		return nil, err
	}
	set := map[string]bool{}
	add := func(v any) {
		s, _ := v.(string)
		if isSafeRelPath(s) {
			set[s] = true
		}
	}
	if icons, ok := m["icons"].(map[string]any); ok {
		for _, v := range icons {
			add(v)
		}
	}
	if action, ok := m["action"].(map[string]any); ok {
		if di, ok := action["default_icon"].(map[string]any); ok {
			for _, v := range di {
				add(v)
			}
		}
		add(action["default_popup"])
	}
	if bg, ok := m["background"].(map[string]any); ok {
		add(bg["service_worker"])
	}
	if cs, ok := m["content_scripts"].([]any); ok {
		for _, e := range cs {
			if em, ok := e.(map[string]any); ok {
				if js, ok := em["js"].([]any); ok {
					for _, v := range js {
						add(v)
					}
				}
				if css, ok := em["css"].([]any); ok {
					for _, v := range css {
						add(v)
					}
				}
			}
		}
	}
	if opts, ok := m["options_ui"].(map[string]any); ok {
		add(opts["page"])
	}
	add(m["options_page"])
	add(m["devtools_page"])
	if over, ok := m["chrome_url_overrides"].(map[string]any); ok {
		for _, v := range over {
			add(v)
		}
	}
	if side, ok := m["sidebar_action"].(map[string]any); ok {
		add(side["default_panel"])
	}
	if war, ok := m["web_accessible_resources"].([]any); ok {
		for _, e := range war {
			if em, ok := e.(map[string]any); ok {
				if res, ok := em["resources"].([]any); ok {
					for _, v := range res {
						add(v)
					}
				}
			}
		}
	}
	if locale, ok := m["default_locale"].(string); ok && locale != "" {
		add(path.Join("_locales", locale, "messages.json"))
	}
	out := make([]string, 0, len(set))
	for k := range set {
		out = append(out, k)
	}
	sort.Strings(out)
	if len(out) == 0 {
		return nil, errors.New("manifest references no files")
	}
	if len(out) > maxFiles {
		return nil, fmt.Errorf("manifest references %d files (max %d)", len(out), maxFiles)
	}
	return out, nil
}

// isSafeRelPath only accepts simple relative paths inside the extension
// folder: no traversal, no absolute paths, no drive letters, no wildcards.
func isSafeRelPath(p string) bool {
	if p == "" || len(p) > 200 {
		return false
	}
	if strings.ContainsAny(p, "\\:*?\"<>|") {
		return false
	}
	clean := path.Clean(p)
	if clean == "." || clean == ".." || strings.HasPrefix(clean, "../") || strings.HasPrefix(clean, "/") {
		return false
	}
	base := path.Base(clean)
	if !strings.Contains(base, ".") { // every real file has an extension
		return false
	}
	return true
}
