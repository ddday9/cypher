package gui

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/subtle"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"time"

	"github.com/ddday9/cypher/internal/config"
	"github.com/ddday9/cypher/internal/engine"
	"github.com/ddday9/cypher/internal/geo"
	"github.com/ddday9/cypher/internal/links"
	"github.com/ddday9/cypher/internal/procinfo"
)

//go:embed web
var webFS embed.FS

// Server is the local API and web UI, bound to 127.0.0.1 only.
type Server struct {
	app     *App
	version string
	token   string
	ln      net.Listener
	srv     *http.Server
	// inProcess: requests come through Call only (Android), never from
	// the network, so the token and Host checks do not apply.
	inProcess bool

	// OnShow is called when another instance asks this one to show its window.
	OnShow func()
	// OnQuit is called when the UI asks the application to exit.
	OnQuit func()
}

// NewServer listens on a random local port.
func NewServer(app *App, version string) (*Server, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	var t [16]byte
	rand.Read(t[:])
	s := &Server{app: app, version: version, token: hex.EncodeToString(t[:]), ln: ln}
	s.srv = &http.Server{Handler: s.routes(), ReadHeaderTimeout: 10 * time.Second}
	go s.srv.Serve(ln)
	return s, nil
}

// NewInProcessServer serves the API without a network listener (Android:
// the app's WebView calls Call through a JavaScript bridge, so no local
// port exists that other apps could find).
func NewInProcessServer(app *App, version string) *Server {
	s := &Server{app: app, version: version, inProcess: true}
	s.srv = &http.Server{Handler: s.routes()}
	return s
}

// Call runs one API request in process and returns the status and body.
func (s *Server) Call(method, path string, body []byte) (int, []byte) {
	req := httptest.NewRequest(method, path, bytes.NewReader(body))
	if len(body) > 0 {
		req.Header.Set("Content-Type", "application/json")
	}
	rec := httptest.NewRecorder()
	s.srv.Handler.ServeHTTP(rec, req)
	return rec.Code, rec.Body.Bytes()
}

// Asset returns an embedded UI file ("" if missing).
func Asset(path string) []byte {
	path = strings.TrimPrefix(path, "/")
	if path == "" {
		path = "index.html"
	}
	b, err := webFS.ReadFile("web/" + path)
	if err != nil {
		return nil
	}
	return b
}

// URL opens the UI; the token travels in the fragment, never in requests.
func (s *Server) URL() string { return "http://" + s.ln.Addr().String() + "/#" + s.token }

// Addr and Token let a second instance reach this one.
func (s *Server) Addr() string  { return s.ln.Addr().String() }
func (s *Server) Token() string { return s.token }

func (s *Server) Close() { s.srv.Close() }

func (s *Server) routes() http.Handler {
	mux := http.NewServeMux()
	sub, _ := fs.Sub(webFS, "web")
	mux.Handle("GET /", http.FileServer(http.FS(sub)))

	api := map[string]http.HandlerFunc{
		"GET /api/info":                  s.info,
		"GET /api/state":                 s.state,
		"POST /api/connect":              s.connect,
		"POST /api/disconnect":           s.disconnect,
		"POST /api/import":               s.importLinks,
		"POST /api/select":               s.selectProfile,
		"POST /api/profile/delete":       s.deleteProfile,
		"POST /api/profile/share":        s.shareProfile,
		"POST /api/subscription/refresh": s.refreshSub,
		"POST /api/subscription/delete":  s.deleteSub,
		"POST /api/ping":                 s.ping,
		"POST /api/settings":             s.saveSettings,
		"POST /api/geo/update":           s.updateGeo,
		"GET /api/geo/categories":        s.geoCategories,
		"GET /api/processes":             s.processes,
		"GET /api/logs":                  s.logs,
		"POST /api/elevate":              s.elevate,
		"POST /api/show":                 s.show,
		"POST /api/quit":                 s.quit,
	}
	for pattern, h := range api {
		mux.Handle(pattern, s.guard(h))
	}
	return mux
}

// guard rejects requests without the token or with a foreign Host header
// (DNS rebinding). The token is sent in a custom header, which a web page
// from another origin cannot add without a CORS preflight we never allow.
func (s *Server) guard(h http.HandlerFunc) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if s.inProcess {
			h(w, r)
			return
		}
		if r.Host != s.ln.Addr().String() {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		if subtle.ConstantTimeCompare([]byte(r.Header.Get("X-Cypher-Token")), []byte(s.token)) != 1 {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		h(w, r)
	})
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, err error) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusBadRequest)
	json.NewEncoder(w).Encode(map[string]string{"error": err.Error(), "code": errCode(err)})
}

// errCode marks errors the interface treats in its own way.
func errCode(err error) string {
	switch {
	case errors.Is(err, ErrNeedElevation):
		return "need_elevation"
	case errors.Is(err, context.Canceled):
		return "canceled" // replaced by a newer action of the user
	}
	return ""
}

func readJSON(r *http.Request, v any) error {
	return json.NewDecoder(http.MaxBytesReader(nil, r.Body, 1<<20)).Decode(v)
}

func (s *Server) info(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, s.app.Info(s.version))
}

// UIState is what the interface polls every second.
type UIState struct {
	engine.State
	ErrorCode string `json:"errorCode,omitempty"`
	// ServerProblem: connected, but the server is "unreachable" or does not
	// accept the key ("rejected").
	ServerProblem string `json:"serverProblem,omitempty"`

	Busy     string         `json:"busy,omitempty"`
	ActiveID string         `json:"activeId,omitempty"`
	Mode     string         `json:"mode,omitempty"`
	Pings    map[string]int `json:"pings"`
	Data     State          `json:"data"`
	HaveGeo  bool           `json:"haveGeo"`
}

func (s *Server) state(w http.ResponseWriter, r *http.Request) {
	a := s.app
	a.mu.Lock()
	st := UIState{Busy: a.busy, ActiveID: a.activeID, Mode: a.mode, Pings: map[string]int{}}
	for k, v := range a.pings {
		st.Pings[k] = v
	}
	connErr := a.connErr
	a.mu.Unlock()
	st.State = a.engine.State()
	st.ServerProblem = serverProblem(st.ServerErr)
	st.Error = "" // the app's own error is worded for people
	if connErr != nil {
		st.Error, st.ErrorCode = connErr.Error(), errCode(connErr)
	}
	if st.Status != engine.StatusConnected {
		st.ActiveID, st.Mode = "", ""
	}
	if st.Busy != "" && st.Status == engine.StatusStopped {
		st.Status = engine.StatusConnecting
	}
	st.Data = a.store.Get()
	st.HaveGeo = a.haveGeo()
	writeJSON(w, st)
}

func (s *Server) connect(w http.ResponseWriter, r *http.Request) {
	// Not r.Context(): closing the window must not stop the connection.
	if err := s.app.Connect(context.Background()); err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, map[string]bool{"ok": true})
}

func (s *Server) disconnect(w http.ResponseWriter, r *http.Request) {
	s.app.Disconnect()
	writeJSON(w, map[string]bool{"ok": true})
}

func (s *Server) importLinks(w http.ResponseWriter, r *http.Request) {
	var req struct{ Text string }
	if err := readJSON(r, &req); err != nil {
		writeErr(w, err)
		return
	}
	n, err := s.app.Import(r.Context(), req.Text)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, map[string]int{"added": n})
}

func (s *Server) selectProfile(w http.ResponseWriter, r *http.Request) {
	var req struct{ ID string }
	if err := readJSON(r, &req); err != nil {
		writeErr(w, err)
		return
	}
	err := s.app.store.Update(func(st *State) error {
		for _, p := range st.Profiles {
			if p.ID == req.ID {
				st.Selected = req.ID
				return nil
			}
		}
		return errors.New("сервер не найден")
	})
	if err != nil {
		writeErr(w, err)
		return
	}
	// Switching servers while connected reconnects to the new one.
	if err := s.app.Reconnect(context.Background()); err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, map[string]bool{"ok": true})
}

func (s *Server) deleteProfile(w http.ResponseWriter, r *http.Request) {
	var req struct{ ID string }
	if err := readJSON(r, &req); err != nil {
		writeErr(w, err)
		return
	}
	s.app.store.Update(func(st *State) error {
		kept := st.Profiles[:0]
		for _, p := range st.Profiles {
			if p.ID != req.ID {
				kept = append(kept, p)
			}
		}
		st.Profiles = kept
		return nil
	})
	if err := s.app.followSelection(context.Background()); err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, map[string]bool{"ok": true})
}

func (s *Server) shareProfile(w http.ResponseWriter, r *http.Request) {
	var req struct{ ID string }
	if err := readJSON(r, &req); err != nil {
		writeErr(w, err)
		return
	}
	for _, p := range s.app.store.Get().Profiles {
		if p.ID == req.ID {
			writeJSON(w, map[string]string{"link": links.Format(p.Link)})
			return
		}
	}
	writeErr(w, errors.New("сервер не найден"))
}

func (s *Server) refreshSub(w http.ResponseWriter, r *http.Request) {
	var req struct{ ID string }
	if err := readJSON(r, &req); err != nil {
		writeErr(w, err)
		return
	}
	ids := []string{req.ID}
	if req.ID == "" {
		ids = nil
		for _, sub := range s.app.store.Get().Subscriptions {
			ids = append(ids, sub.ID)
		}
	}
	total := 0
	var lastErr error
	for _, id := range ids {
		n, err := s.app.RefreshSubscription(r.Context(), id)
		total += n
		if err != nil {
			lastErr = err
		}
	}
	if lastErr != nil && total == 0 {
		writeErr(w, lastErr)
		return
	}
	writeJSON(w, map[string]int{"profiles": total})
}

func (s *Server) deleteSub(w http.ResponseWriter, r *http.Request) {
	var req struct{ ID string }
	if err := readJSON(r, &req); err != nil {
		writeErr(w, err)
		return
	}
	s.app.store.Update(func(st *State) error {
		subs := st.Subscriptions[:0]
		for _, sub := range st.Subscriptions {
			if sub.ID != req.ID {
				subs = append(subs, sub)
			}
		}
		st.Subscriptions = subs
		kept := st.Profiles[:0]
		for _, p := range st.Profiles {
			if p.SubID != req.ID {
				kept = append(kept, p)
			}
		}
		st.Profiles = kept
		return nil
	})
	if err := s.app.followSelection(context.Background()); err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, map[string]bool{"ok": true})
}

func (s *Server) ping(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, s.app.PingAll(r.Context()))
}

func (s *Server) saveSettings(w http.ResponseWriter, r *http.Request) {
	var fields map[string]json.RawMessage
	if err := readJSON(r, &fields); err != nil {
		writeErr(w, err)
		return
	}
	prev, in, err := s.app.changeSettings(fields)
	if err != nil {
		writeErr(w, err)
		return
	}
	if prev.Autostart != in.Autostart {
		if err := setAutostart(in.Autostart); err != nil {
			slog.Warn("autostart", "err", err)
		}
	}
	if prev.LogLevel != in.LogLevel {
		s.app.setLogLevel(in.LogLevel)
	}
	if (prev.GeositeURL != in.GeositeURL || prev.GeoipURL != in.GeoipURL) && s.app.haveGeo() {
		// New source: fetch now; a running client applies the files itself.
		go func() {
			if err := s.app.UpdateGeo(context.Background()); err != nil {
				slog.Warn("geo update after source change", "err", err)
			}
		}()
	}
	reconnected, err := s.app.reconnect(context.Background())
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, map[string]bool{"ok": true, "reconnected": reconnected})
}

// changeSettings checks and stores the given settings; those left out keep
// their value. Changes are applied one after another: checking the rules
// takes about a second, and with two quick clicks the first one, finishing
// last, used to undo the second.
func (a *App) changeSettings(fields map[string]json.RawMessage) (prev, in Settings, err error) {
	a.settingsMu.Lock()
	defer a.settingsMu.Unlock()
	in = a.Settings()
	// New rules replace the old ones instead of being merged into them.
	if _, ok := fields["userRules"]; ok {
		in.UserRules = nil
	}
	if _, ok := fields["customRules"]; ok {
		in.CustomRules = nil
	}
	raw, err := json.Marshal(fields)
	if err != nil {
		return prev, in, err
	}
	if err := json.Unmarshal(raw, &in); err != nil {
		return prev, in, err
	}
	if in.Mode != "proxy" && in.Mode != "tun" {
		return prev, in, errors.New("неизвестный режим")
	}
	if in.SocksPort < 1 || in.SocksPort > 65535 || in.HTTPPort < 1 || in.HTTPPort > 65535 || in.SocksPort == in.HTTPPort {
		return prev, in, errors.New("порты SOCKS5 и HTTP должны быть разными, от 1 до 65535")
	}
	rules, _, err := routingRules(in)
	if err != nil {
		return prev, in, err
	}
	if err := a.compileRules(rules); err != nil {
		return prev, in, err
	}
	if err := validateRules(config.RoutingConfig{Rules: in.CustomRules}); err != nil {
		return prev, in, err
	}
	if in.AppScope != "" && in.AppScope != "selected" {
		return prev, in, errors.New("неизвестный режим приложений")
	}
	if IsMobile() && (in.ProxyPort < 1024 || in.ProxyPort > 65535) {
		return prev, in, errors.New("порт прокси должен быть от 1024 до 65535")
	}
	switch in.Fingerprint {
	case "", "link", "firefox", "chrome", "safari", "edge", "ios", "android", "random":
	default:
		return prev, in, errors.New("неизвестный отпечаток TLS")
	}
	switch in.AntiFreeze {
	case "", "auto", "on", "off":
	default:
		return prev, in, errors.New("защита от заморозки: auto, on или off")
	}
	switch in.DefaultAction {
	case "", "proxy", "direct":
	default:
		return prev, in, errors.New("действие по умолчанию: proxy или direct")
	}
	if in.GeoSource != "custom" {
		for _, p := range geo.Presets {
			if p.ID != in.GeoSource {
				continue
			}
			in.GeositeURL, in.GeoipURL = p.Geosite, p.Geoip
			if p.NoRuBlocked && in.Routing == "blocked" {
				return prev, in, fmt.Errorf("в базах %s нет списка заблокированного в России, поэтому «Только заблокированное» с ними не работает. Выберите источник runetfreedom или другой набор правил", p.Name)
			}
		}
	}
	for _, u := range []string{in.GeositeURL, in.GeoipURL} {
		if !strings.HasPrefix(u, "https://") && !strings.HasPrefix(u, "http://") {
			return prev, in, errors.New("ссылки на geosite и geoip должны начинаться с https://")
		}
	}
	in.fixGeoSource()
	if in.GeoInterval < 0 || in.GeoInterval > 24*30 {
		return prev, in, errors.New("период обновления баз: от 1 часа до 30 дней")
	}
	err = a.store.Update(func(st *State) error {
		prev = st.Settings
		in.GeoUpdated = st.Settings.GeoUpdated
		st.Settings = in
		return nil
	})
	return prev, in, err
}

func (s *Server) updateGeo(w http.ResponseWriter, r *http.Request) {
	if err := s.app.UpdateGeo(r.Context()); err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, map[string]bool{"ok": true})
}

func (s *Server) geoCategories(w http.ResponseWriter, r *http.Request) {
	site, ip := s.app.GeoCategories()
	if site == nil {
		site = []string{}
	}
	if ip == nil {
		ip = []string{}
	}
	writeJSON(w, map[string][]string{"geosite": site, "geoip": ip})
}

func (s *Server) processes(w http.ResponseWriter, r *http.Request) {
	if m := getMobile(); m != nil {
		writeJSON(w, mobileApps(m))
		return
	}
	ps, err := procinfo.List()
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, ps)
}

func (s *Server) logs(w http.ResponseWriter, r *http.Request) {
	from, _ := strconv.ParseInt(r.URL.Query().Get("from"), 10, 64)
	lines, next := s.app.Logs.Since(from)
	writeJSON(w, map[string]any{"lines": lines, "next": next})
}

func (s *Server) elevate(w http.ResponseWriter, r *http.Request) {
	if err := RelaunchElevated("--connect"); err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, map[string]bool{"ok": true})
	if s.OnQuit != nil {
		go func() { time.Sleep(300 * time.Millisecond); s.OnQuit() }()
	}
}

func (s *Server) show(w http.ResponseWriter, r *http.Request) {
	if s.OnShow != nil {
		s.OnShow()
	}
	writeJSON(w, map[string]bool{"ok": true})
}

func (s *Server) quit(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, map[string]bool{"ok": true})
	if s.OnQuit != nil {
		go s.OnQuit()
	}
}
