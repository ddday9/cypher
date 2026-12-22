package gui

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/ddday9/cypher/internal/client"
	"github.com/ddday9/cypher/internal/config"
	"github.com/ddday9/cypher/internal/engine"
	"github.com/ddday9/cypher/internal/geo"
	"github.com/ddday9/cypher/internal/links"
	"github.com/ddday9/cypher/internal/netx"
	"github.com/ddday9/cypher/internal/router"
	"github.com/ddday9/cypher/internal/sysproxy"
)

// ErrNeedElevation means TUN mode needs administrator rights.
var ErrNeedElevation = errors.New("режиму «Весь трафик» нужны права администратора")

var errNoServer = errors.New("сначала добавьте сервер: вставьте ссылку cypher:// или адрес подписки на вкладке «Серверы»")

// App is the desktop client backend.
type App struct {
	dir    string
	store  *Store
	engine *engine.Engine
	Logs   *engine.LogBuffer
	http   *http.Client

	mu        sync.Mutex
	busy      string
	proxySave *sysproxy.Saved
	geoSem    chan struct{}  // one geo download at a time
	pings     map[string]int // profile ID → ms (-1 = failed)

	// connMu is held while the client is being started or stopped. A newer
	// Connect or Disconnect cancels the one in progress (see begin), so two
	// quick clicks end with what was asked last. The rest is guarded by mu.
	connMu   sync.Mutex
	op       int                // number of the latest Connect or Disconnect
	opCancel context.CancelFunc // stops that operation
	inOp     bool               // it has not finished yet
	wanted   bool               // the user wants to be connected
	running  string             // what the running client was built from (configKey)
	connErr  error              // why the last connection failed or ended

	settingsMu sync.Mutex // one change of the settings at a time

	catMu          sync.Mutex // geo categories for the rule editor
	catSite, catIP catCache
	activeID       string
	mode           string
}

// NewApp opens the state in dir and prepares logging.
func NewApp(dir string, logOut io.Writer) (*App, error) {
	store, err := OpenStore(dir)
	if err != nil {
		return nil, err
	}
	a := &App{
		dir: dir, store: store, engine: engine.New(),
		Logs:  engine.NewLogBuffer(2000, logOut),
		http:  &http.Client{Timeout: 5 * time.Minute},
		pings: map[string]int{}, geoSem: make(chan struct{}, 1),
	}
	a.engine.OnExit = a.clientExited
	if IsMobile() {
		if err := store.Update(func(st *State) error { ensureMobileDefaults(st); return nil }); err != nil {
			return nil, err
		}
	}
	a.setLogLevel(store.Get().Settings.LogLevel)
	a.recoverSystemProxy()
	return a, nil
}

func (a *App) setLogLevel(level string) {
	l := slog.LevelInfo
	switch level {
	case "debug":
		l = slog.LevelDebug
	case "warn":
		l = slog.LevelWarn
	case "error":
		l = slog.LevelError
	}
	slog.SetDefault(slog.New(slog.NewTextHandler(a.Logs, &slog.HandlerOptions{Level: l})))
}

// Background starts periodic jobs (geo updates, an initial ping).
func (a *App) Background(ctx context.Context) {
	go a.geoLoop(ctx)
	go a.PingAll(ctx)
}

func (a *App) setBusy(s string) {
	a.mu.Lock()
	a.busy = s
	a.mu.Unlock()
}

// --- system proxy, with recovery after a crash ---------------------------

func (a *App) proxyMarker() string { return filepath.Join(a.dir, "sysproxy.json") }

func (a *App) enableSystemProxy(addr string) error {
	prev, err := sysproxy.Enable(addr)
	if err != nil {
		return err
	}
	b, _ := json.Marshal(prev)
	os.WriteFile(a.proxyMarker(), b, 0o600)
	a.mu.Lock()
	a.proxySave = prev
	a.mu.Unlock()
	return nil
}

func (a *App) restoreSystemProxy() {
	a.mu.Lock()
	prev := a.proxySave
	a.proxySave = nil
	a.mu.Unlock()
	if prev == nil {
		return
	}
	if err := sysproxy.Restore(prev); err != nil {
		slog.Warn("restore system proxy", "err", err)
	}
	os.Remove(a.proxyMarker())
}

// recoverSystemProxy restores the proxy setting if the previous run did not
// exit cleanly (otherwise the browser would point at a dead port).
func (a *App) recoverSystemProxy() {
	b, err := os.ReadFile(a.proxyMarker())
	if err != nil {
		return
	}
	var prev sysproxy.Saved
	if json.Unmarshal(b, &prev) == nil {
		sysproxy.Restore(&prev)
		slog.Info("system proxy restored after an unclean exit")
	}
	os.Remove(a.proxyMarker())
}

// --- connect ---------------------------------------------------------------

func (a *App) selected(st State) (Profile, error) {
	for _, p := range st.Profiles {
		if p.ID == st.Selected {
			return p, nil
		}
	}
	if len(st.Profiles) > 0 {
		return st.Profiles[0], nil
	}
	return Profile{}, errNoServer
}

// BuildConfig turns a profile and settings into a client configuration.
func (a *App) BuildConfig(p Profile, s Settings) *config.Config {
	// Firefox unless the user picked another fingerprint in the settings;
	// a fingerprint from the server link is used only with "link".
	fp := "firefox"
	switch s.Fingerprint {
	case "":
	case "link":
		if p.Fingerprint != "" {
			fp = p.Fingerprint
		}
	default:
		fp = s.Fingerprint
	}
	antiFreeze := p.AntiFreeze
	if s.AntiFreeze != "" {
		antiFreeze = s.AntiFreeze
	}
	cfg := &config.Config{Dir: a.dir}
	cfg.Log.Level = s.LogLevel
	socks := config.InboundConfig{Tag: "socks", Type: "socks", Listen: "127.0.0.1:" + strconv.Itoa(s.SocksPort)}
	if s.Mode == "tun" {
		cfg.Inbounds = []config.InboundConfig{{Tag: "tun", Type: "tun", Name: "cypher"}, socks}
	} else {
		cfg.Inbounds = []config.InboundConfig{socks,
			{Tag: "http", Type: "http", Listen: "127.0.0.1:" + strconv.Itoa(s.HTTPPort)}}
	}
	cfg.Outbounds = []config.OutboundConfig{
		{Tag: "proxy", Type: "cypher", Server: p.Server, ServerName: p.ServerName, Key: p.Key,
			Fingerprint: fp, Connections: p.Connections, AntiFreeze: antiFreeze, AntiFreezeRate: s.AntiFreezeRate,
			SingleConnection: p.Single || s.Single,
			ExitKey:          p.ExitKey, ExitPublicKey: p.ExitPublicKey, HideDestinations: p.Hide},
		{Tag: "direct", Type: "direct"},
		{Tag: "block", Type: "block"},
	}
	rules, def, err := routingRules(s)
	if err != nil {
		// Validated on save; an invalid stored rule set falls back to the preset.
		slog.Warn("user rules ignored", "err", err)
		s.UserRules = nil
		rules, def, _ = routingRules(s)
	}
	cfg.Routing = config.RoutingConfig{
		Geosite: a.geoPath(geositeFile), Geoip: a.geoPath(geoipFile),
		Rules: rules, Default: def,
	}
	return cfg
}

func needsGeo(rules []config.RuleConfig) bool {
	for _, r := range rules {
		for _, d := range r.Domain {
			if strings.HasPrefix(d, "geosite:") {
				return true
			}
		}
		for _, ip := range r.IP {
			if strings.HasPrefix(ip, "geoip:") {
				return true
			}
		}
	}
	return false
}

// begin registers a new Connect or Disconnect: it cancels the one in
// progress and waits for it to finish. ctx is cancelled when an even newer
// operation begins; current reports whether that has not happened yet.
func (a *App) begin(ctx context.Context, wanted bool) (opCtx context.Context, current func() bool, end func()) {
	opCtx, cancel := context.WithCancel(ctx)
	a.mu.Lock()
	if a.opCancel != nil {
		a.opCancel()
	}
	a.op++
	op := a.op
	a.opCancel, a.inOp, a.wanted = cancel, true, wanted
	a.mu.Unlock()
	a.connMu.Lock()
	current = func() bool {
		a.mu.Lock()
		defer a.mu.Unlock()
		return a.op == op
	}
	end = func() {
		a.mu.Lock()
		if a.op == op {
			a.inOp = false
		}
		a.mu.Unlock()
		a.connMu.Unlock()
		cancel()
	}
	return opCtx, current, end
}

// Connect starts the client with the selected profile, replacing a running
// one. It returns context.Canceled if a newer Connect or Disconnect took over.
func (a *App) Connect(ctx context.Context) error {
	ctx, current, end := a.begin(ctx, true)
	defer end()
	if !current() {
		return context.Canceled
	}
	a.setConnErr(nil)
	err := a.connect(ctx)
	if !current() {
		return context.Canceled // the newer operation is waiting for connMu
	}
	if err != nil {
		connected := a.Connected()
		a.mu.Lock()
		a.wanted = connected // e.g. no rights for TUN: the proxy still runs
		if !connected {
			a.activeID, a.running = "", ""
		}
		if ctx.Err() == nil {
			a.connErr = err
		}
		a.mu.Unlock()
	}
	return err
}

func (a *App) setConnErr(err error) {
	a.mu.Lock()
	a.connErr = err
	a.mu.Unlock()
}

// LastError is why the last connection failed or ended; nil after a
// successful Connect or a Disconnect.
func (a *App) LastError() error {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.connErr
}

// AutoConnect connects at startup. The network is often not up yet right
// after login, so it retries for about a minute, unless the user does
// something in the meantime.
func (a *App) AutoConnect(ctx context.Context) {
	for wait := 3 * time.Second; ; wait *= 2 {
		err := a.Connect(ctx)
		if err == nil || errors.Is(err, context.Canceled) {
			return
		}
		slog.Error("auto-connect", "err", err)
		if errors.Is(err, ErrNeedElevation) || errors.Is(err, errNoServer) || wait > 30*time.Second {
			return
		}
		a.mu.Lock()
		op := a.op
		a.mu.Unlock()
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
		a.mu.Lock()
		same := a.op == op
		a.mu.Unlock()
		if !same {
			return
		}
	}
}

// clientExited cleans up after the client stopped on its own: otherwise the
// browser would keep using a proxy that is gone.
func (a *App) clientExited(err error) {
	a.connMu.Lock()
	defer a.connMu.Unlock()
	if a.engine.State().Status != engine.StatusStopped {
		return // connected again already
	}
	a.restoreSystemProxy()
	if m := getMobile(); m != nil {
		m.CloseTUN()
		m.KeepAlive(false)
	}
	a.mu.Lock()
	a.activeID, a.running, a.wanted = "", "", false
	a.connErr = humanError(err)
	a.mu.Unlock()
}

// configKey identifies everything a running client was built from. Saving
// settings that do not change it needs no reconnect.
func (a *App) configKey(p Profile, s Settings) string {
	cfg := a.BuildConfig(p, s)
	cfg.Log.Level = "" // applied at once by setLogLevel
	key := struct {
		Config      *config.Config
		SystemProxy bool
		VPN         *VPNSettings
		Proxy       string
	}{Config: cfg, SystemProxy: s.SystemProxy}
	if IsMobile() {
		v := mobileVPN(s)
		key.VPN, key.Proxy = &v, fmt.Sprint(s.ProxyPort, s.ProxyUser, s.ProxyPass)
	}
	b, _ := json.Marshal(key)
	return string(b)
}

func (a *App) connect(ctx context.Context) error {
	st := a.store.Get()
	p, err := a.selected(st)
	if err != nil {
		return err
	}
	s := st.Settings
	if s.Mode == "tun" && !isElevated() && !IsMobile() {
		return ErrNeedElevation
	}
	cfg := a.BuildConfig(p, s)
	key := a.configKey(p, s)
	if needsGeo(cfg.Routing.Rules) && !a.haveGeo() {
		a.setBusy("Загружаю базы geosite и geoip…")
		err := a.UpdateGeo(ctx)
		a.setBusy("")
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil {
			return fmt.Errorf("не получилось загрузить базы geosite и geoip, а без них правила маршрутизации не работают. Попробуйте ещё раз или выберите в настройках «Всё через VPN» (%w)", err)
		}
	}
	a.restoreSystemProxy()
	a.setBusy("Подключаюсь…")
	defer a.setBusy("")
	m := getMobile()
	if m != nil {
		// The new VPN is set up before the old one goes (engine.Start stops
		// the running client), so apps never fall out of the VPN meanwhile.
		cfg.Routing.Rules = withoutProcessRules(cfg.Routing.Rules)
		in, err := mobileInbounds(m, s)
		if err != nil {
			a.engine.Stop()
			m.CloseTUN()
			return err
		}
		cfg.Inbounds = in
	}
	if err := a.engine.Start(cfg); err != nil {
		if m != nil {
			closeTUNFD(cfg.Inbounds)
			m.CloseTUN()
		}
		return humanError(err)
	}
	if m != nil {
		if s.Mode != "tun" {
			m.CloseTUN() // switched from VPN to proxy mode
		}
		m.KeepAlive(s.Mode != "tun")
	}
	if s.Mode != "tun" && s.SystemProxy && m == nil {
		if err := a.enableSystemProxy("127.0.0.1:" + strconv.Itoa(s.HTTPPort)); err != nil && !errors.Is(err, sysproxy.ErrUnsupported) {
			slog.Warn("system proxy", "err", err)
		}
	}
	a.mu.Lock()
	a.activeID, a.mode, a.running = p.ID, s.Mode, key
	a.mu.Unlock()
	return nil
}

// humanError turns common failures into something actionable.
func humanError(err error) error {
	msg := err.Error()
	switch {
	case strings.Contains(msg, "address already in use"), strings.Contains(msg, "Only one usage of each socket address"):
		return fmt.Errorf("порт занят другой программой. Поменяйте порт в настройках и подключитесь снова (%w)", err)
	case strings.HasPrefix(msg, "routing rule"):
		return fmt.Errorf("правила не подходят к базам geosite и geoip: %w", humanRuleError(err))
	case strings.Contains(msg, "wintun"):
		return fmt.Errorf("не получилось создать сетевой адаптер для режима «Весь трафик» (%w)", err)
	}
	return err
}

// serverProblem names the reason a running client gets no answer from the
// server; the interface has the words for it.
func serverProblem(err error) string {
	switch {
	case err == nil:
		return ""
	case errors.Is(err, client.ErrRejected):
		return "rejected"
	}
	return "unreachable"
}

// ServerProblem reports that the client runs but its server does not answer.
func (a *App) ServerProblem() bool { return a.engine.State().ServerErr != nil }

// Disconnect stops the client (or a connection attempt) and restores the
// system proxy.
func (a *App) Disconnect() {
	_, current, end := a.begin(context.Background(), false)
	defer end()
	if !current() {
		return // a newer Connect replaces the client anyway
	}
	a.engine.Stop()
	if m := getMobile(); m != nil {
		m.CloseTUN()
		m.KeepAlive(false)
	}
	a.restoreSystemProxy()
	a.mu.Lock()
	a.activeID, a.running, a.connErr = "", "", nil
	a.mu.Unlock()
}

// Reconnect applies a changed server or settings if connected (or
// connecting). It does nothing when the running client already matches.
func (a *App) Reconnect(ctx context.Context) error {
	_, err := a.reconnect(ctx)
	return err
}

func (a *App) reconnect(ctx context.Context) (bool, error) {
	st := a.store.Get()
	p, err := a.selected(st)
	key := ""
	if err == nil {
		key = a.configKey(p, st.Settings)
	}
	a.mu.Lock()
	if !a.wanted {
		a.mu.Unlock()
		return false, nil
	}
	if !a.inOp && key != "" && a.running == key {
		a.activeID, a.connErr = p.ID, nil
		a.mu.Unlock()
		return false, nil
	}
	a.mu.Unlock()
	return true, a.Connect(ctx)
}

// followSelection moves the connection when its server was deleted: to the
// server selected now, or off if none is left.
func (a *App) followSelection(ctx context.Context) error {
	a.mu.Lock()
	id, wanted := a.activeID, a.wanted
	a.mu.Unlock()
	if !wanted {
		return nil
	}
	st := a.store.Get()
	for _, p := range st.Profiles {
		if p.ID == id {
			return nil
		}
	}
	if len(st.Profiles) == 0 {
		a.Disconnect()
		return nil
	}
	return a.Reconnect(ctx)
}

// Shutdown is called on exit.
func (a *App) Shutdown() { a.Disconnect() }

// --- profiles and subscriptions --------------------------------------------

// Import adds profiles from text: links, a base64 list, or a subscription URL.
func (a *App) Import(ctx context.Context, text string) (int, error) {
	text = strings.TrimSpace(text)
	if strings.HasPrefix(text, "http://") || strings.HasPrefix(text, "https://") {
		for _, ex := range a.store.Get().Subscriptions {
			if ex.URL == text {
				return 0, errors.New("эта подписка уже добавлена")
			}
		}
		// Download first: a mistyped address must not leave an empty
		// subscription behind.
		ls, err := a.fetchSubscription(ctx, text)
		if err != nil {
			return 0, err
		}
		sub := Subscription{ID: newID(), URL: text, Name: subName(text)}
		err = a.store.Update(func(s *State) error {
			s.Subscriptions = append(s.Subscriptions, sub)
			applySubscription(s, sub.ID, ls)
			return nil
		})
		go a.PingAll(context.Background())
		return len(ls), err
	}
	ls, errs := links.ParseList(text)
	if len(ls) == 0 {
		if len(errs) > 0 {
			return 0, fmt.Errorf("не получилось прочитать ссылку: %v", humanLinkError(errs[0]))
		}
		return 0, errors.New("в тексте нет ни одной ссылки cypher://")
	}
	added := 0
	err := a.store.Update(func(s *State) error {
		have := map[links.Link]bool{}
		for _, p := range s.Profiles {
			if p.SubID == "" {
				have[unnamed(p.Link)] = true
			}
		}
		for _, l := range ls {
			if have[unnamed(l)] {
				continue
			}
			have[unnamed(l)] = true
			s.Profiles = append(s.Profiles, Profile{ID: newID(), Link: l})
			added++
		}
		if added == 0 {
			return errors.New("этот сервер уже есть в списке")
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	go a.PingAll(context.Background())
	return added, nil
}

// unnamed is a link without its display name, to find duplicates.
func unnamed(l links.Link) links.Link {
	l.Name = ""
	return l
}

func subName(u string) string {
	if pu, err := http.NewRequest(http.MethodGet, u, nil); err == nil {
		return pu.URL.Host
	}
	return u
}

// RefreshSubscription re-downloads one subscription and replaces its profiles.
func (a *App) RefreshSubscription(ctx context.Context, id string) (int, error) {
	st := a.store.Get()
	var sub *Subscription
	for i := range st.Subscriptions {
		if st.Subscriptions[i].ID == id {
			sub = &st.Subscriptions[i]
		}
	}
	if sub == nil {
		return 0, errors.New("подписка не найдена")
	}
	ls, ferr := a.fetchSubscription(ctx, sub.URL)
	err := a.store.Update(func(s *State) error {
		if ferr == nil {
			applySubscription(s, id, ls)
			return nil
		}
		for i := range s.Subscriptions {
			if s.Subscriptions[i].ID == id {
				s.Subscriptions[i].Error = ferr.Error()
			}
		}
		return nil
	})
	if ferr != nil {
		return 0, ferr
	}
	if err != nil {
		return 0, err
	}
	go a.PingAll(context.Background())
	return len(ls), a.followSelection(context.Background())
}

// applySubscription replaces the servers of subscription id with ls. A
// server that is still there keeps its ID, and with it the selection, the
// measured ping and a running connection.
func applySubscription(s *State, id string, ls []links.Link) {
	found := false
	for i := range s.Subscriptions {
		if s.Subscriptions[i].ID == id {
			s.Subscriptions[i].Error, s.Subscriptions[i].Updated = "", time.Now()
			found = true
		}
	}
	if !found {
		return // deleted while it was downloading
	}
	old := map[string][]string{} // server and key → IDs
	kept := make([]Profile, 0, len(s.Profiles)+len(ls))
	selectedHere := false
	for _, p := range s.Profiles {
		if p.SubID != id {
			kept = append(kept, p)
			continue
		}
		k := p.Server + " " + p.Key
		old[k] = append(old[k], p.ID)
		selectedHere = selectedHere || p.ID == s.Selected
	}
	first := len(kept)
	stillThere := false
	for _, l := range ls {
		p := Profile{ID: newID(), SubID: id, Link: l}
		if ids := old[l.Server+" "+l.Key]; len(ids) > 0 {
			p.ID, old[l.Server+" "+l.Key] = ids[0], ids[1:]
		}
		stillThere = stillThere || p.ID == s.Selected
		kept = append(kept, p)
	}
	s.Profiles = kept
	if selectedHere && !stillThere && first < len(kept) {
		s.Selected = kept[first].ID // stay within the subscription
	}
}

func (a *App) fetchSubscription(ctx context.Context, url string) ([]links.Link, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "cypher")
	resp, err := a.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("не получилось скачать подписку: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("сервер подписки ответил кодом %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return nil, err
	}
	ls, _ := links.ParseList(string(body))
	if len(ls) == 0 {
		return nil, errors.New("в подписке не нашлось ни одной ссылки cypher://")
	}
	return ls, nil
}

// --- ping ------------------------------------------------------------------

// PingAll measures TCP connect time to every server.
func (a *App) PingAll(ctx context.Context) map[string]int {
	st := a.store.Get()
	res := make(map[string]int, len(st.Profiles))
	var mu sync.Mutex
	var wg sync.WaitGroup
	sem := make(chan struct{}, 16)
	for _, p := range st.Profiles {
		wg.Add(1)
		go func() {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			ms := ping(ctx, p.Server)
			mu.Lock()
			res[p.ID] = ms
			mu.Unlock()
		}()
	}
	wg.Wait()
	a.mu.Lock()
	a.pings = res
	a.mu.Unlock()
	return res
}

func ping(ctx context.Context, server string) int {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	start := time.Now()
	c, err := netx.NewDialer(5*time.Second).DialContext(ctx, "tcp", server)
	if err != nil {
		return -1
	}
	c.Close()
	return int(time.Since(start).Milliseconds())
}

// --- misc ------------------------------------------------------------------

// Info is static information for the UI.
type Info struct {
	Version    string       `json:"version"`
	OS         string       `json:"os"`
	Elevated   bool         `json:"elevated"`
	DataDir    string       `json:"dataDir"`
	Presets    []Preset     `json:"presets"`
	GeoSources []geo.Preset `json:"geoSources"`
	// Android: the UI shows VPN/proxy modes and the list of apps kept out
	// of the VPN by default.
	Mobile      bool     `json:"mobile,omitempty"`
	RussianApps []string `json:"russianApps,omitempty"`
}

func (a *App) Info(version string) Info {
	return Info{Version: version, OS: runtime.GOOS, Elevated: isElevated() || IsMobile(), DataDir: a.dir,
		Presets: Presets, GeoSources: geo.Presets, Mobile: IsMobile(), RussianApps: RussianApps}
}

// validateRules compiles routing rules without geo files being required to
// exist for non-geo rules.
func validateRules(rc config.RoutingConfig) error {
	for i, r := range rc.Rules {
		switch r.Outbound {
		case "proxy", "direct", "block":
		default:
			return fmt.Errorf("правило %d: outbound должен быть proxy, direct или block", i+1)
		}
		if len(r.Domain) == 0 && len(r.IP) == 0 && r.Port == "" && r.Network == "" {
			return fmt.Errorf("правило %d: нет условий", i+1)
		}
	}
	return nil
}

// Connected reports whether the client is running.
func (a *App) Connected() bool { return a.engine.State().Status == engine.StatusConnected }

// Toggle connects or disconnects (used by the tray menu). While connecting
// it cancels the attempt.
func (a *App) Toggle(ctx context.Context) error {
	a.mu.Lock()
	wanted := a.wanted
	a.mu.Unlock()
	if wanted {
		a.Disconnect()
		return nil
	}
	return a.Connect(ctx)
}

// Settings returns the current settings.
func (a *App) Settings() Settings { return a.store.Get().Settings }

// SetMode switches between "proxy" and "tun".
func (a *App) SetMode(mode string) error {
	a.settingsMu.Lock()
	defer a.settingsMu.Unlock()
	return a.store.Update(func(s *State) error { s.Settings.Mode = mode; return nil })
}

// compileRules checks rules with the same router the client uses. With the
// geo files present, unknown geosite/geoip categories are caught too;
// without them, geo entries are skipped and the rest is checked.
func (a *App) compileRules(rules []config.RuleConfig) error {
	if a.haveGeo() {
		geo := router.NewGeoLoader(a.geoPath(geositeFile), a.geoPath(geoipFile))
		_, err := router.New(config.RoutingConfig{Rules: rules}, "proxy", geo)
		return humanRuleError(err)
	}
	var plain []config.RuleConfig
	for _, r := range rules {
		c := r
		c.Domain, c.IP = nil, nil
		for _, d := range r.Domain {
			if !strings.HasPrefix(d, "geosite:") {
				c.Domain = append(c.Domain, d)
			}
		}
		for _, ip := range r.IP {
			if !strings.HasPrefix(ip, "geoip:") {
				c.IP = append(c.IP, ip)
			}
		}
		if len(c.Domain)+len(c.IP)+len(c.Process)+len(c.InboundTag) > 0 || c.Port != "" || c.Network != "" {
			plain = append(plain, c)
		}
	}
	_, err := router.New(config.RoutingConfig{Rules: plain}, "proxy", router.NewGeoLoader("", ""))
	return humanRuleError(err)
}

// humanLinkError explains the link parser's errors in Russian; anything
// unexpected is shown as is.
func humanLinkError(err error) string {
	msg := err.Error()
	switch {
	case strings.HasPrefix(msg, "not a "):
		return "это не ссылка cypher://"
	case msg == "link has no key":
		return "в ссылке нет ключа"
	case strings.HasPrefix(msg, "exit key"):
		return "ключ выхода повреждён"
	}
	return "ссылка неполная или повреждена (" + msg + ")"
}

func humanRuleError(err error) error {
	if err == nil {
		return nil
	}
	msg := err.Error()
	msg = strings.Replace(msg, "routing rule #", "правило ", 1)
	msg = strings.Replace(msg, "invalid IP", "неверный IP", 1)
	msg = strings.Replace(msg, "invalid CIDR", "неверная сеть", 1)
	msg = strings.Replace(msg, "invalid port", "неверный порт", 1)
	msg = strings.Replace(msg, "not found in", "нет в базе", 1)
	return errors.New(msg)
}
