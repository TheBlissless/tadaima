package presence

import (
	"path/filepath"
	"testing"

	"tadaima/internal/logx"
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

const manifest = `{
  "id": "reanime",
  "name": "Re:ANIME",
  "version": "1.0.0",
  "match": { "plugin": "reanime", "hosts": ["reanime.cz"] },
  "defaults": {
    "details": "Browsing Re:ANIME",
    "large_image_key": "https://example.com/icon128.png",
    "large_image_text": "Re:ANIME",
    "small_image_key": "https://example.com/small.png"
  }
}`

func newEngine(t *testing.T) *Engine {
	t.Helper()
	e := New(filepath.Join(t.TempDir(), "plugins"), testLogger(t), nil)
	if err := e.Load(); err != nil {
		t.Fatal(err)
	}
	return e
}

func TestEngineEmptyByDefault(t *testing.T) {
	e := newEngine(t)
	if views := e.List(); len(views) != 0 {
		t.Fatalf("engine should start empty, got %v", views)
	}
	// With no presences installed, nothing matches and nothing is resolved.
	if m := e.Resolve(Envelope{Activity: Activity{Plugin: "miruro"}}); m != nil {
		t.Fatalf("resolved %v from an empty engine", m)
	}
	if m := e.Resolve(Envelope{Activity: Activity{Plugin: "reanime", Details: "x"}}); m != nil {
		t.Fatalf("resolved %v without any manifest", m)
	}
}

func TestInstallResolveRemove(t *testing.T) {
	e := newEngine(t)
	if _, err := e.Install([]byte(manifest), ""); err != nil {
		t.Fatal(err)
	}
	if m := e.Resolve(Envelope{Activity: Activity{Plugin: "reanime"}}); m == nil || m.ID != "reanime" {
		t.Fatal("plugin hint did not resolve to the installed manifest")
	}
	if m := e.Resolve(Envelope{HeaderOrigin: "https://reanime.cz/watch/x"}); m == nil || m.ID != "reanime" {
		t.Fatal("origin host did not resolve to the installed manifest")
	}
	// Unknown sites stay unknown (no built-in fallback anymore).
	if m := e.Resolve(Envelope{HeaderOrigin: "https://other.example/"}); m != nil {
		t.Fatalf("unknown origin resolved to %v", m.ID)
	}
	if err := e.Remove("reanime"); err != nil {
		t.Fatalf("removing an installed presence failed: %v", err)
	}
	if views := e.List(); len(views) != 0 {
		t.Fatalf("presence still listed after remove: %v", views)
	}
}

func TestToDiscordSmallImage(t *testing.T) {
	e := newEngine(t)
	if _, err := e.Install([]byte(manifest), ""); err != nil {
		t.Fatal(err)
	}
	m := e.Resolve(Envelope{Activity: Activity{Plugin: "reanime"}})

	// Activity small image wins while watching.
	a := Activity{
		Type:           3,
		Details:        "JUJUTSU KAISEN",
		State:          "Episode 1",
		LargeImageKey:  "https://s4.anilist.co/cover.jpg",
		SmallImageKey:  "https://example.com/watch-mark.png",
		SmallImageText: "Re:ANIME",
	}
	out := e.ToDiscord(a, m)
	assets := out["assets"].(map[string]any)
	if assets["large_image"] != "https://s4.anilist.co/cover.jpg" {
		t.Fatalf("large_image = %v", assets["large_image"])
	}
	if assets["small_image"] != "https://example.com/watch-mark.png" {
		t.Fatalf("small_image = %v", assets["small_image"])
	}
	if assets["small_text"] != "Re:ANIME" {
		t.Fatalf("small_text = %v", assets["small_text"])
	}

	// Without an activity small image, the manifest default applies.
	out = e.ToDiscord(Activity{Type: 0, Details: "Browsing"}, m)
	assets = out["assets"].(map[string]any)
	if assets["small_image"] != "https://example.com/small.png" {
		t.Fatalf("default small_image = %v", assets["small_image"])
	}
	if assets["large_image"] != "https://example.com/icon128.png" {
		t.Fatalf("default large_image = %v", assets["large_image"])
	}
}

func TestToDiscordPresenceTemplate(t *testing.T) {
	// Manifest shaped like the shipped ones: site-name browsing defaults,
	// no small_image_key (browsing screens carry no small image).
	const siteManifest = `{
	  "id": "reanime",
	  "name": "Re:ANIME",
	  "version": "1.0.3",
	  "match": { "plugin": "reanime", "hosts": ["reanime.cz"] },
	  "defaults": {
	    "details": "Re:ANIME",
	    "large_image_key": "https://example.com/site-icon.png",
	    "large_image_text": "Re:ANIME"
	  }
	}`
	e := newEngine(t)
	if _, err := e.Install([]byte(siteManifest), ""); err != nil {
		t.Fatal(err)
	}
	m := e.Resolve(Envelope{Activity: Activity{Plugin: "reanime"}})

	// Homepage: site name on the title line, "Browsing homepage" below,
	// site icon as the big image, no small image.
	home := Activity{
		Type:          3,
		Details:       "Re:ANIME",
		State:         "Browsing homepage",
		LargeImageKey: "https://example.com/site-icon.png",
		LargeImageText: "Re:ANIME",
	}
	out := e.ToDiscord(home, m)
	if out["details"] != "Re:ANIME" || out["state"] != "Browsing homepage" {
		t.Fatalf("homepage lines wrong: %v", out)
	}
	assets := out["assets"].(map[string]any)
	if _, has := assets["small_image"]; has {
		t.Fatalf("homepage should not show a small image: %v", assets)
	}

	// Anime details page: anime title, "Viewing anime details", anime
	// cover as the big image and the site mark in the corner.
	details := Activity{
		Type:           3,
		Details:        "JUJUTSU KAISEN",
		State:          "Viewing anime details",
		LargeImageKey:  "https://cdn.anilist/cover.jpg",
		LargeImageText: "JUJUTSU KAISEN",
		SmallImageKey:  "https://example.com/site-icon.png",
		SmallImageText: "Re:ANIME",
	}
	out = e.ToDiscord(details, m)
	if out["details"] != "JUJUTSU KAISEN" || out["state"] != "Viewing anime details" {
		t.Fatalf("details-page lines wrong: %v", out)
	}
	assets = out["assets"].(map[string]any)
	if assets["large_image"] != "https://cdn.anilist/cover.jpg" {
		t.Fatalf("details-page big image = %v", assets["large_image"])
	}
	if assets["small_image"] != "https://example.com/site-icon.png" {
		t.Fatalf("details-page small image = %v", assets["small_image"])
	}

	// The details page's cover is cached so a briefly missing cover comes
	// back instead of flashing the site icon.
	if len(e.covers) != 1 || e.covers["JUJUTSU KAISEN"] != "https://cdn.anilist/cover.jpg" {
		t.Fatalf("details-page cover not cached: %v", e.covers)
	}

	// Homepage browsing (big image = site icon = the manifest fallback)
	// never gets remembered — the cache stays anime-only.
	if got := e.resolveCover(home, "https://example.com/site-icon.png", "https://example.com/site-icon.png"); got != "https://example.com/site-icon.png" {
		t.Fatalf("homepage image unexpectedly resolved: %v", got)
	}
	if len(e.covers) != 1 {
		t.Fatalf("homepage browsing polluted the cover cache: %v", e.covers)
	}
}

func TestToDiscordPlaybackCoverCache(t *testing.T) {
	e := newEngine(t)
	if _, err := e.Install([]byte(manifest), ""); err != nil {
		t.Fatal(err)
	}
	m := e.Resolve(Envelope{Activity: Activity{Plugin: "reanime"}})

	// Playback: episode title as the title line, anime title on the big
	// image text, site mark as the small image.
	playback := func(large string) Activity {
		return Activity{
			Type:           3,
			Details:        "Global Training",
			State:          "Episode 12",
			LargeImageKey:  large,
			LargeImageText: "Dragon Ball Z",
			SmallImageKey:  "https://example.com/site.png",
			SmallImageText: "Re:ANIME",
		}
	}
	e.ToDiscord(playback("https://cdn.anilist/real-cover.jpg"), m)
	// The SPA briefly loses the cover: the cached one must come back.
	out := e.ToDiscord(playback(""), m)
	assets := out["assets"].(map[string]any)
	if assets["large_image"] != "https://cdn.anilist/real-cover.jpg" {
		t.Fatalf("cached cover not reused: %v", assets["large_image"])
	}
	if assets["large_text"] != "Dragon Ball Z" {
		t.Fatalf("large_text = %v", assets["large_text"])
	}
}

func TestDisabledPresenceIgnored(t *testing.T) {
	e := newEngine(t)
	if _, err := e.Install([]byte(manifest), ""); err != nil {
		t.Fatal(err)
	}
	if !e.IsEnabled("reanime") {
		t.Fatal("presence should be enabled after install")
	}
	e.SetDisabled([]string{"reanime"})
	if e.IsEnabled("reanime") {
		t.Fatal("presence should be disabled")
	}
}
