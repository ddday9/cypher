package gui

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ddday9/cypher/internal/links"
	"github.com/ddday9/cypher/internal/protocol"
)

func freePort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	return ln.Addr().(*net.TCPAddr).Port
}

func testLink(name string) string {
	return links.Format(links.Link{Name: name, Server: name + ".invalid:443", Key: protocol.GenerateKey().String()})
}

// newConnectApp has n servers and settings that connect without geo files.
// The tunnel itself dials only when traffic arrives, so nothing leaves the
// machine.
func newConnectApp(t *testing.T, n int) (*App, *Server) {
	t.Helper()
	a, s := newTestServer(t)
	t.Cleanup(a.Shutdown)
	var ls []string
	for i := range n {
		ls = append(ls, testLink(fmt.Sprintf("s%d", i)))
	}
	if _, err := a.Import(context.Background(), strings.Join(ls, "\n")); err != nil {
		t.Fatal(err)
	}
	socks, http := freePort(t), freePort(t)
	if err := a.store.Update(func(st *State) error {
		st.Settings.Routing, st.Settings.SystemProxy = "custom", false
		st.Settings.SocksPort, st.Settings.HTTPPort = socks, http
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return a, s
}

func (a *App) active() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.activeID
}

// Clicking through servers quickly must end on the last one: a click used to
// be ignored while the previous one was still reconnecting.
func TestSwitchServersQuickly(t *testing.T) {
	a, s := newConnectApp(t, 4)
	if err := a.Connect(context.Background()); err != nil {
		t.Fatal(err)
	}
	ids := a.store.Get().Profiles
	var wg sync.WaitGroup
	for _, p := range ids[1:] {
		wg.Add(1)
		go func() {
			defer wg.Done()
			call(t, s, "select", s.Token(), "", map[string]string{"id": p.ID})
		}()
		time.Sleep(100 * time.Millisecond) // well within one reconnect
	}
	wg.Wait()
	if want := ids[3].ID; a.active() != want || !a.Connected() || a.LastError() != nil {
		t.Fatalf("active %q, want %q; connected %v, error %v", a.active(), want, a.Connected(), a.LastError())
	}
	a.Disconnect()
	if a.Connected() || a.active() != "" {
		t.Fatal("still connected after Disconnect")
	}
}

func TestDisconnectCancelsConnecting(t *testing.T) {
	a, _ := newConnectApp(t, 1)
	asked := make(chan struct{})
	var once sync.Once
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		once.Do(func() { close(asked) })
		<-r.Context().Done()
	}))
	defer slow.Close()
	a.store.Update(func(st *State) error {
		st.Settings.Routing = "smart" // needs the geo files
		st.Settings.GeositeURL, st.Settings.GeoipURL = slow.URL, slow.URL
		return nil
	})
	errc := make(chan error, 1)
	go func() { errc <- a.Connect(context.Background()) }()
	<-asked
	start := time.Now()
	a.Disconnect()
	if err := <-errc; !errors.Is(err, context.Canceled) {
		t.Fatalf("Connect returned %v, want context.Canceled", err)
	}
	if d := time.Since(start); d > 3*time.Second {
		t.Fatalf("Disconnect took %v", d)
	}
	if a.Connected() || a.LastError() != nil {
		t.Fatalf("connected %v, error %v", a.Connected(), a.LastError())
	}
}

func TestClientExited(t *testing.T) {
	a, s := newConnectApp(t, 1)
	if err := a.Connect(context.Background()); err != nil {
		t.Fatal(err)
	}
	a.engine.Stop() // as if the client had died
	a.engine.OnExit(errors.New("wintun: adapter removed"))
	_, st := call(t, s, "state", s.Token(), "", nil)
	if st["status"] != "stopped" || !strings.Contains(fmt.Sprint(st["error"]), "сетевой адаптер") {
		t.Fatalf("state after the client died: %v %v", st["status"], st["error"])
	}
	if err := a.Reconnect(context.Background()); err != nil || a.Connected() {
		t.Fatalf("Reconnect must not bring back a stopped client: %v", err)
	}
}

func TestDeleteActiveServer(t *testing.T) {
	a, s := newConnectApp(t, 2)
	if err := a.Connect(context.Background()); err != nil {
		t.Fatal(err)
	}
	ps := a.store.Get().Profiles
	call(t, s, "profile/delete", s.Token(), "", map[string]string{"id": ps[0].ID})
	if a.active() != ps[1].ID || !a.Connected() {
		t.Fatalf("active %q after deleting the server in use, want %q", a.active(), ps[1].ID)
	}
	call(t, s, "profile/delete", s.Token(), "", map[string]string{"id": ps[1].ID})
	if a.Connected() {
		t.Fatal("still connected with no servers left")
	}
}

func TestSettingsReconnectOnlyWhenNeeded(t *testing.T) {
	a, s := newConnectApp(t, 1)
	if err := a.Connect(context.Background()); err != nil {
		t.Fatal(err)
	}
	since := a.engine.State().Since
	set := a.Settings()
	set.LogLevel, set.AutoConnect, set.GeoInterval = "warn", true, 72
	if code, out := call(t, s, "settings", s.Token(), "", set); code != 200 || out["reconnected"] != false {
		t.Fatalf("unrelated settings: %d %v", code, out)
	}
	if !a.engine.State().Since.Equal(since) {
		t.Fatal("reconnected for settings the client does not use")
	}
	set.Fingerprint = "edge"
	if code, out := call(t, s, "settings", s.Token(), "", set); code != 200 || out["reconnected"] != true {
		t.Fatalf("fingerprint: %d %v", code, out)
	}
	if !a.Connected() || a.engine.State().Since.Equal(since) {
		t.Fatal("the new fingerprint was not applied")
	}
}

func TestSubscription(t *testing.T) {
	a, err := NewApp(t.TempDir(), io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	one, two, three := testLink("one"), testLink("two"), testLink("three")
	var body atomic.Value
	body.Store("")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, base64.StdEncoding.EncodeToString([]byte(body.Load().(string))))
	}))
	defer srv.Close()

	// A failed import leaves nothing behind, so it can simply be repeated.
	if _, err := a.Import(ctx, srv.URL); err == nil || len(a.store.Get().Subscriptions) != 0 {
		t.Fatalf("empty subscription: %v, saved %d", err, len(a.store.Get().Subscriptions))
	}
	body.Store(one + "\n" + two)
	if n, err := a.Import(ctx, srv.URL); n != 2 || err != nil {
		t.Fatalf("import: %d %v", n, err)
	}
	st := a.store.Get()
	id, twoID := st.Subscriptions[0].ID, st.Profiles[1].ID
	a.store.Update(func(s *State) error { s.Selected = twoID; return nil })

	// Servers that stay keep their identity, whatever their position.
	body.Store(two + "\n" + three)
	if _, err := a.RefreshSubscription(ctx, id); err != nil {
		t.Fatal(err)
	}
	if st = a.store.Get(); st.Profiles[0].ID != twoID || st.Selected != twoID {
		t.Fatalf("server %q became %q, selected %q", twoID, st.Profiles[0].ID, st.Selected)
	}
	// The selected server is gone: another one of the list is selected.
	body.Store(three)
	a.RefreshSubscription(ctx, id)
	if st = a.store.Get(); len(st.Profiles) != 1 || st.Selected != st.Profiles[0].ID {
		t.Fatalf("selected %q of %+v", st.Selected, st.Profiles)
	}
}

func TestImportDuplicates(t *testing.T) {
	a, err := NewApp(t.TempDir(), io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	l := testLink("one")
	if n, err := a.Import(context.Background(), l+"\n"+l); n != 1 || err != nil {
		t.Fatalf("got %d %v", n, err)
	}
	if _, err := a.Import(context.Background(), l); err == nil || len(a.store.Get().Profiles) != 1 {
		t.Fatalf("the same link was added twice (%v)", err)
	}
}

// The interface reads the sources by these names; without them the list of
// sources was empty.
func TestGeoSources(t *testing.T) {
	a, s := newTestServer(t)
	_, info := call(t, s, "info", s.Token(), "", nil)
	src := info["geoSources"].([]any)[0].(map[string]any)
	if src["id"] != "runetfreedom" || src["name"] == nil || src["note"] == nil {
		t.Fatalf("source as sent to the interface: %v", src)
	}
	set := a.Settings()
	set.GeoSource, set.Routing = "loyalsoldier", "blocked"
	if code, _ := call(t, s, "settings", s.Token(), "", set); code != 400 {
		t.Fatal("ru-blocked rules accepted with a source that has no such list")
	}
	set.Routing = "smart"
	if code, out := call(t, s, "settings", s.Token(), "", set); code != 200 || !strings.Contains(a.Settings().GeositeURL, "Loyalsoldier") {
		t.Fatalf("source not switched: %d %v %s", code, out, a.Settings().GeositeURL)
	}
	// What older versions left behind.
	st := defaultSettings()
	for _, id := range []string{"", "undefined"} {
		st.GeoSource = id
		if st.fixGeoSource(); st.GeoSource != "runetfreedom" {
			t.Fatalf("%q became %q", id, st.GeoSource)
		}
	}
	st.GeoSource, st.GeositeURL = "", "https://example.com/geosite.dat"
	if st.fixGeoSource(); st.GeoSource != "custom" {
		t.Fatalf("own links became %q", st.GeoSource)
	}
}
