// tadaima — a tiny, dependency-free Windows tray host that relays browser
// Rich Presence activities from any number of site extensions to Discord
// over local IPC. Site support is plugin-based (see internal/presence).
package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"time"

	"tadaima/assets"
	"tadaima/internal/bridge"
	"tadaima/internal/config"
	"tadaima/internal/discord"
	"tadaima/internal/logx"
	"tadaima/internal/presence"
	"tadaima/internal/store"
	"tadaima/internal/update"
	"tadaima/internal/win32"
)

// Version is stamped at build time via -ldflags "-X main.version=...".
var version = "0.0.5"

const (
	updateAssetName = "tadaima-go-windows-amd64.zip"
	runValueName    = "Tadaima"

	cmdEnabled    uint16 = 1
	cmdAutostart  uint16 = 2
	cmdAutoUpdate uint16 = 3
	cmdCheckUpd   uint16 = 4
	cmdDashboard  uint16 = 5
	cmdViewLog    uint16 = 6
	cmdExit       uint16 = 7
	cmdStore      uint16 = 8
	cmdPresence0  uint16 = 100
)

type app struct {
	version string
	dir     string
	log     *logx.Logger
	cfg     *config.Store
	engine  *presence.Engine
	store   *store.Store
	xmgr    *store.Manager
	discord *discord.Client
	updater *update.Updater
	bridge  *bridge.Server
	tray    *win32.Tray
	ctx     context.Context
	cancel  context.CancelFunc
	started time.Time

	mu             sync.RWMutex
	lastActivity   map[string]any
	activePresence string
	discordOnline  bool
}

func main() {
	// The tray's Win32 message window must be created and pumped on the
	// same OS thread: Windows delivers a window's messages to the queue of
	// the thread that created it, while the Go scheduler freely migrates
	// goroutines between threads. Without pinning, the pump can end up on
	// a different thread — the icon shows but never responds to clicks.
	runtime.LockOSThread()

	exe, err := os.Executable()
	if err != nil {
		fmt.Fprintln(os.Stderr, "tadaima: cannot locate executable:", err)
		return
	}
	exe, err = filepath.Abs(exe)
	if err != nil {
		return
	}
	dir := filepath.Dir(exe)
	logPath := filepath.Join(dir, "tadaima.log")
	log, err := logx.Open(logPath, logx.LevelTrace)
	if err != nil {
		fmt.Fprintln(os.Stderr, "tadaima: cannot open log file:", err)
		return
	}
	defer log.Close()
	log.Info("=== Tadaima v%s starting (pid=%d exe=%s) ===", version, os.Getpid(), exe)
	log.Enter()

	// Single-instance guard: another tray host would fight over port 3721 and
	// Discord's IPC channel.
	mutexName := `Local\tadaima_1577062623277490327`
	mutex, ok, merr := win32.AcquireSingleton(mutexName)
	if merr != nil {
		log.Err("singleton mutex", merr)
		return
	}
	if !ok {
		log.Warn("another Tadaima instance is already running; exiting")
		return
	}
	defer win32.CloseHandle(mutex)

	a := &app{version: version, dir: dir, log: log, started: time.Now()}
	a.ctx, a.cancel = context.WithCancel(context.Background())
	defer a.cancel()

	a.updater = update.New(version, dir, config.Repo, updateAssetName, nil, log, nil)
	a.updater.Cleanup()
	if a.updater.Info().RestartPending {
		a.log.Info("started after update to v%s", version)
	}

	cfg, err := config.Load(filepath.Join(dir, "config.json"), log)
	if err != nil {
		log.Err("load config", err)
		return
	}
	a.cfg = cfg
	log.SetLevel(logx.ParseLevel(cfg.Get().LogLevel))

	// Keep the HKCU Run entry in sync with the saved setting.
	if err := win32.SetRunKey(runValueName, exe, cfg.Get().StartWithWindows, log); err != nil {
		log.Err("sync Start with Windows", err)
	}

	a.engine = presence.New(filepath.Join(dir, "plugins"), log, cfg.Get().DisabledPresences)
	if err := a.engine.Load(); err != nil {
		log.Err("load presence engine", err)
	}
	a.store = store.New(cfg.Get().CatalogURL, a.engine, log)
	a.xmgr = store.NewManager(filepath.Join(dir, "presences"), filepath.Join(dir, "browser-extension", "tadaima-extension"), a.engine, log)

	a.updater = update.New(version, dir, config.Repo, updateAssetName, cfg, log, func(info update.Info) {
		log.Trace("updater state: available=%v latest=%s updating=%v", info.UpdateAvailable, info.LatestVersion, info.Updating)
	})

	a.discord = discord.New(cfg.Get().ClientID, log, func(connected bool) {
		a.mu.Lock()
		a.discordOnline = connected
		a.mu.Unlock()
		a.refreshTray()
	})

	port := cfg.Get().BridgePort
	a.bridge = bridge.New(fmt.Sprintf("127.0.0.1:%d", port), a, log)
	addr, err := a.bridge.Start()
	if err != nil {
		log.Err("start HTTP bridge", err)
		return
	}
	log.Info("bridge ready at http://%s/activity (extension POST target)", addr)

	a.tray, err = win32.NewTray(a.tooltip(), assets.IconEnabled, assets.IconDisabled,
		a.buildMenu, a.onCommand, log)
	if err != nil {
		log.Err("create tray icon", err)
		return
	}
	// The updater relaunches via os.Exit — make sure it removes the tray
	// icon first, or the old one lingers as a dead ghost.
	a.updater.OnBeforeExit(a.tray.RemoveIcon)

	go a.discord.Start()
	go a.updater.StartLoop(a.ctx)

	log.Info("Tadaima v%s initialized and running", version)
	a.tray.Run() // main thread Win32 message loop

	log.Info("=== Tadaima shutting down ===")
	a.cancel()
	a.discord.Close()
	a.bridge.Shutdown()
	log.Leave()
}

func (a *app) tooltip() string {
	c := a.cfg.Get()
	state := "Enabled"
	if !c.Enabled {
		state = "Disabled"
	}
	disc := "Discord offline"
	a.mu.RLock()
	if a.discordOnline {
		disc = "Discord connected"
	}
	a.mu.RUnlock()
	return fmt.Sprintf("Tadaima v%s - %s - %s", a.version, state, disc)
}

func (a *app) refreshTray() {
	if a.tray == nil {
		return
	}
	a.log.Enter()
	defer a.log.Leave()
	a.tray.SetState(a.cfg.Get().Enabled, a.tooltip())
}

func (a *app) buildMenu() []win32.MenuItem {
	a.log.Enter()
	defer a.log.Leave()
	c := a.cfg.Get()
	items := []win32.MenuItem{
		{ID: cmdEnabled, Label: "Enabled", Checked: c.Enabled},
		{ID: cmdAutostart, Label: "Start with Windows", Checked: c.StartWithWindows},
		{ID: cmdAutoUpdate, Label: "Auto-update", Checked: c.AutoUpdate},
		{Separator: true},
	}
	presences := a.engine.List()
	sub := make([]win32.MenuItem, 0, len(presences)+2)
	for i, p := range presences {
		sub = append(sub, win32.MenuItem{
			ID: cmdPresence0 + uint16(i), Label: p.Name, Checked: p.Enabled,
		})
	}
	sub = append(sub, win32.MenuItem{Separator: true},
		win32.MenuItem{ID: cmdStore, Label: "Presence Store (Dashboard)..."})
	items = append(items, win32.MenuItem{Label: "Presences", Children: sub},
		win32.MenuItem{ID: cmdDashboard, Label: "Open Dashboard"},
		win32.MenuItem{ID: cmdCheckUpd, Label: "Check for Updates"},
		win32.MenuItem{Separator: true},
		win32.MenuItem{ID: cmdViewLog, Label: "View Log"},
		win32.MenuItem{ID: cmdExit, Label: "Exit"})
	return items
}

func (a *app) onCommand(id uint16) {
	a.log.Enter(id)
	defer a.log.Leave()
	c := a.cfg.Get()
	switch {
	case id == win32.CmdDoubleClick || id == cmdDashboard || id == cmdStore:
		a.OpenDashboard()
	case id == cmdEnabled:
		_ = a.SetEnabled(!c.Enabled)
	case id == cmdAutostart:
		_ = a.SetAutostart(!c.StartWithWindows)
	case id == cmdAutoUpdate:
		_ = a.SetAutoUpdate(!c.AutoUpdate)
	case id == cmdCheckUpd:
		info, err := a.CheckUpdate(true)
		if err != nil {
			a.tray.Balloon("Tadaima update", err.Error(), true)
		} else if info.UpdateAvailable {
			a.tray.Balloon("Tadaima update", "Version "+info.LatestVersion+" is available", false)
		} else {
			a.tray.Balloon("Tadaima update", "You are up to date", false)
		}
	case id == cmdViewLog:
		a.ViewLog()
	case id == cmdExit:
		a.Exit()
	case id >= cmdPresence0:
		list := a.engine.List()
		idx := int(id - cmdPresence0)
		if idx >= 0 && idx < len(list) {
			_ = a.SetPresenceEnabled(list[idx].ID, !list[idx].Enabled)
		}
	default:
		a.log.Warn("unknown tray command id=%d", id)
	}
}

/* ── bridge.App implementation ─────────────────────────────────────────── */

func (a *app) OnActivity(env presence.Envelope) {
	a.log.Enter(env.Clear, env.Plugin, env.Details, env.State)
	defer a.log.Leave()

	m := a.engine.Resolve(env)
	if m == nil {
		a.log.Warn("no matching presence plugin; ignoring activity")
		return
	}
	if !a.engine.IsEnabled(m.ID) {
		a.log.Trace("presence %s disabled; ignoring", m.ID)
		return
	}

	if env.Clear {
		a.log.Info("clearing Discord presence (plugin=%s)", m.ID)
		a.mu.Lock()
		a.lastActivity = nil
		a.activePresence = ""
		a.mu.Unlock()
		if a.cfg.Get().Enabled {
			if err := a.discord.SetActivity(nil); err != nil {
				a.log.Err("clear Discord activity", err)
			}
		}
		return
	}

	activity := a.engine.ToDiscord(env.Activity, m)
	a.mu.Lock()
	a.lastActivity = activity
	a.activePresence = m.ID
	a.mu.Unlock()
	a.log.Info("activity from %s: details=%q state=%q", m.ID, env.Details, env.State)

	if !a.cfg.Get().Enabled {
		a.log.Trace("presence globally disabled; stored activity for replay")
		return
	}
	if err := a.discord.SetActivity(activity); err != nil {
		a.log.Err("SET_ACTIVITY", err)
	}
}

func (a *app) Enabled() bool           { return a.cfg.Get().Enabled }
func (a *app) Autostart() bool         { return a.cfg.Get().StartWithWindows }
func (a *app) AutoUpdate() bool        { return a.cfg.Get().AutoUpdate }
func (a *app) DiscordConnected() bool  { a.mu.RLock(); defer a.mu.RUnlock(); return a.discordOnline }
func (a *app) UpdateInfo() update.Info { return a.updater.Info() }
func (a *app) Version() string         { return a.version }
func (a *app) LogPath() string         { return a.log.Path() }

func (a *app) LastActivity() map[string]any {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.lastActivity
}

func (a *app) ActivePresence() string {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.activePresence
}

func (a *app) SetEnabled(v bool) error {
	a.log.Enter(v)
	defer a.log.Leave()
	if _, err := a.cfg.Update(func(c *config.Config) { c.Enabled = v }); err != nil {
		return err
	}
	a.refreshTray()
	if v {
		a.mu.RLock()
		last := a.lastActivity
		a.mu.RUnlock()
		if last != nil {
			a.log.Info("re-enabling presence, replaying last activity")
			if err := a.discord.SetActivity(last); err != nil {
				a.log.Err("replay on enable", err)
			}
		}
	} else {
		a.log.Info("clearing Discord presence on disable")
		if err := a.discord.SetActivity(nil); err != nil {
			a.log.Err("clear on disable", err)
		}
	}
	return nil
}

func (a *app) SetAutostart(v bool) error {
	a.log.Enter(v)
	defer a.log.Leave()
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	if err := win32.SetRunKey(runValueName, exe, v, a.log); err != nil {
		return err
	}
	_, err = a.cfg.Update(func(c *config.Config) { c.StartWithWindows = v })
	return err
}

func (a *app) SetAutoUpdate(v bool) error {
	a.log.Enter(v)
	defer a.log.Leave()
	_, err := a.cfg.Update(func(c *config.Config) { c.AutoUpdate = v })
	return err
}

func (a *app) CheckUpdate(apply bool) (update.Info, error) {
	a.log.Enter(apply)
	defer a.log.Leave()
	return a.updater.Check(a.ctx, apply)
}

func (a *app) Catalog(ctx context.Context) (*store.Catalog, error) {
	a.log.Enter()
	defer a.log.Leave()
	a.store.SetCatalogURL(a.cfg.Get().CatalogURL)
	return a.store.FetchCatalog(ctx)
}

/* ── presence store (PreMiD-style) ─────────────────────────────────────── */

func (a *app) Presences() []store.PresView { return a.xmgr.Views() }

func (a *app) ExtensionView() store.ExtensionInfo { return a.xmgr.ExtensionView() }

func (a *app) ExtensionRev() int { return a.xmgr.Rev() }

func (a *app) RegisterExtension(reg store.Registration) { a.xmgr.Register(reg) }

func (a *app) SetupExtension(ctx context.Context) (string, error) {
	a.log.Enter()
	defer a.log.Leave()
	a.store.SetCatalogURL(a.cfg.Get().CatalogURL)
	cat, err := a.store.FetchCatalog(ctx)
	if err != nil {
		return "", fmt.Errorf("load presence catalog: %w", err)
	}
	return a.xmgr.SetupExtension(ctx, cat)
}

func (a *app) OpenExtensionFolder() error {
	a.log.Enter()
	defer a.log.Leave()
	if !a.xmgr.ExtensionInstalled() {
		return errors.New("the browser extension is not set up yet")
	}
	return win32.OpenURL(a.xmgr.ExtensionFolder())
}

// browserLaunch describes one Chromium-family browser and the URL its
// CLI wants for the extensions page (Edge speaks edge:// natively).
type browserLaunch struct {
	exe  string // App Paths name / file name
	url  string
	args []string
}

// OpenChromeExtensions opens the browser's extensions page. A web page
// cannot navigate to chrome:// URLs and the OS has no protocol handler
// for them, so the dashboard asks the host to launch the browser
// executable directly (Chromium accepts chrome:// URLs on the command
// line). Chrome, Edge and Brave are tried, in that order.
func (a *app) OpenChromeExtensions() error {
	a.log.Enter()
	defer a.log.Leave()
	candidates := []browserLaunch{
		{exe: "chrome.exe", url: "chrome://extensions"},
		{exe: "msedge.exe", url: "edge://extensions"},
		{exe: "brave.exe", url: "chrome://extensions"},
	}
	var lastErr error
	for _, b := range candidates {
		path, ok := win32.AppPath(b.exe)
		if !ok {
			// App Paths misses some per-user installs; check the usual spots.
			path, ok = findBrowserFallback(b.exe)
			if !ok {
				continue
			}
		}
		a.log.Info("opening %s at %s", b.exe, b.url)
		if err := win32.OpenApp(path, b.url); err != nil {
			lastErr = err
			continue
		}
		return nil
	}
	if lastErr == nil {
		lastErr = errors.New("no Chromium browser (Chrome, Edge, Brave) found")
	}
	a.log.Err("open extensions page", lastErr)
	return lastErr
}

// findBrowserFallback looks for the browser executable in its default
// install locations when the App Paths registry key is missing.
func findBrowserFallback(exe string) (string, bool) {
	local := os.Getenv("LOCALAPPDATA")
	programFiles := os.Getenv("ProgramFiles")
	programFilesX86 := os.Getenv("ProgramFiles(x86)")
	var dirs []string
	switch exe {
	case "chrome.exe":
		dirs = []string{programFiles + `\Google\Chrome\Application`, programFilesX86 + `\Google\Chrome\Application`, local + `\Google\Chrome\Application`}
	case "msedge.exe":
		dirs = []string{programFilesX86 + `\Microsoft\Edge\Application`, programFiles + `\Microsoft\Edge\Application`}
	case "brave.exe":
		dirs = []string{programFiles + `\BraveSoftware\Brave-Browser\Application`, local + `\BraveSoftware\Brave-Browser\Application`}
	default:
		return "", false
	}
	for _, d := range dirs {
		if d == "" {
			continue
		}
		p := d + `\` + exe
		if _, err := os.Stat(p); err == nil {
			return p, true
		}
	}
	return "", false
}

func (a *app) InstallPresence(ctx context.Context, id string) (*store.Installed, error) {
	a.log.Enter(id)
	defer a.log.Leave()
	a.store.SetCatalogURL(a.cfg.Get().CatalogURL)
	cat, err := a.store.FetchCatalog(ctx)
	if err != nil {
		return nil, fmt.Errorf("load presence catalog: %w", err)
	}
	item, ok := cat.FindPresence(id)
	if !ok {
		return nil, fmt.Errorf("presence %q is not in the catalog", id)
	}
	return a.xmgr.InstallPresence(ctx, cat, item)
}

func (a *app) RemovePresence(id string) error {
	a.log.Enter(id)
	defer a.log.Leave()
	if err := a.xmgr.RemovePresence(id); err != nil {
		return err
	}
	// A removed presence can no longer drive the activity.
	a.mu.Lock()
	active := a.activePresence
	a.mu.Unlock()
	if active == id {
		a.clearDiscord("presence removed")
	}
	return nil
}

func (a *app) clearDiscord(reason string) {
	a.log.Info("clearing Discord presence (%s)", reason)
	a.mu.Lock()
	a.lastActivity = nil
	a.activePresence = ""
	a.mu.Unlock()
	if err := a.discord.SetActivity(nil); err != nil {
		a.log.Err("clear Discord activity", err)
	}
}

func (a *app) SetPresenceEnabled(id string, enabled bool) error {
	a.log.Enter(id, enabled)
	defer a.log.Leave()
	if !a.engine.IsEnabled(id) && enabled {
		// Ensure the presence exists before enabling.
		found := false
		for _, p := range a.engine.List() {
			if p.ID == id {
				found = true
				break
			}
		}
		if !found {
			return fmt.Errorf("unknown presence %q", id)
		}
	}
	_, err := a.cfg.Update(func(c *config.Config) {
		set := make(map[string]bool, len(c.DisabledPresences))
		for _, d := range c.DisabledPresences {
			set[d] = true
		}
		if enabled {
			delete(set, id)
		} else {
			set[id] = true
		}
		c.DisabledPresences = make([]string, 0, len(set))
		for k := range set {
			c.DisabledPresences = append(c.DisabledPresences, k)
		}
	})
	if err == nil {
		a.engine.SetDisabled(a.cfg.Get().DisabledPresences)
		// Rewrite the extension's index (only enabled presences stay
		// registered) and let it know something changed.
		a.xmgr.PresenceToggled()
		// Disabling the presence that is currently on Discord must also clear
		// it there — otherwise a stale activity would linger forever.
		if !enabled {
			a.mu.RLock()
			active := a.activePresence
			a.mu.RUnlock()
			if active == id {
				a.clearDiscord("presence disabled")
			}
		}
	}
	return err
}

func (a *app) OpenDashboard() {
	a.log.Enter()
	defer a.log.Leave()
	c := a.cfg.Get()
	_ = win32.OpenURL(fmt.Sprintf("http://127.0.0.1:%d/", c.BridgePort))
}

func (a *app) ViewLog() {
	a.log.Enter()
	defer a.log.Leave()
	a.log.Flush()
	_ = win32.OpenURL(a.log.Path())
}

func (a *app) Exit() {
	a.log.Enter()
	defer a.log.Leave()
	if a.tray != nil {
		a.tray.Stop()
	}
}
