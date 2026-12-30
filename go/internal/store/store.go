// Package store implements the presence/extension catalog: a small JSON
// index hosted in the project's GitHub repo that users can browse and install
// from, with SHA-256 verification for presence manifests.
//
// Catalog v2 additionally lists browser extension packages: each entry points
// at a directory of extension files in the repo (or any HTTPS base URL). The
// manager downloads the extension's manifest.json, derives the full file set
// from it, and materialises a "Load unpacked"-ready folder inside the app's
// extensions directory. It also tracks installed extensions in extensions.json
// (including tombstones for removals, which loaded extensions pick up and act
// on by uninstalling themselves from the browser).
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
	Version    int             `json:"version"`
	RawBase    string          `json:"raw_base,omitempty"`
	Extensions []ExtensionItem `json:"extensions,omitempty"`
	Presences  []Item          `json:"presences,omitempty"` // v1 manifest-only entries
}

// ExtensionItem is one browser extension package in the catalog.
type ExtensionItem struct {
	ID          string          `json:"id"`
	Name        string          `json:"name"`
	Version     string          `json:"version"`
	Description string          `json:"description,omitempty"`
	Hosts       []string        `json:"hosts,omitempty"`
	Path        string          `json:"path,omitempty"`     // repo-relative dir, joined with catalog raw_base
	BaseURL     string          `json:"base_url,omitempty"` // explicit HTTPS dir URL, overrides path
	Presence    json.RawMessage `json:"presence,omitempty"` // host-side presence manifest to install
	Firefox     *FirefoxSpec    `json:"firefox,omitempty"`  // silent install via Firefox policy
	SourceURL   string          `json:"source_url,omitempty"`
}

// FirefoxSpec describes how an extension is silently deployed to Firefox:
// a Mozilla-signed (unlisted AMO) XPI at a stable HTTPS URL, force-installed
// through the per-user ExtensionSettings policy. Firefox then installs,
// updates and re-installs it on its own.
type FirefoxSpec struct {
	AddonID    string `json:"addon_id"`
	InstallURL string `json:"install_url"`
}

// Item is a v1 catalog entry: a presence manifest only.
type Item struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Version     string `json:"version"`
	Description string `json:"description,omitempty"`
	ManifestURL string `json:"manifest_url"`
	SHA256      string `json:"sha256,omitempty"`
	SourceURL   string `json:"source_url,omitempty"`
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
	s.log.Info("catalog loaded: %d extension(s), %d presence(s)",
		len(cat.Extensions), len(cat.Presences))
	return &cat, nil
}

// Install downloads and installs a v1 presence manifest.
func (s *Store) Install(ctx context.Context, item Item) error {
	s.log.Enter(item.ID, item.ManifestURL)
	defer s.log.Leave()
	if !strings.HasPrefix(item.ManifestURL, "https://") {
		return fmt.Errorf("manifest URL must use HTTPS")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, item.ManifestURL, nil)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", "tadaima/"+Version)
	resp, err := s.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("manifest HTTP %d", resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, 256<<10))
	if err != nil {
		return err
	}
	s.log.Trace("manifest downloaded: %d bytes", len(data))
	_, err = s.engine.Install(data, item.SHA256)
	return err
}

// FindExtension returns the catalog entry with the given id.
func (c *Catalog) FindExtension(id string) (ExtensionItem, bool) {
	id = strings.ToLower(strings.TrimSpace(id))
	for _, e := range c.Extensions {
		if strings.ToLower(strings.TrimSpace(e.ID)) == id {
			return e, true
		}
	}
	return ExtensionItem{}, false
}
