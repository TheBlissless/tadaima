// Package store implements the future-ready presence catalog: a small JSON
// index hosted in the project's GitHub repo that users can browse and install
// additional website presences from, with SHA-256 verification.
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

const Version = "1.0.0"

type Catalog struct {
	Version   int    `json:"version"`
	Presences []Item `json:"presences"`
}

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
		http:       &http.Client{Timeout: 10 * time.Second},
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
	req.Header.Set("User-Agent", "tadaima/1.0")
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
	s.log.Info("catalog loaded: %d presence(s)", len(cat.Presences))
	return &cat, nil
}

func (s *Store) Install(ctx context.Context, item Item) (*presence.Manifest, error) {
	s.log.Enter(item.ID, item.ManifestURL)
	defer s.log.Leave()
	if !strings.HasPrefix(item.ManifestURL, "https://") {
		return nil, fmt.Errorf("manifest URL must use HTTPS")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, item.ManifestURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "tadaima/1.0")
	resp, err := s.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("manifest HTTP %d", resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, 256<<10))
	if err != nil {
		return nil, err
	}
	s.log.Trace("manifest downloaded: %d bytes", len(data))
	return s.engine.Install(data, item.SHA256)
}
