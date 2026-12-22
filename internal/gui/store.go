// Package gui implements the desktop client: state, connection logic, a local
// HTTP API and the embedded web interface.
package gui

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/ddday9/cypher/internal/config"
	"github.com/ddday9/cypher/internal/geo"
	"github.com/ddday9/cypher/internal/links"
)

// Profile is a server the user can connect to.
type Profile struct {
	ID    string `json:"id"`
	SubID string `json:"subId,omitempty"` // set when it came from a subscription
	links.Link
}

// Subscription is a URL returning a list of links.
type Subscription struct {
	ID      string    `json:"id"`
	Name    string    `json:"name"`
	URL     string    `json:"url"`
	Updated time.Time `json:"updated"`
	Error   string    `json:"error,omitempty"`
}

// Settings are user preferences.
type Settings struct {
	Mode        string              `json:"mode"`                  // "proxy" or "tun"
	Routing     string              `json:"routing"`               // preset: smart, blocked, global, custom
	UserRules   []UserRule          `json:"userRules,omitempty"`   // checked before the preset
	CustomRules []config.RuleConfig `json:"customRules,omitempty"` // advanced, Xray JSON
	// DefaultAction applies with the "custom" preset to everything no rule matched.
	DefaultAction  string    `json:"defaultAction,omitempty"`
	SystemProxy    bool      `json:"systemProxy"`
	SocksPort      int       `json:"socksPort"`
	HTTPPort       int       `json:"httpPort"`
	Autostart      bool      `json:"autostart"`
	AutoConnect    bool      `json:"autoConnect"`
	GeoAuto        bool      `json:"geoAuto"`
	GeoSource      string    `json:"geoSource"`        // preset ID or "custom"
	GeoInterval    int       `json:"geoIntervalHours"` // refresh period
	GeositeURL     string    `json:"geositeUrl"`
	GeoipURL       string    `json:"geoipUrl"`
	GeoUpdated     time.Time `json:"geoUpdated"`
	Fingerprint    string    `json:"fingerprint,omitempty"`    // "" = firefox; "link" = from the server link; or a name
	AntiFreeze     string    `json:"antiFreeze,omitempty"`     // auto (default), on, off; overrides profiles
	AntiFreezeRate int       `json:"antiFreezeRate,omitempty"` // new connections per 10 s in anti-freeze mode
	Single         bool      `json:"single,omitempty"`         // strictly one connection; overrides profiles

	// Android only (see mobile.go).
	MobileInit bool   `json:"mobileInit,omitempty"` // Android defaults applied
	HideRuApps bool   `json:"hideRuApps,omitempty"` // keep RussianApps out of the VPN
	AppScope   string `json:"appScope,omitempty"`   // "" = all apps except "direct" ones; "selected" = only "proxy" apps
	ProxyPort  int    `json:"proxyPort,omitempty"`  // proxy mode: SOCKS5 port on 127.0.0.1
	ProxyUser  string `json:"proxyUser,omitempty"`
	ProxyPass  string `json:"proxyPass,omitempty"`
	LogLevel   string `json:"logLevel"`
}

func defaultSettings() Settings {
	return Settings{
		Mode: "proxy", Routing: "smart", SystemProxy: true,
		SocksPort: 10808, HTTPPort: 10809, GeoAuto: true, LogLevel: "info",
		GeoSource: geo.Presets[0].ID, GeoInterval: 24,
		GeositeURL: geo.Presets[0].Geosite, GeoipURL: geo.Presets[0].Geoip,
	}
}

// UserRule is one line of the rule editor.
type UserRule struct {
	Type   string `json:"type"`   // domain, full, keyword, geosite, ip, geoip, port, process
	Value  string `json:"value"`  // several values separated by commas or spaces
	Action string `json:"action"` // proxy, direct, block
}

// State is everything persisted to disk.
type State struct {
	Profiles      []Profile      `json:"profiles"`
	Subscriptions []Subscription `json:"subscriptions"`
	Selected      string         `json:"selected"`
	Settings      Settings       `json:"settings"`
}

// Store persists State as JSON in the data directory.
type Store struct {
	dir string
	mu  sync.Mutex
	st  State
}

// DataDir returns %APPDATA%\nevio (or the OS equivalent). Data of
// earlier versions in %APPDATA%\cypher is moved there on first start.
func DataDir() string {
	base, err := os.UserConfigDir()
	if err != nil {
		base = "."
	}
	dir := filepath.Join(base, "nevio")
	if _, err := os.Stat(dir); os.IsNotExist(err) {
		old := filepath.Join(base, "cypher")
		if _, err := os.Stat(filepath.Join(old, "state.json")); err == nil {
			os.Rename(old, dir)
		}
	}
	return dir
}

// OpenStore loads (or creates) the state in dir.
func OpenStore(dir string) (*Store, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	s := &Store{dir: dir, st: State{Settings: defaultSettings()}}
	b, err := os.ReadFile(filepath.Join(dir, "state.json"))
	if err == nil {
		if err := json.Unmarshal(b, &s.st); err != nil {
			// Keep the broken file for the user and start fresh.
			os.Rename(filepath.Join(dir, "state.json"), filepath.Join(dir, "state.broken.json"))
			s.st = State{Settings: defaultSettings()}
		}
		// Fields added after the state was saved keep their defaults, since
		// unmarshalling only overwrites what the file contains. A file from a
		// version without geo sources has its own URLs: treat them as custom.
		if !bytes.Contains(b, []byte(`"geoSource"`)) {
			s.st.Settings.GeoSource = "custom"
		}
		s.st.Settings.fixGeoSource()
		s.st.fixSelection()
	}
	return s, nil
}

// fixGeoSource restores the source from the URLs when its ID is unknown:
// up to v0.4.3 saving any setting in the interface cleared it.
func (s *Settings) fixGeoSource() {
	for _, p := range geo.Presets {
		if s.GeoSource == p.ID {
			return
		}
	}
	if s.GeoSource == "custom" {
		return
	}
	s.GeoSource = "custom"
	for _, p := range geo.Presets {
		if s.GeositeURL == p.Geosite && s.GeoipURL == p.Geoip {
			s.GeoSource = p.ID
		}
	}
}

// fixSelection selects the first server when the selected one is gone.
func (st *State) fixSelection() {
	for _, p := range st.Profiles {
		if p.ID == st.Selected {
			return
		}
	}
	st.Selected = ""
	if len(st.Profiles) > 0 {
		st.Selected = st.Profiles[0].ID
	}
}

// Get returns a copy of the state.
func (s *Store) Get() State {
	s.mu.Lock()
	defer s.mu.Unlock()
	b, _ := json.Marshal(s.st)
	var c State
	json.Unmarshal(b, &c)
	return c
}

// Update changes the state under lock and saves it atomically.
func (s *Store) Update(fn func(*State) error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := fn(&s.st); err != nil {
		return err
	}
	s.st.fixSelection()
	b, err := json.MarshalIndent(s.st, "", "  ")
	if err != nil {
		return err
	}
	tmp := filepath.Join(s.dir, "state.json.tmp")
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, filepath.Join(s.dir, "state.json"))
}

func newID() string {
	var b [6]byte
	rand.Read(b[:])
	return hex.EncodeToString(b[:])
}
