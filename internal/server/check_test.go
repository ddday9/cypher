package server

import (
	"strings"
	"testing"

	"github.com/ddday9/cypher/internal/config"
	"github.com/ddday9/cypher/internal/protocol"
)

func TestCheck(t *testing.T) {
	user := config.UserConfig{Name: "a", Key: protocol.GenerateKey().String()}
	good := func() config.ServerConfig {
		return config.ServerConfig{Users: []config.UserConfig{user}, ACME: &config.ACMEConfig{Domain: "example.com"}}
	}
	rule := func(tag string) config.RoutingConfig {
		return config.RoutingConfig{Rules: []config.RuleConfig{{Port: "25", Outbound: tag}}}
	}
	for name, tc := range map[string]struct {
		edit func(*config.ServerConfig)
		rc   config.RoutingConfig
		want string // part of the error; empty = valid
	}{
		"valid": {rc: rule("block")},
		"relay": {edit: func(c *config.ServerConfig) {
			c.Upstream = &config.UpstreamConfig{Link: "cypher://" + user.Key + "@exit.example:443"}
		}, rc: rule("exit")},
		"no users":       {edit: func(c *config.ServerConfig) { c.Users = nil }, want: "no users"},
		"bad key":        {edit: func(c *config.ServerConfig) { c.Users = []config.UserConfig{{Key: "x"}} }, want: "users[0]"},
		"no certificate": {edit: func(c *config.ServerConfig) { c.ACME = nil }, want: "certFile"},
		"missing cert":   {edit: func(c *config.ServerConfig) { c.ACME, c.CertFile, c.KeyFile = nil, "/nope.pem", "/nope.key" }, want: "certificate"},
		"bad listen":     {edit: func(c *config.ServerConfig) { c.Listen = "443" }, want: "server.listen"},
		"bad fallback":   {edit: func(c *config.ServerConfig) { c.Fallback.Proxy = "nginx" }, want: "fallback.proxy"},
		"bad upstream":   {edit: func(c *config.ServerConfig) { c.Upstream = &config.UpstreamConfig{Link: "https://x"} }, want: "upstream"},
		"exit, no relay": {rc: rule("exit"), want: "relay mode"},
		"unknown route":  {rc: rule("proxy"), want: `"proxy"`},
	} {
		c := good()
		if tc.edit != nil {
			tc.edit(&c)
		}
		err := Check(&c, tc.rc, func(p string) string { return p })
		if tc.want == "" && err != nil || tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
			t.Errorf("%s: got %v, want %q", name, err, tc.want)
		}
	}
}
