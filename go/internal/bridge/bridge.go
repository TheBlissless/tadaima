// Package bridge hosts the local HTTP bridge on 127.0.0.1:3721 that browser
// extensions talk to, plus a small embedded dashboard/store UI.
package bridge

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"runtime"
	"strings"
	"time"

	"tadaima/internal/logx"
	"tadaima/internal/presence"
	"tadaima/internal/store"
	"tadaima/internal/update"
)

// App is the set of application operations exposed to the bridge and dashboard.
type App interface {
	OnActivity(presence.Envelope)
	Enabled() bool
	SetEnabled(bool) error
	Autostart() bool
	SetAutostart(bool) error
	AutoUpdate() bool
	SetAutoUpdate(bool) error
	DiscordConnected() bool
	LastActivity() map[string]any
	ActivePresence() string
	UpdateInfo() update.Info
	CheckUpdate(bool) (update.Info, error)
	Presences() []presence.View
	InstallPresence(context.Context, store.Item) error
	RemovePresence(string) error
	SetPresenceEnabled(string, bool) error
	Catalog(context.Context) (*store.Catalog, error)
	Extensions() []store.ExtView
	InstallStoreExtension(context.Context, string) (*store.Installed, error)
	RemoveExtension(string) error
	ExtensionSelf(string) store.SelfState
	RegisterExtension(store.Registration) store.SelfState
	OpenExtensionFolder(string) error
	Version() string
	LogPath() string
	OpenDashboard()
	ViewLog()
	Exit()
}

type Server struct {
	addr string
	app  App
	log  *logx.Logger
	http *http.Server
}

func New(addr string, app App, log *logx.Logger) *Server {
	log.Enter(addr)
	defer log.Leave()
	s := &Server{addr: addr, app: app, log: log}
	mux := http.NewServeMux()
	mux.HandleFunc("/activity", s.handleActivity)
	mux.HandleFunc("/status", s.handleStatus)
	mux.HandleFunc("/healthz", s.handleHealthz)
	mux.HandleFunc("/api/state", s.handleState)
	mux.HandleFunc("/api/toggle", s.handleToggle)
	mux.HandleFunc("/api/update", s.handleUpdate)
	mux.HandleFunc("/api/store/catalog", s.handleCatalog)
	mux.HandleFunc("/api/store/install", s.handleInstall)
	mux.HandleFunc("/api/store/extension/install", s.handleExtensionInstall)
	mux.HandleFunc("/api/extensions", s.handleExtensions)
	mux.HandleFunc("/api/extensions/remove", s.handleExtensionRemove)
	mux.HandleFunc("/api/extensions/toggle", s.handleExtensionToggle)
	mux.HandleFunc("/api/extensions/open", s.handleExtensionOpen)
	mux.HandleFunc("/api/extension/register", s.handleExtensionRegister)
	mux.HandleFunc("/api/extension/self", s.handleExtensionSelf)
	mux.HandleFunc("/api/presences/remove", s.handleRemove)
	mux.HandleFunc("/api/presences/toggle", s.handlePresenceToggle)
	mux.HandleFunc("/api/log", s.handleLog)
	mux.HandleFunc("/api/exit", s.handleExit)
	mux.HandleFunc("/api/stack", s.handleStack)
	mux.HandleFunc("/", s.handleRoot)
	s.http = &http.Server{Addr: addr, Handler: s.wrap(mux), ReadHeaderTimeout: 5 * time.Second}
	return s
}

func (s *Server) wrap(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.log.Trace("HTTP %s %s from=%s", r.Method, r.URL.String(), r.RemoteAddr)
		w.Header().Set("Access-Control-Allow-Origin", "*")
		w.Header().Set("Access-Control-Allow-Methods", "GET, POST, OPTIONS")
		w.Header().Set("Access-Control-Allow-Headers", "Content-Type, X-Tadaima-Plugin, X-Tadaima-Origin")
		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// Start binds the loopback listener; returns the bound address.
func (s *Server) Start() (string, error) {
	s.log.Enter()
	defer s.log.Leave()
	ln, err := net.Listen("tcp", s.addr)
	if err != nil {
		s.log.Err("listen "+s.addr, err)
		return "", err
	}
	addr := ln.Addr().String()
	s.log.Info("HTTP bridge listening on http://%s", addr)
	go func() {
		if err := s.http.Serve(ln); err != nil && err != http.ErrServerClosed {
			s.log.Err("HTTP bridge serve", err)
		}
	}()
	return addr, nil
}

func (s *Server) Shutdown() {
	s.log.Enter()
	defer s.log.Leave()
	_ = s.http.Close()
}

func (s *Server) handleActivity(w http.ResponseWriter, r *http.Request) {
	s.log.Enter(r.Method)
	defer s.log.Leave()
	if r.Method != http.MethodPost {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, 64<<10))
	_ = r.Body.Close()
	if err != nil {
		s.log.Err("read activity body", err)
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	s.log.Trace("POST /activity body=%s", body)
	var a presence.Activity
	if err := json.Unmarshal(body, &a); err != nil {
		s.log.Warn("invalid activity payload: %v", err)
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	env := presence.Envelope{
		Activity:     a,
		HeaderPlugin: firstHeader(r, "X-Tadaima-Plugin", "X-MRPC-Plugin"),
		HeaderOrigin: firstHeader(r, "X-Tadaima-Origin", "X-MRPC-Origin"),
	}
	s.app.OnActivity(env)
	resp := map[string]any{"ok": true, "disabled": !s.app.Enabled()}
	// Let the extension learn its store state (enable/disable/self-uninstall)
	// straight from every activity reply — no extra round-trip needed.
	if id := pluginHint(env.Plugin, env.HeaderPlugin); id != "" {
		resp["ext"] = s.app.ExtensionSelf(id)
	}
	writeJSON(w, http.StatusOK, resp)
}

// pluginHint returns the extension id an activity came from.
func pluginHint(values ...string) string {
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

func (s *Server) handleStatus(w http.ResponseWriter, r *http.Request) {
	s.log.Enter()
	defer s.log.Leave()
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":               true,
		"version":          s.app.Version(),
		"enabled":          s.app.Enabled(),
		"discord_connected": s.app.DiscordConnected(),
		"active_presence":  s.app.ActivePresence(),
		"activity":         s.app.LastActivity(),
		"autostart":        s.app.Autostart(),
		"auto_update":      s.app.AutoUpdate(),
		"update":           s.app.UpdateInfo(),
		"presences":        s.app.Presences(),
		"extensions":       s.app.Extensions(),
		"log_path":         s.app.LogPath(),
	})
}

func (s *Server) handleState(w http.ResponseWriter, r *http.Request) {
	s.handleStatus(w, r)
}

func (s *Server) handleHealthz(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "version": s.app.Version()})
}

func (s *Server) handleToggle(w http.ResponseWriter, r *http.Request) {
	s.log.Enter()
	defer s.log.Leave()
	var req struct {
		Key   string `json:"key"`
		Value *bool  `json:"value"`
	}
	if !decode(r, &req) || req.Value == nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false})
		return
	}
	var err error
	switch req.Key {
	case "enabled":
		err = s.app.SetEnabled(*req.Value)
	case "autostart":
		err = s.app.SetAutostart(*req.Value)
	case "auto_update":
		err = s.app.SetAutoUpdate(*req.Value)
	default:
		err = fmt.Errorf("unknown toggle %q", req.Key)
	}
	writeResult(w, err, s.app)
}

func (s *Server) handleUpdate(w http.ResponseWriter, r *http.Request) {
	s.log.Enter()
	defer s.log.Leave()
	var req struct {
		Apply bool `json:"apply"`
	}
	_ = decode(r, &req)
	info, err := s.app.CheckUpdate(req.Apply)
	if err != nil {
		s.log.Warn("manual update check: %v", err)
	}
	if req.Apply {
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "update": info, "note": "installation scheduled"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": err == nil, "update": info})
}

func (s *Server) handleCatalog(w http.ResponseWriter, r *http.Request) {
	s.log.Enter()
	defer s.log.Leave()
	cat, err := s.app.Catalog(r.Context())
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "catalog": cat})
}

func (s *Server) handleInstall(w http.ResponseWriter, r *http.Request) {
	s.log.Enter()
	defer s.log.Leave()
	var item store.Item
	if !decode(r, &item) {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false})
		return
	}
	err := s.app.InstallPresence(r.Context(), item)
	writeResult(w, err, s.app)
}

func (s *Server) handleRemove(w http.ResponseWriter, r *http.Request) {
	s.log.Enter()
	defer s.log.Leave()
	var req struct {
		ID string `json:"id"`
	}
	if !decode(r, &req) || req.ID == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false})
		return
	}
	err := s.app.RemovePresence(req.ID)
	writeResult(w, err, s.app)
}

func (s *Server) handlePresenceToggle(w http.ResponseWriter, r *http.Request) {
	s.log.Enter()
	defer s.log.Leave()
	var req struct {
		ID      string `json:"id"`
		Enabled *bool  `json:"enabled"`
	}
	if !decode(r, &req) || req.ID == "" || req.Enabled == nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false})
		return
	}
	err := s.app.SetPresenceEnabled(req.ID, *req.Enabled)
	writeResult(w, err, s.app)
}

// handleExtensions lists installed extensions/presences for the dashboard.
func (s *Server) handleExtensions(w http.ResponseWriter, r *http.Request) {
	s.log.Enter()
	defer s.log.Leave()
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "extensions": s.app.Extensions()})
}

// handleExtensionInstall downloads a store-catalog extension by id.
func (s *Server) handleExtensionInstall(w http.ResponseWriter, r *http.Request) {
	s.log.Enter()
	defer s.log.Leave()
	var req struct {
		ID string `json:"id"`
	}
	if !decode(r, &req) || req.ID == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "missing id"})
		return
	}
	inst, err := s.app.InstallStoreExtension(r.Context(), req.ID)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "extension": inst})
}

// handleExtensionRemove deletes an installed extension (folder + presence +
// tombstone for browser self-uninstall).
func (s *Server) handleExtensionRemove(w http.ResponseWriter, r *http.Request) {
	s.log.Enter()
	defer s.log.Leave()
	var req struct {
		ID string `json:"id"`
	}
	if !decode(r, &req) || req.ID == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "missing id"})
		return
	}
	if err := s.app.RemoveExtension(req.ID); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "extensions": s.app.Extensions()})
}

// handleExtensionToggle maps the dashboard toggle to the presence enable
// state (the host ignores activities of disabled presences either way).
func (s *Server) handleExtensionToggle(w http.ResponseWriter, r *http.Request) {
	s.log.Enter()
	defer s.log.Leave()
	var req struct {
		ID      string `json:"id"`
		Enabled *bool  `json:"enabled"`
	}
	if !decode(r, &req) || req.ID == "" || req.Enabled == nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "missing id or enabled"})
		return
	}
	if err := s.app.SetPresenceEnabled(req.ID, *req.Enabled); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "extensions": s.app.Extensions()})
}

// handleExtensionOpen opens the extension's local folder (Explorer) so the
// user can point chrome://extensions' "Load unpacked" at it.
func (s *Server) handleExtensionOpen(w http.ResponseWriter, r *http.Request) {
	s.log.Enter()
	defer s.log.Leave()
	var req struct {
		ID string `json:"id"`
	}
	if !decode(r, &req) || req.ID == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "missing id"})
		return
	}
	if err := s.app.OpenExtensionFolder(req.ID); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// handleExtensionRegister receives "I am loaded in the browser" heartbeats
// from extension background workers and answers with their store state.
func (s *Server) handleExtensionRegister(w http.ResponseWriter, r *http.Request) {
	var reg store.Registration
	if !decode(r, &reg) || reg.ID == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "missing id"})
		return
	}
	s.log.Trace("extension register: %s (%s)", reg.ID, reg.ExtensionID)
	self := s.app.RegisterExtension(reg)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "self": self})
}

// handleExtensionSelf answers a single extension's store state.
func (s *Server) handleExtensionSelf(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(r.URL.Query().Get("id"))
	if id == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "missing id"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "self": s.app.ExtensionSelf(id)})
}

func (s *Server) handleLog(w http.ResponseWriter, r *http.Request) {
	s.log.Enter()
	defer s.log.Leave()
	s.app.ViewLog()
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleExit(w http.ResponseWriter, r *http.Request) {
	s.log.Enter()
	defer s.log.Leave()
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	go s.app.Exit()
}

func (s *Server) handleStack(w http.ResponseWriter, r *http.Request) {
	s.log.Enter()
	defer s.log.Leave()
	buf := make([]byte, 128<<10)
	n := runtime.Stack(buf, true)
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	_, _ = w.Write(buf[:n])
}

func (s *Server) handleRoot(w http.ResponseWriter, r *http.Request) {
	s.log.Enter(r.URL.Path)
	defer s.log.Leave()
	if r.URL.Path != "/" {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = w.Write([]byte(dashboardHTML))
}

func decode(r *http.Request, dst any) bool {
	body, err := io.ReadAll(io.LimitReader(r.Body, 64<<10))
	_ = r.Body.Close()
	if err != nil {
		return false
	}
	return json.Unmarshal(body, dst) == nil
}

// firstHeader returns the first non-empty value among the named headers;
// extensions may use either the X-Tadaima-* names or the legacy X-MRPC-* ones.
func firstHeader(r *http.Request, names ...string) string {
	for _, n := range names {
		if v := strings.TrimSpace(r.Header.Get(n)); v != "" {
			return v
		}
	}
	return ""
}

func writeResult(w http.ResponseWriter, err error, app App) {
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok": true, "enabled": app.Enabled(), "presences": app.Presences(),
	})
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(code)
	data, _ := json.Marshal(v)
	_, _ = w.Write(data)
}
