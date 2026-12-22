package netx

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"time"
)

// Serve accepts connections from ln and hands each to handle in its own
// goroutine until ctx is cancelled (it then closes ln and returns nil) or
// the listener fails for good. Temporary failures, such as running out of
// file descriptors under a flood of connections, are waited out: one of
// them must not take the whole server down.
func Serve(ctx context.Context, ln net.Listener, handle func(net.Conn)) error {
	stop := context.AfterFunc(ctx, func() { ln.Close() })
	defer stop()
	var delay time.Duration
	for {
		c, err := ln.Accept()
		if err == nil {
			delay = 0
			go handle(c)
			continue
		}
		if ctx.Err() != nil {
			return nil
		}
		if !temporary(err) {
			return err
		}
		if delay == 0 {
			slog.Warn("accept failed, retrying", "addr", ln.Addr().String(), "err", err)
		}
		delay = min(max(2*delay, 5*time.Millisecond), time.Second)
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(delay):
		}
	}
}

func temporary(err error) bool {
	var ne interface{ Temporary() bool }
	return errors.As(err, &ne) && ne.Temporary()
}
