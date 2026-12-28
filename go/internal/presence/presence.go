// Package presence is the plugin-compatible presence engine. The built-in
// Miruro presence reproduces the exact activity built by miruro-rpc-extension;
// additional websites can be added by dropping a manifest into plugins/ or
// installing one from the store catalog, with no code changes or rebuild.
// Tadaima itself is site-agnostic: every site is just a manifest plus an
// extension that POSTs activities to the bridge.
package presence

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"

	"tadaima/internal/logx"
)

// Activity mirrors the JSON payload POSTed by miruro-rpc-extension/content.js.
type Activity struct {
	Clear             bool   `json:"clear"`
	Type              int    `json:"type"`
	Details           string `json:"details"`
	State             string `json:"state"`
	LargeImageKey     string `json:"largeImageKey"`
	LargeImageText    string `json:"largeImageText"`
	StartTimestamp    int64  `json:"startTimestamp"`
	EndTimestamp      int64  `json:"endTimestamp"`
	StatusDisplayType int    `json:"statusDisplayType"`
	// Optional routing hints for future multi-site extensions.
	Plugin string `json:"plugin,omitempty"`
	Origin string `json:"origin,omitempty"`
}

// Envelope carries the activity plus HTTP-level routing hints.
type Envelope struct {
	Activity
	HeaderPlugin string
	HeaderOrigin string
}

// Match decides which browser extensions may use a presence manifest.
type Match struct {
	Plugin string   `json:"plugin,omitempty"`
	Hosts  []string `json:"hosts,omitempty"`
}

// Defaults supplies fallback artwork/text when an extension omits them.
type Defaults struct {
	Details        string `json:"details,omitempty"`
	LargeImageKey  string `json:"large_image_key,omitempty"`
	LargeImageText string `json:"large_image_text,omitempty"`
	SmallImageKey  string `json:"small_image_key,omitempty"`
	SmallImageText string `json:"small_image_text,omitempty"`
}

// Manifest is a declarative, shareable presence definition.
type Manifest struct {
	ID          string   `json:"id"`
	Name        string   `json:"name"`
	Version     string   `json:"version"`
	Description string   `json:"description,omitempty"`
	BuiltIn     bool     `json:"built_in,omitempty"`
	Match       Match    `json:"match"`
	Defaults    Defaults `json:"defaults"`
	SourceURL   string   `json:"source_url,omitempty"`
	SHA256      string   `json:"sha256,omitempty"`
}

// The exact constants used by miruro-rpc-extension/content.js.
const (
	MiruroLogo          = "https://cdn.jsdelivr.net/gh/DulinNethmira/miruro-discord-rpc@main/assets/icon.png"
	MiruroDefaultCover  = "https://s4.anilist.co/file/anilistcdn/media/anime/cover/large/bx813-ZhnFNOeCU5dQ.png"
)

func BuiltInMiruro() Manifest {
	return Manifest{
		ID:          "miruro",
		Name:        "Miruro",
		Version:     "1.0.0",
		Description: "Miruro anime and episode presence",
		BuiltIn:     true,
		Match: Match{
			Plugin: "miruro",
			Hosts: []string{
				"miruro.tv", "miruro.cx", "miruro.online", "miruro.to", "miruro.bz",
			},
		},
		Defaults: Defaults{
			LargeImageKey:  MiruroLogo,
			LargeImageText: "Miruro",
		},
	}
}

// Engine holds the built-in presence plus any user-installed manifests.
type Engine struct {
	mu         sync.RWMutex
	dir        string
	log        *logx.Logger
	plugins    map[string]*Manifest
	disabled   map[string]bool
	covers     map[string]string // anime title -> last real cover URL
	coverOrder []string
}

func New(dir string, log *logx.Logger, disabled []string) *Engine {
	log.Enter(dir)
	defer log.Leave()
	e := &Engine{
		dir:      dir,
		log:      log,
		plugins:  make(map[string]*Manifest),
		disabled: make(map[string]bool),
		covers:   make(map[string]string),
	}
	for _, id := range disabled {
		e.disabled[id] = true
	}
	return e
}

// Load reads built-in and on-disk manifests. Errors in individual files are
// logged and skipped so one bad manifest never breaks the app.
func (e *Engine) Load() error {
	e.log.Enter()
	defer e.log.Leave()
	e.mu.Lock()
	defer e.mu.Unlock()

	e.plugins = make(map[string]*Manifest)
	builtIn := BuiltInMiruro()
	e.plugins[builtIn.ID] = &builtIn

	entries, err := os.ReadDir(e.dir)
	if err != nil {
		if os.IsNotExist(err) {
			e.log.Info("plugins directory does not exist yet: %s", e.dir)
			return nil
		}
		return err
	}
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(strings.ToLower(entry.Name()), ".json") {
			continue
		}
		path := filepath.Join(e.dir, entry.Name())
		data, rerr := os.ReadFile(path)
		if rerr != nil {
			e.log.Err("read manifest "+path, rerr)
			continue
		}
		var m Manifest
		if jerr := json.Unmarshal(data, &m); jerr != nil {
			e.log.Warn("invalid manifest %s: %v", path, jerr)
			continue
		}
		if verr := validate(&m); verr != nil {
			e.log.Warn("rejected manifest %s: %v", path, verr)
			continue
		}
		m.BuiltIn = false
		if m.SHA256 != "" {
			sum := sha256.Sum256(data)
			if !strings.EqualFold(hex.EncodeToString(sum[:]), m.SHA256) {
				e.log.Warn("manifest %s failed self-checksum", path)
				continue
			}
		}
		e.plugins[m.ID] = &m
		e.log.Info("loaded presence plugin id=%s name=%q version=%s", m.ID, m.Name, m.Version)
	}
	e.log.Info("presence engine loaded %d plugin(s)", len(e.plugins))
	return nil
}

func validate(m *Manifest) error {
	m.ID = strings.ToLower(strings.TrimSpace(m.ID))
	if m.ID == "" || m.ID == "miruro" {
		return errors.New("missing or reserved id")
	}
	if len(m.ID) > 40 || strings.ContainsAny(m.ID, `\/:`) {
		return errors.New("unsafe id")
	}
	if strings.TrimSpace(m.Name) == "" {
		return errors.New("missing name")
	}
	if m.Defaults.LargeImageKey != "" && !isSafeImageKey(m.Defaults.LargeImageKey) {
		return errors.New("unsafe default large_image_key")
	}
	return nil
}

func isSafeImageKey(k string) bool {
	if strings.HasPrefix(k, "mp:") {
		return true
	}
	u, err := url.Parse(k)
	return err == nil && (u.Scheme == "https" || u.Scheme == "http") && u.Host != ""
}

// Resolve picks the plugin for an incoming activity. The built-in Miruro
// presence is the default so the unmodified example extension works as-is.
func (e *Engine) Resolve(env Envelope) *Manifest {
	e.log.Enter(env.Plugin, env.Origin, env.HeaderPlugin, env.HeaderOrigin)
	defer e.log.Leave()

	e.mu.RLock()
	defer e.mu.RUnlock()

	name := firstNonEmpty(env.Plugin, env.HeaderPlugin)
	origin := firstNonEmpty(env.Origin, env.HeaderOrigin)
	if name != "" {
		if m, ok := e.plugins[strings.ToLower(name)]; ok {
			e.log.Trace("resolved plugin by name: %s", m.ID)
			return clone(m)
		}
		e.log.Warn("unknown plugin hint %q, falling back", name)
	}
	if origin != "" {
		host := strings.ToLower(origin)
		if u, err := url.Parse(origin); err == nil && u.Host != "" {
			host = strings.ToLower(u.Hostname())
		}
		for _, m := range e.plugins {
			for _, h := range m.Match.Hosts {
				if host == h || strings.HasSuffix(host, "."+h) {
					e.log.Trace("resolved plugin %s by host %s", m.ID, host)
					return clone(m)
				}
			}
		}
	}
	if m, ok := e.plugins["miruro"]; ok {
		e.log.Trace("resolved default plugin: %s", m.ID)
		return clone(m)
	}
	return nil
}

// ToDiscord converts an extension activity into the Discord SET_ACTIVITY
// activity object, using plugin defaults where needed.
func (e *Engine) ToDiscord(a Activity, m *Manifest) map[string]any {
	e.log.Enter(a.Clear, a.Type, a.Details, a.State)
	defer e.log.Leave()
	if a.Clear {
		e.log.Step("clear activity -> nil")
		return nil
	}

	var def Defaults
	pluginName := "Tadaima"
	if m != nil {
		def = m.Defaults
		if m.Name != "" {
			pluginName = m.Name
		}
	}
	details := clampText(firstNonEmpty(a.Details, def.Details, pluginName), 128)
	state := clampText(a.State, 128)
	largeImage := e.resolveCover(a, firstNonEmpty(a.LargeImageKey, def.LargeImageKey))
	largeText := clampText(firstNonEmpty(a.LargeImageText, def.LargeImageText, details), 128)

	assets := map[string]any{}
	if largeImage != "" {
		assets["large_image"] = largeImage
	}
	if largeText != "" {
		assets["large_text"] = largeText
	}
	if def.SmallImageKey != "" {
		assets["small_image"] = def.SmallImageKey
	}
	if def.SmallImageText != "" {
		assets["small_text"] = def.SmallImageText
	}

	discordType := a.Type
	if discordType != 0 && discordType != 2 && discordType != 3 && discordType != 5 {
		e.log.Warn("unsupported activity type=%d, using 0", discordType)
		discordType = 0
	}

	out := map[string]any{
		"type":     discordType,
		"details":  details,
		"state":    state,
		"instance": false,
	}
	if len(assets) > 0 {
		out["assets"] = assets
	}
	start, end := normalizeTimestamps(a.StartTimestamp, a.EndTimestamp)
	if start > 0 || end > 0 {
		ts := map[string]any{}
		if start > 0 {
			ts["start"] = start
		}
		if end > start {
			ts["end"] = end
		}
		out["timestamps"] = ts
	}
	if a.StatusDisplayType > 0 {
		out["status_display_type"] = a.StatusDisplayType
	}
	e.log.Trace("discord activity built: %v", out)
	return out
}

// resolveCover keeps a small per-title cache of real anime cover URLs. Miruro's
// SPA can briefly report a missing cover or the generic logo while loading;
// reusing the last known cover for the same anime prevents the Discord icon
// from flashing in place of the actual cover art.
func (e *Engine) resolveCover(a Activity, given string) string {
	given = strings.TrimSpace(given)
	if a.Type != 3 && a.State != "Browsing Anime Details" {
		return given // browsing/search screens intentionally use the site logo
	}
	title := strings.TrimSpace(a.Details)
	if title == "" {
		return given
	}
	fallback := given == "" || given == MiruroLogo

	e.mu.Lock()
	defer e.mu.Unlock()
	if cached, ok := e.covers[title]; ok {
		// The extension's static DEFAULT_LARGE_IMAGE is only a fallback when
		// we already know a different real cover for this anime.
		if fallback || (given == MiruroDefaultCover && cached != MiruroDefaultCover) {
			e.log.Trace("reusing cached cover for %q: %s", title, cached)
			return cached
		}
		e.rememberCoverLocked(title, given)
		return given
	}
	if !fallback {
		e.rememberCoverLocked(title, given)
	}
	return given
}

func (e *Engine) rememberCoverLocked(title, url string) {
	if prev, ok := e.covers[title]; ok && prev == url {
		return
	}
	if _, exists := e.covers[title]; !exists {
		e.coverOrder = append(e.coverOrder, title)
	}
	e.covers[title] = url
	const maxCovers = 64
	if len(e.coverOrder) > maxCovers {
		oldest := e.coverOrder[0]
		e.coverOrder = e.coverOrder[1:]
		delete(e.covers, oldest)
	}
}

// JS Date.now() is milliseconds; Discord timestamps are Unix seconds.
func normalizeTimestamps(start, end int64) (int64, int64) {
	const msThreshold = 100_000_000_000 // year 5138 in seconds
	if start > msThreshold {
		start /= 1000
	}
	if end > msThreshold {
		end /= 1000
	}
	return start, end
}

func clampText(s string, max int) string {
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	return string(r[:max-3]) + "..."
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

func clone(m *Manifest) *Manifest {
	c := *m
	return &c
}

// View is the public, JSON-friendly representation of an installed presence.
type View struct {
	ID          string   `json:"id"`
	Name        string   `json:"name"`
	Version     string   `json:"version"`
	Description string   `json:"description,omitempty"`
	BuiltIn     bool     `json:"built_in"`
	Enabled     bool     `json:"enabled"`
	SourceURL   string   `json:"source_url,omitempty"`
	Hosts       []string `json:"hosts,omitempty"`
}

func (e *Engine) List() []View {
	e.log.Enter()
	defer e.log.Leave()
	e.mu.RLock()
	defer e.mu.RUnlock()
	out := make([]View, 0, len(e.plugins))
	for _, m := range e.plugins {
		out = append(out, View{
			ID:          m.ID,
			Name:        m.Name,
			Version:     m.Version,
			Description: m.Description,
			BuiltIn:     m.BuiltIn,
			Enabled:     !e.disabled[m.ID],
			SourceURL:   m.SourceURL,
			Hosts:       m.Match.Hosts,
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

func (e *Engine) IsEnabled(id string) bool {
	e.mu.RLock()
	defer e.mu.RUnlock()
	_, exists := e.plugins[id]
	return exists && !e.disabled[id]
}

// SetDisabled replaces the disabled-presence set (persisted by config).
func (e *Engine) SetDisabled(ids []string) {
	e.log.Enter("count=%d", len(ids))
	defer e.log.Leave()
	e.mu.Lock()
	defer e.mu.Unlock()
	e.disabled = make(map[string]bool, len(ids))
	for _, id := range ids {
		e.disabled[id] = true
	}
}

// Install validates and writes a manifest to the plugins directory.
func (e *Engine) Install(data []byte, expectedSHA256 string) (*Manifest, error) {
	e.log.Enter("bytes=%d", len(data))
	defer e.log.Leave()
	if expectedSHA256 != "" {
		sum := sha256.Sum256(data)
		if !strings.EqualFold(hex.EncodeToString(sum[:]), expectedSHA256) {
			return nil, errors.New("SHA-256 mismatch")
		}
	}
	var m Manifest
	if err := json.Unmarshal(data, &m); err != nil {
		return nil, fmt.Errorf("invalid manifest JSON: %w", err)
	}
	if err := validate(&m); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(e.dir, 0o755); err != nil {
		return nil, err
	}
	path := filepath.Join(e.dir, m.ID+".json")
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return nil, err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return nil, err
	}
	if err := e.Load(); err != nil {
		return nil, err
	}
	e.log.Info("installed presence %s", m.ID)
	return &m, nil
}

// Remove deletes a user-installed manifest.
func (e *Engine) Remove(id string) error {
	e.log.Enter(id)
	defer e.log.Leave()
	e.mu.RLock()
	m, ok := e.plugins[id]
	e.mu.RUnlock()
	if !ok {
		return fmt.Errorf("unknown presence %q", id)
	}
	if m.BuiltIn {
		return errors.New("built-in presence cannot be removed")
	}
	path := filepath.Join(e.dir, id+".json")
	if err := os.Remove(path); err != nil {
		return err
	}
	e.mu.Lock()
	delete(e.disabled, id)
	e.mu.Unlock()
	return e.Load()
}
