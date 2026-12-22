package gui

import (
	"sync"
	"testing"

	"github.com/ddday9/cypher/internal/config"
)

func saveFields(t *testing.T, s *Server, fields map[string]any) (int, map[string]any) {
	t.Helper()
	return call(t, s, "settings", s.token, "", fields)
}

func TestSettingsKeepFieldsLeftOut(t *testing.T) {
	a, s := newTestServer(t)
	if err := a.store.Update(func(st *State) error {
		st.Settings.UserRules = []UserRule{{Type: "domain", Value: "one.example", Action: "direct"}, {Type: "domain", Value: "two.example", Action: "block"}}
		st.Settings.CustomRules = []config.RuleConfig{{Domain: []string{"old.example"}, Port: "443", Outbound: "direct"}}
		st.Settings.SocksPort = 11808
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	if code, r := saveFields(t, s, map[string]any{"routing": "global"}); code != 200 {
		t.Fatal(code, r)
	}
	if got := a.Settings(); got.Routing != "global" || got.SocksPort != 11808 || len(got.UserRules) != 2 || len(got.CustomRules) != 1 {
		t.Fatalf("a change of the preset touched other settings: %+v", got)
	}

	if code, r := saveFields(t, s, map[string]any{
		"userRules":   []any{},
		"customRules": []any{map[string]any{"ip": []string{"192.0.2.0/24"}, "outbound": "block"}},
	}); code != 200 {
		t.Fatal(code, r)
	}
	got := a.Settings()
	if len(got.UserRules) != 0 {
		t.Errorf("removed rules came back: %+v", got.UserRules)
	}
	if len(got.CustomRules) != 1 || len(got.CustomRules[0].Domain) != 0 || got.CustomRules[0].Port != "" {
		t.Errorf("a new rule is mixed with the old one: %+v", got.CustomRules)
	}

	if code, _ := saveFields(t, s, map[string]any{"socksPort": 0}); code == 200 {
		t.Error("a wrong port was accepted")
	}
	if a.Settings().SocksPort != 11808 {
		t.Error("a refused change was stored")
	}
}

// Every click in the interface is a request of its own, and none may undo
// another one made at the same time.
func TestSettingsChangedAtOnce(t *testing.T) {
	a, s := newTestServer(t)
	changes := []map[string]any{
		{"routing": "global"}, {"defaultAction": "direct"}, {"socksPort": 11808}, {"httpPort": 11809},
		{"logLevel": "debug"}, {"fingerprint": "edge"}, {"autoConnect": true}, {"single": true},
	}
	var wg sync.WaitGroup
	for _, c := range changes {
		wg.Go(func() {
			if code, r := saveFields(t, s, c); code != 200 {
				t.Error(c, code, r)
			}
		})
	}
	wg.Go(func() {
		if err := a.SetMode("tun"); err != nil { // the tray menu
			t.Error(err)
		}
	})
	wg.Wait()
	got := a.Settings()
	if got.Routing != "global" || got.DefaultAction != "direct" || got.SocksPort != 11808 || got.HTTPPort != 11809 ||
		got.LogLevel != "debug" || got.Fingerprint != "edge" || !got.AutoConnect || !got.Single || got.Mode != "tun" {
		t.Errorf("some changes are lost: %+v", got)
	}
}
