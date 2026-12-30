package store

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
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

// The Miruro manifest is a realistic fixture: icons, action icon, background
// worker, two content-script entries.
const testManifest = `{
  "manifest_version": 3,
  "name": "Re:ANIME Discord Rich Presence",
  "version": "1.0.0",
  "icons": {"16": "icons/icon16.png", "48": "icons/icon48.png", "128": "icons/icon128.png"},
  "action": {"default_icon": "icons/icon128.png", "default_title": "RPC"},
  "background": {"service_worker": "background.js"},
  "content_scripts": [
    {"matches": ["*://*.reanime.cz/*"], "js": ["content.js"]},
    {"matches": ["<all_urls>"], "js": ["iframe.js"], "all_frames": true}
  ]
}`

func TestManifestFileList(t *testing.T) {
	files, err := manifestFileList([]byte(testManifest))
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"background.js", "content.js", "icons/icon128.png",
		"icons/icon16.png", "icons/icon48.png", "iframe.js",
	}
	if len(files) != len(want) {
		t.Fatalf("got %v, want %v", files, want)
	}
	for i := range want {
		if files[i] != want[i] {
			t.Fatalf("file[%d] = %q, want %q", i, files[i], want[i])
		}
	}
}

func TestManifestFileListRejectsUnsafe(t *testing.T) {
	bad := []string{
		`{"icons": {"16": "../evil.png"}}`,
		`{"background": {"service_worker": "C:\\evil.js"}}`,
		`{"background": {"service_worker": "https://evil/x.js"}}`,
		`{"background": {"service_worker": "/abs/path.js"}}`,
		`{"background": {"service_worker": "wild*card.js"}}`,
		`{}`,
	}
	for _, b := range bad {
		if _, err := manifestFileList([]byte(b)); err == nil {
			t.Errorf("manifest %q accepted, want rejection", b)
		}
	}
}

func TestManagerInstallRemoveFlow(t *testing.T) {
	// A fake raw.githubusercontent serving one extension package.
	files := map[string]string{
		"manifest.json":     testManifest,
		"background.js":     "// bg",
		"content.js":        "// content",
		"iframe.js":         "// iframe",
		"icons/icon16.png":  "png16",
		"icons/icon48.png":  "png48",
		"icons/icon128.png": "png128",
	}
	srv := httptest.NewTLSServer(http.FileServer(http.Dir(func() string {
		dir := t.TempDir()
		for name, content := range files {
			p := filepath.Join(dir, filepath.FromSlash(name))
			if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		return dir
	}())))
	defer srv.Close()

	dir := t.TempDir()
	engine := presence.New(filepath.Join(dir, "plugins"), testLogger(t), nil)
	if err := engine.Load(); err != nil {
		t.Fatal(err)
	}
	m := NewManager(filepath.Join(dir, "extensions"), filepath.Join(dir, "extensions.json"), engine, testLogger(t))
	m.http = srv.Client() // trust the test TLS cert

	presenceManifest := json.RawMessage(`{
		"id": "reanime", "name": "Re:ANIME", "version": "1.0.0",
		"match": {"plugin": "reanime", "hosts": ["reanime.cz"]},
		"defaults": {"details": "Browsing Re:ANIME"}
	}`)
	cat := &Catalog{
		Version:    2,
		RawBase:    srv.URL, // httptest URLs are https
		Extensions: []ExtensionItem{{ID: "Reanime", Name: "Re:ANIME", Version: "1.0.0", Path: "", BaseURL: srv.URL, Presence: presenceManifest, Hosts: []string{"reanime.cz"}}},
	}
	item := cat.Extensions[0]

	// 1. Install.
	inst, err := m.InstallExtension(context.Background(), cat, item)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(inst.Folder, "manifest.json")); err != nil {
		t.Fatal("manifest.json missing after install")
	}
	if _, err := os.Stat(filepath.Join(inst.Folder, "icons", "icon128.png")); err != nil {
		t.Fatal("icons/icon128.png missing after install")
	}
	if _, err := os.Stat(filepath.Join(dir, "extensions.json")); err != nil {
		t.Fatal("extensions.json not written")
	}

	// 2. Presence manifest installed, extension visible + enabled.
	found := false
	for _, v := range engine.List() {
		if v.ID == "reanime" {
			found = true
		}
	}
	if !found {
		t.Fatal("reanime presence manifest not installed")
	}
	self := m.Self("reanime")
	if !self.Managed || !self.Installed || !self.Enabled || self.Uninstall {
		t.Fatalf("self after install = %+v", self)
	}

	// 3. Reinstall (update) is idempotent.
	if _, err := m.InstallExtension(context.Background(), cat, item); err != nil {
		t.Fatal(err)
	}

	// 4. Register → loaded in browser view.
	if s := m.Register(Registration{ID: "reanime", Version: "1.0.0", ExtensionID: "abc"}); !s.Managed {
		t.Fatalf("register self = %+v", s)
	}
	views := m.Views()
	var view *ExtView
	for i := range views {
		if views[i].ID == "reanime" {
			view = &views[i]
		}
	}
	if view == nil {
		t.Fatal("reanime missing from views")
	}
	if !view.StoreInstalled || !view.Browser.Loaded || view.Browser.ExtensionID != "abc" {
		t.Fatalf("view = %+v", view)
	}

	// 5. Remove → folder gone, presence gone, tombstone active.
	if err := m.RemoveExtension("reanime"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(inst.Folder); !os.IsNotExist(err) {
		t.Fatal("folder still present after remove")
	}
	for _, v := range engine.List() {
		if v.ID == "reanime" {
			t.Fatal("presence manifest still installed after remove")
		}
	}
	self = m.Self("reanime")
	if self.Managed || !self.Uninstall {
		t.Fatalf("self after remove = %+v, want unmanaged+tombstoned", self)
	}

	// 6. Fresh manager sees the same state from disk (tombstone persisted).
	m2 := NewManager(filepath.Join(dir, "extensions"), filepath.Join(dir, "extensions.json"), engine, testLogger(t))
	if s := m2.Self("reanime"); !s.Uninstall {
		t.Fatalf("tombstone not persisted: %+v", s)
	}
}

func TestResolveBaseURL(t *testing.T) {
	cat := &Catalog{RawBase: "https://raw.example.com/main"}
	item := ExtensionItem{Path: "store/extensions/reanime"}
	u, err := resolveBaseURL(cat, item)
	if err != nil || u != "https://raw.example.com/main/store/extensions/reanime" {
		t.Fatalf("got %q err=%v", u, err)
	}
	item.BaseURL = "https://other.example/x/"
	if u, _ := resolveBaseURL(cat, item); u != "https://other.example/x" {
		t.Fatalf("base_url override ignored: %q", u)
	}
	if _, err := resolveBaseURL(&Catalog{}, ExtensionItem{Path: "x"}); err == nil {
		t.Fatal("missing raw_base should error")
	}
	if _, err := resolveBaseURL(cat, ExtensionItem{BaseURL: "http://insecure"}); err == nil {
		t.Fatal("http base should be rejected")
	}
}
