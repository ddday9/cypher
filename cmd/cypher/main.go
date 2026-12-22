// Command cypher runs a cypher client or server.
package main

import (
	"context"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"github.com/ddday9/cypher/internal/app"
	"github.com/ddday9/cypher/internal/config"
	"github.com/ddday9/cypher/internal/links"
	"github.com/ddday9/cypher/internal/protocol"
	"github.com/ddday9/cypher/internal/server"
)

var version = "dev"

const usage = `cypher — DPI-resistant proxy

Usage:
  cypher run -c config.json   run a client or server (decided by the config)
  cypher check -c config.json validate a config without starting
  cypher genkey               generate a user key
  cypher link -server example.com:443 -key KEY [-name NAME] [-sni NAME] [-fp firefox]
                              print a cypher:// link for the desktop client
  cypher serve [-c FILE]      run a server; on first start creates the config
                              from CYPHER_DOMAIN / CYPHER_EMAIL (for Docker)
  cypher user add|list|link|revoke [NAME]
                              manage server users (applied without a restart)
  cypher version              print the version
`

func main() {
	if len(os.Args) < 2 {
		fmt.Fprint(os.Stderr, usage)
		os.Exit(2)
	}
	switch os.Args[1] {
	case "run", "check":
		os.Exit(run(os.Args[1], os.Args[2:]))
	case "genkey":
		fmt.Println(protocol.GenerateKey().String())
	case "link":
		os.Exit(makeLink(os.Args[2:]))
	case "serve":
		os.Exit(serve(os.Args[2:]))
	case "user", "users":
		os.Exit(userCmd(os.Args[2:]))
	case "adduser": // kept for compatibility
		os.Exit(userCmd(append([]string{"add"}, nameFlag(os.Args[2:])...)))
	case "links":
		os.Exit(userCmd(append([]string{"list"}, os.Args[2:]...)))
	case "version", "-v", "--version":
		fmt.Println("cypher", version)
	case "help", "-h", "--help":
		fmt.Print(usage)
	default:
		fmt.Fprintf(os.Stderr, "unknown command %q\n\n%s", os.Args[1], usage)
		os.Exit(2)
	}
}

func run(cmd string, args []string) int {
	fs := flag.NewFlagSet(cmd, flag.ExitOnError)
	path := fs.String("c", "config.json", "path to the config file")
	fs.Parse(args)

	cfg, err := config.Load(*path)
	if err != nil {
		fmt.Fprintln(os.Stderr, "config:", err)
		return 1
	}
	setupLogging(cfg.Log.Level)

	if cmd == "check" {
		if cfg.Server != nil {
			err = server.Check(cfg.Server, cfg.Routing, cfg.Resolve)
		} else {
			_, err = app.NewClient(cfg)
		}
		if err != nil {
			fmt.Fprintln(os.Stderr, "config:", err)
			return 1
		}
		fmt.Println("config OK")
		return 0
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := app.Run(ctx, cfg); err != nil {
		slog.Error("fatal", "err", err)
		return 1
	}
	return 0
}

// nameFlag turns the old "adduser -name X" form into "add X".
func nameFlag(args []string) []string {
	var out []string
	for i := 0; i < len(args); i++ {
		if (args[i] == "-name" || args[i] == "--name") && i+1 < len(args) {
			out = append([]string{args[i+1]}, out...)
			i++
			continue
		}
		out = append(out, args[i])
	}
	return out
}

func makeLink(args []string) int {
	fs := flag.NewFlagSet("link", flag.ExitOnError)
	server := fs.String("server", "", "server host:port")
	key := fs.String("key", "", "user key")
	name := fs.String("name", "", "display name")
	sni := fs.String("sni", "", "TLS server name, if different from the host")
	fp := fs.String("fp", "", "fingerprint: firefox, chrome, safari, edge, ios, random")
	af := fs.String("af", "", "anti-freeze: auto, on, off")
	single := fs.Bool("single", false, "strictly one connection to the server")
	exitKey := fs.String("exit-key", "", "relay: the user's key on the exit server (end-to-end encryption)")
	exitPub := fs.String("exit-pub", "", "relay: the exit server's public key (epk= in its links)")
	hide := fs.Bool("hide", false, "relay: hide destinations from the relay (it cannot route them)")
	fs.Parse(args)
	if *server == "" || *key == "" {
		fmt.Fprintln(os.Stderr, "usage: cypher link -server HOST:PORT -key KEY [-name NAME]")
		return 2
	}
	if _, err := protocol.ParseKey(*key); err != nil {
		fmt.Fprintln(os.Stderr, "key:", err)
		return 1
	}
	if (*exitKey == "") != (*exitPub == "") {
		fmt.Fprintln(os.Stderr, "-exit-key and -exit-pub go together")
		return 2
	}
	l := links.Link{Name: *name, Server: *server, Key: *key, ServerName: *sni, Fingerprint: *fp, AntiFreeze: *af,
		Single: *single, ExitKey: *exitKey, ExitPublicKey: *exitPub, Hide: *hide}
	if _, err := links.Parse(links.Format(l)); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	fmt.Println(links.Format(l))
	return 0
}

func setupLogging(level string) {
	var l slog.Level
	switch strings.ToLower(level) {
	case "debug":
		l = slog.LevelDebug
	case "warn", "warning":
		l = slog.LevelWarn
	case "error":
		l = slog.LevelError
	default:
		l = slog.LevelInfo
	}
	slog.SetDefault(slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: l})))
}
