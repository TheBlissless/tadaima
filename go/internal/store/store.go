// Package store implements the PreMiD-style presence store: a small JSON
// catalog hosted in the project's GitHub repo. Each entry is one website
// presence (metadata.json + presence.js). The host downloads them on
// dashboard Install, feeds the manifest to the presence engine, and
// writes the script into the managed browser extension folder so the
// universal Tadaima extension registers it for its sites.
package store

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"tadaima/internal/logx"
	"tadaima/internal/presence"
)

const Version = "1.1.0"

type Catalog struct {
	Version   int             `json:"version"`
	RawBase   string          `json:"raw_base"`
	Extension ExtensionSource `json:"extension"` // the universal browser extension package
	Presences []PresenceItem  `json:"presences"`
}

// ExtensionSource points at the universal Tadaima extension's folder in
// the repo (or any HTTPS base).
type ExtensionSource struct {
	Path    string `json:"path,omitempty"`
	BaseURL string `json:"base_url,omitempty"`
	Version string `json:"version,omitempty"`
}

// PresenceItem is one website presence in the catalog.
type PresenceItem struct {
	ID          string   `json:"id"`
	Name        string   `json:"name"`
	Version     string   `json:"version"`
	Description string   `json:"description,omitempty"`
	Hosts       []string `json:"hosts,omitempty"`
	Path        string   `json:"path,omitempty"`     // repo-relative dir, joined with catalog raw_base
	BaseURL     string   `json:"base_url,omitempty"` // explicit HTTPS dir URL, overrides path
	SourceURL   string   `json:"source_url,omitempty"`
}

// catalogSource unifies how entries resolve their download directory.
type catalogSource struct {
	path    string
	baseURL string
}

type Store struct {
	catalogURL string
	engine     *presence.Engine
	http       *http.Client
	log        *logx.Logger
}

func New(catalogURL string, engine *presence.Engine, log *logx.Logger) *Store {
	log.Enter(catalogURL)
	defer log.Leave()
	return &Store{
		catalogURL: catalogURL,
		engine:     engine,
		http:       &http.Client{Timeout: 20 * time.Second},
		log:        log,
	}
}

func (s *Store) SetCatalogURL(u string) {
	s.catalogURL = u
}

func (s *Store) FetchCatalog(ctx context.Context) (*Catalog, error) {
	s.log.Enter(s.catalogURL)
	defer s.log.Leave()
	if strings.TrimSpace(s.catalogURL) == "" {
		return nil, fmt.Errorf("catalog URL is empty")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, s.catalogURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "tadaima/"+Version)
	resp, err := s.http.Do(req)
	if err != nil {
		s.log.Err("catalog request", err)
		return nil, err
	}
	defer resp.Body.Close()
	s.log.Trace("catalog HTTP %d", resp.StatusCode)
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("catalog HTTP %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, err
	}
	s.log.Trace("catalog body: %s", body)
	var cat Catalog
	if err := json.Unmarshal(body, &cat); err != nil {
		return nil, fmt.Errorf("invalid catalog JSON: %w", err)
	}
	s.log.Info("catalog loaded: %d presence/entries", len(cat.Presences))
	return &cat, nil
}

// FindPresence returns the catalog entry with the given id.
func (c *Catalog) FindPresence(id string) (PresenceItem, bool) {
	id = strings.ToLower(strings.TrimSpace(id))
	for _, p := range c.Presences {
		if strings.ToLower(strings.TrimSpace(p.ID)) == id {
			return p, true
		}
	}
	return PresenceItem{}, false
}
