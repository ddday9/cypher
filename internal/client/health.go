package client

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/ddday9/cypher/internal/protocol"
)

// ErrRejected: the server closed the tunnel without a single valid record,
// as it does for a client it does not know (a revoked or wrong key, a clock
// more than two minutes off): such a connection goes to the cover website.
var ErrRejected = errors.New("the server does not accept the key")

// health remembers how the last requests to the server ended. Tunnels are
// opened only when there is something to send, so this, and not an extra
// probe a censor could see, is what tells a user that the server is down.
type health struct {
	mu   sync.Mutex
	okAt time.Time
	err  error
}

// report records the outcome of a request that began at start.
func (h *health) report(ctx context.Context, start time.Time, err error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	var se protocol.StatusError
	switch {
	case err == nil || errors.As(err, &se):
		h.okAt, h.err = time.Now(), nil // answered, even if the site is down
	case errors.Is(ctx.Err(), context.Canceled) || errors.Is(err, errPacing):
		// The program gave up, or we did not even try.
	case start.After(h.okAt):
		h.err = err
	}
}

// ServerError returns why the server cannot be used now, or nil if the last
// request got through (or there was none yet).
func (c *Cypher) ServerError() error {
	c.health.mu.Lock()
	defer c.health.mu.Unlock()
	return c.health.err
}
