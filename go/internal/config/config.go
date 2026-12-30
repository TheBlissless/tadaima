// Package config loads and persists the small user-editable settings file that
// lives next to the executable.
package config

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"tadaima/internal/logx"
)

const DefaultClientID = "1577062623277490327"
const Repo = "TheBlissless/tadaima"
const DefaultCatalogURL = "https://raw.githubusercontent.com/TheBlissless/tadaima/main/presences/catalog.json"

// LegacyCatalogURLs are the v1 (presence manifests) and v2 (one browser
// extension per site) store locations. Configs pointing there are migrated
// to the v3 PreMiD-style presence catalog automatically.
var LegacyCatalogURLs = []string{
	"https://raw.githubusercontent.com/TheBlissless/tadaima/main/store/catalog.json",
}

// Config is the on-disk configuration.
type Config struct {
	ClientID          string   `json:"client_id"`
	Enabled           bool     `json:"enabled"`
	StartWithWindows  bool     `json:"start_with_windows"`
	AutoUpdate        bool     `json:"auto_update"`
	LogLevel          string   `json:"log_level"`
	CatalogURL        string   `json:"catalog_url"`
	BridgePort        int      `json:"bridge_port"`
	DisabledPresences []string `json:"disabled_presences,omitempty"`
}

// Store guards concurrent reads/writes of the config file.
type Store struct {
	mu   sync.RWMutex
	path string
	cfg  Config
	log  *logx.Logger
}

func Default() Config {
	return Config{
		ClientID:         DefaultClientID,
		Enabled:          true,
		StartWithWindows: true,
		AutoUpdate:       true,
		LogLevel:         "trace",
		CatalogURL:       DefaultCatalogURL,
		BridgePort:       3721,
	}
}

func Load(path string, log *logx.Logger) (*Store, error) {
	log.Enter(path)
	defer log.Leave()

	cfg := Default()
	data, err := os.ReadFile(path)
	if err == nil {
		log.Trace("config file bytes=%d", len(data))
		data = []byte(strings.TrimPrefix(string(data), "\ufeff")) // tolerate UTF-8 BOM
		if uerr := json.Unmarshal(data, &cfg); uerr != nil {
			log.Warn("invalid config.json, using defaults: %v", uerr)
			cfg = Default()
		}
	} else if !os.IsNotExist(err) {
		log.Err("read config", err)
		return nil, err
	} else {
		log.Info("config.json not found, creating defaults")
	}

	if cfg.ClientID == "" {
		log.Warn("empty client_id, restoring default")
		cfg.ClientID = DefaultClientID
	}
	if cfg.BridgePort <= 0 || cfg.BridgePort > 65535 {
		log.Warn("invalid bridge_port=%d, restoring 3721", cfg.BridgePort)
		cfg.BridgePort = 3721
	}
	if cfg.CatalogURL == "" {
		cfg.CatalogURL = DefaultCatalogURL
	}
	for _, legacy := range LegacyCatalogURLs {
		if cfg.CatalogURL == legacy {
			log.Info("migrating catalog_url from the old store to the v3 presence catalog")
			cfg.CatalogURL = DefaultCatalogURL
			break
		}
	}
	if cfg.LogLevel == "" {
		cfg.LogLevel = "trace"
	}

	s := &Store{path: path, cfg: cfg, log: log}
	if err := s.saveLocked(); err != nil {
		log.Err("write default config", err)
		return nil, err
	}
	log.Info("config loaded: client_id=%s enabled=%v autostart=%v auto_update=%v log_level=%s port=%d",
		cfg.ClientID, cfg.Enabled, cfg.StartWithWindows, cfg.AutoUpdate, cfg.LogLevel, cfg.BridgePort)
	return s, nil
}

func (s *Store) Get() Config {
	s.mu.RLock()
	defer s.mu.RUnlock()
	s.log.Step("config.Get() -> enabled=%v client_id=%s", s.cfg.Enabled, s.cfg.ClientID)
	return s.cfg
}

// Update mutates the config through a callback and atomically saves the result.
func (s *Store) Update(fn func(*Config)) (Config, error) {
	s.log.Enter()
	defer s.log.Leave()
	s.mu.Lock()
	defer s.mu.Unlock()
	fn(&s.cfg)
	if err := s.saveLocked(); err != nil {
		return s.cfg, err
	}
	s.log.Info("config saved: enabled=%v autostart=%v auto_update=%v log_level=%s",
		s.cfg.Enabled, s.cfg.StartWithWindows, s.cfg.AutoUpdate, s.cfg.LogLevel)
	return s.cfg, nil
}

func (s *Store) saveLocked() error {
	s.log.Enter()
	defer s.log.Leave()
	data, err := json.MarshalIndent(s.cfg, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	if err := os.MkdirAll(filepath.Dir(s.path), 0o755); err != nil {
		return err
	}
	tmp := s.path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return err
	}
	if err := os.Rename(tmp, s.path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	s.log.Trace("config written to %s (%d bytes)", s.path, len(data))
	return nil
}
