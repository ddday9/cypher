package app

import (
	"context"
	"errors"
	"net"
	"testing"
	"time"

	"github.com/ddday9/cypher/internal/client"
	"github.com/ddday9/cypher/internal/netx"
	"github.com/ddday9/cypher/internal/protocol"
)

// What the user is told when the client runs but nothing gets through.
func TestServerError(t *testing.T) {
	e := startServer(t, true)
	dest, _ := netx.ParseDestination("tcp", echoServer(t))
	problem := func(o client.Outbound) error { return o.(*client.Cypher).ServerError() }
	dial := func(o client.Outbound, d netx.Destination) error {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		c, err := o.Dial(ctx, d)
		if err == nil {
			c.Close()
		}
		return err
	}

	good := e.outbound(t, e.key)
	if err := problem(good); err != nil {
		t.Fatalf("before any request: %v", err)
	}
	if err := dial(good, dest); err != nil || problem(good) != nil {
		t.Fatalf("working server: %v, %v", err, problem(good))
	}
	// The site is down, the server is not.
	closed, _ := net.Listen("tcp", "127.0.0.1:0")
	dead, _ := netx.ParseDestination("tcp", closed.Addr().String())
	closed.Close()
	if err := dial(good, dead); err == nil || problem(good) != nil {
		t.Fatalf("dead site: %v, %v", err, problem(good))
	}

	unknown := e.outbound(t, protocol.GenerateKey())
	if err := dial(unknown, dest); err == nil || !errors.Is(problem(unknown), client.ErrRejected) {
		t.Fatalf("unknown key: %v, %v", err, problem(unknown))
	}

	off := e
	off.serverAddr = closed.Addr().String()
	down := off.outbound(t, e.key)
	if err := dial(down, dest); err == nil || problem(down) == nil || errors.Is(problem(down), client.ErrRejected) {
		t.Fatalf("server down: %v, %v", err, problem(down))
	}
	// A cancelled request says nothing about the server.
	fresh := off.outbound(t, e.key)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := fresh.Dial(ctx, dest); err == nil || problem(fresh) != nil {
		t.Fatalf("cancelled: %v, %v", err, problem(fresh))
	}

	// The server comes back.
	ln, err := net.Listen("tcp", closed.Addr().String())
	if err != nil {
		t.Skip("port taken meanwhile")
	}
	sctx, stop := context.WithCancel(context.Background())
	defer stop()
	go netx.Serve(sctx, ln, func(c net.Conn) { // forward to the live one
		up, err := net.Dial("tcp", e.serverAddr)
		if err != nil {
			c.Close()
			return
		}
		netx.Relay(c, up)
	})
	for deadline := time.Now().Add(8 * time.Second); problem(down) != nil && time.Now().Before(deadline); {
		dial(down, dest)
	}
	if err := problem(down); err != nil {
		t.Fatalf("still reported after the server came back: %v", err)
	}
}
