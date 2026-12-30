package store

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"tadaima/internal/logx"
	"tadaima/internal/presence"
)

func testLogger(t *testing.T) *logx.Logger {
	t.Helper()
	log, err := logx.Open(filepath.Join(t.TempDir(), "test.log"), logx.LevelError)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { log.Close() })
	return log
}

const testExtManifest = `{
  "manifest_version": 3,
  "name": "Tadaima",
  "version": "1.0.0",
  "icons": {"16": "icons/icon16.png", "128": "icons/icon128.png"},
  "background": {"service_worker": "background.js", "scripts": ["background.js"]},
  "content_scripts": [{"matches": ["<all_urls>"], "js": ["iframe.js"], "all_frames": true}]
}`

const testMeta = `{
  "id": "reanime", "name": "Re:ANIME", "version": "1.0.0",
  "match": {"plugin": "reanime", "hosts": ["reanime.cz"]},
  "defaults": {"details": "Browsing Re:ANIME"}
}`

const testScript = `(function () { /* presence */ })();`

// serveAll maps URL paths to file contents over a local HTTPS server.
func serveAll(t *testing.T, files map[string]string) *httptest.Server {
	t.Helper()
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, ok := files[strings.TrimPrefix(r.URL.Path, "/")]
		if !ok {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestPresenceInstallFlow(t *testing.T) {
	srv := serveAll(t, map[string]string{
		"extension/manifest.json":         testExtManifest,
		"extension/background.js":         "// bg",
		"extension/iframe.js":             "// iframe",
		"extension/icons/icon16.png":      "p16",
		"extension/icons/icon128.png":     "p128",
		"presences/reanime/metadata.json": testMeta,
		"presences/reanime/presence.js":   testScript,
	})

	dir := t.TempDir()
	engine := presence.New(filepath.Join(dir, "plugins"), testLogger(t), nil)
	if err := engine.Load(); err != nil {
		t.Fatal(err)
	}
	m := NewManager(filepath.Join(dir, "presences"),
		filepath.Join(dir, "browser-extension", "tadaima-extension"), engine, testLogger(t))
	m.http = srv.Client()

	cat := &Catalog{
		Version:   3,
		RawBase:   srv.URL,
		Extension: ExtensionSource{Path: "extension", Version: "1.0.0"},
		Presences: []PresenceItem{{
			ID: "reanime", Name: "Re:ANIME", Version: "1.0.0",
			Hosts: []string{"reanime.cz"}, Path: "presences/reanime",
		}},
	}

	// 1. Before setup the managed extension folder does not exist.
	if m.ExtensionInstalled() {
		t.Fatal("extension folder should not exist before setup")
	}
	if _, err := m.SetupExtension(context.Background(), cat); err != nil {
		t.Fatal(err)
	}

	// 2. Install the presence.
	inst, err := m.InstallPresence(context.Background(), cat, cat.Presences[0])
	if err != nil {
		t.Fatal(err)
	}
	if inst.ID != "reanime" || inst.Version != "1.0.0" {
		t.Fatalf("installed = %+v", inst)
	}
	// presence manifest went into the engine
	found := false
	for _, v := range engine.List() {
		if v.ID == "reanime" {
			found = true
		}
	}
	if !found {
		t.Fatal("presence manifest not installed")
	}
	// script + index landed in the managed extension folder
	if _, err := os.Stat(filepath.Join(m.ExtensionFolder(), "presences", "reanime", "presence.js")); err != nil {
		t.Fatalf("presence script not written into extension folder: %v", err)
	}
	idx, err := os.ReadFile(filepath.Join(m.ExtensionFolder(), "presences", "index.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(idx), "reanime") {
		t.Fatalf("presence missing from index.json: %s", idx)
	}
	// rev bumped
	if m.Rev() == 0 {
		t.Fatal("revision not bumped by install")
	}

	// 3. Remove: manifest and script gone, tombstoned.
	if err := m.RemovePresence("reanime"); err != nil {
		t.Fatal(err)
	}
	for _, v := range engine.List() {
		if v.ID == "reanime" {
			t.Fatal("presence manifest still installed after remove")
		}
	}
}

func TestSetupExtension(t *testing.T) {
	srv := serveAll(t, map[string]string{
		"extension/manifest.json":     testExtManifest,
		"extension/background.js":     "// bg",
		"extension/iframe.js":         "// iframe",
		"extension/icons/icon16.png":  "p16",
		"extension/icons/icon128.png": "p128",
	})
	dir := t.TempDir()
	engine := presence.New(filepath.Join(dir, "plugins"), testLogger(t), nil)
	extDir := filepath.Join(dir, "browser-extension", "tadaima-extension")
	m := NewManager(filepath.Join(dir, "presences"), extDir, engine, testLogger(t))
	m.http = srv.Client()

	cat := &Catalog{Version: 3, RawBase: srv.URL, Extension: ExtensionSource{Path: "extension"}}
	folder, err := m.SetupExtension(context.Background(), cat)
	if err != nil {
		t.Fatal(err)
	}
	if folder != extDir {
		t.Fatalf("folder = %q, want %q", folder, extDir)
	}
	for _, rel := range []string{"manifest.json", "background.js", "iframe.js", "icons/icon16.png", "presences/index.json"} {
		if _, err := os.Stat(filepath.Join(extDir, filepath.FromSlash(rel))); err != nil {
			t.Fatalf("missing %s after setup: %v", rel, err)
		}
	}
	// The index lists zero presences initially and is valid JSON.
	data, err := os.ReadFile(filepath.Join(extDir, "presences", "index.json"))
	if err != nil {
		t.Fatal(err)
	}
	var idx struct {
		Presences []json.RawMessage `json:"presences"`
	}
	if err := json.Unmarshal(data, &idx); err != nil {
		t.Fatalf("invalid index.json: %v", err)
	}
	if len(idx.Presences) != 0 {
		t.Fatalf("index not empty: %s", data)
	}
}

func TestInstallPresenceBeforeExtensionSetup(t *testing.T) {
	srv := serveAll(t, map[string]string{
		"presences/reanime/metadata.json": testMeta,
		"presences/reanime/presence.js":   testScript,
	})
	dir := t.TempDir()
	engine := presence.New(filepath.Join(dir, "plugins"), testLogger(t), nil)
	// managed folder never created → presence installs host-side only
	m := NewManager(filepath.Join(dir, "presences"), filepath.Join(dir, "nope"), engine, testLogger(t))
	m.http = srv.Client()
	os.RemoveAll(filepath.Join(dir, "nope"))

	cat := &Catalog{Version: 3, RawBase: srv.URL,
		Presences: []PresenceItem{{ID: "reanime", Name: "Re:ANIME", Version: "1.0.0", Path: "presences/reanime", Hosts: []string{"reanime.cz"}}}}
	if _, err := m.InstallPresence(context.Background(), cat, cat.Presences[0]); err != nil {
		t.Fatal(err)
	}
	if len(m.Views()) != 1 {
		t.Fatalf("views = %+v", m.Views())
	}
	// Setting the extension up afterwards restores the script + index.
	setupSrv := serveAll(t, map[string]string{
		"extension/manifest.json":     testExtManifest,
		"extension/background.js":     "// bg",
		"extension/iframe.js":         "// iframe",
		"extension/icons/icon16.png":  "p16",
		"extension/icons/icon128.png": "p128",
	})
	m.http = setupSrv.Client()
	extDir := filepath.Join(dir, "browser-extension", "tadaima-extension")
	m2 := NewManager(filepath.Join(dir, "presences"), extDir, engine, testLogger(t))
	m2.http = setupSrv.Client()
	if err := os.MkdirAll(filepath.Dir(extDir), 0o755); err != nil {
		t.Fatal(err)
	}
	// simulate the pre-installed registry being loaded by a fresh manager
	m2.installed = m.installed
	if _, err := m2.SetupExtension(context.Background(), &Catalog{Version: 3, RawBase: setupSrv.URL, Extension: ExtensionSource{Path: "extension"}}); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(extDir, "presences", "index.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "reanime") {
		t.Fatalf("presence not restored into index after setup: %s", data)
	}
	if _, err := os.Stat(filepath.Join(extDir, "presences", "reanime", "presence.js")); err != nil {
		t.Fatal("presence script not copied on setup")
	}
}

func TestRegisterAndViews(t *testing.T) {
	dir := t.TempDir()
	engine := presence.New(filepath.Join(dir, "plugins"), testLogger(t), nil)
	if _, err := engine.Install([]byte(testMeta), ""); err != nil {
		t.Fatal(err)
	}
	m := NewManager(filepath.Join(dir, "presences"), filepath.Join(dir, "nope"), engine, testLogger(t))

	m.Register(Registration{ID: "tadaima", Version: "1.0.0", ExtensionID: "abc"})
	info := m.ExtensionView()
	if !info.Browser.Loaded || info.Browser.ExtensionID != "abc" {
		t.Fatalf("extension view = %+v", info)
	}
	if info.Setup {
		t.Fatal("extension folder should not exist")
	}
	views := m.Views()
	if len(views) != 1 || views[0].ID != "reanime" || !views[0].Enabled {
		t.Fatalf("views = %+v", views)
	}
}

func TestManifestFileListAndSafePaths(t *testing.T) {
	files, err := manifestFileList([]byte(testExtManifest))
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"background.js", "icons/icon128.png", "icons/icon16.png", "iframe.js"}
	if len(files) != len(want) {
		t.Fatalf("got %v want %v", files, want)
	}
	for i := range want {
		if files[i] != want[i] {
			t.Fatalf("files[%d]=%q want %q", i, files[i], want[i])
		}
	}
	for _, bad := range []string{
		`{"icons": {"16": "../evil.png"}}`,
		`{"background": {"service_worker": "C:\\evil.js"}}`,
		`{"background": {"service_worker": "https://evil/x.js"}}`,
		`{"background": {"service_worker": "/abs/path.js"}}`,
		`{}`,
	} {
		if _, err := manifestFileList([]byte(bad)); err == nil {
			t.Errorf("manifest %q accepted, want rejection", bad)
		}
	}
}

func TestResolveBaseURL(t *testing.T) {
	cat := &Catalog{RawBase: "https://raw.example.com/main"}
	u, err := resolveBaseURL(cat, catalogSource{path: "presences/reanime"})
	if err != nil || u != "https://raw.example.com/main/presences/reanime" {
		t.Fatalf("got %q err=%v", u, err)
	}
	if u, _ := resolveBaseURL(cat, catalogSource{baseURL: "https://other/x/"}); u != "https://other/x" {
		t.Fatalf("base_url override ignored: %q", u)
	}
	if _, err := resolveBaseURL(&Catalog{}, catalogSource{path: "x"}); err == nil {
		t.Fatal("missing raw_base should error")
	}
	if _, err := resolveBaseURL(cat, catalogSource{baseURL: "http://insecure"}); err == nil {
		t.Fatal("http base should be rejected")
	}
}
