package netx

import (
	"context"
	"errors"
	"net"
	"os"
	"syscall"
	"testing"
	"time"
)

// flakyListener fails with the given errors before accepting for real.
type flakyListener struct {
	net.Listener
	errs []error
}

func (l *flakyListener) Accept() (net.Conn, error) {
	if len(l.errs) > 0 {
		err := l.errs[0]
		l.errs = l.errs[1:]
		return nil, err
	}
	return l.Listener.Accept()
}

func TestServe(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	tooMany := &net.OpError{Op: "accept", Net: "tcp", Err: os.NewSyscallError("accept4", syscall.EMFILE)}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	got := make(chan struct{})
	done := make(chan error, 1)
	go func() {
		done <- Serve(ctx, &flakyListener{ln, []error{tooMany, tooMany}}, func(c net.Conn) { c.Close(); close(got) })
	}()
	c, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	select {
	case <-got:
	case err := <-done:
		t.Fatalf("stopped serving: %v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("connection not accepted")
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatalf("after cancel: %v", err)
	}

	// A closed listener is not a temporary failure.
	broken := errors.New("broken")
	ln2, _ := net.Listen("tcp", "127.0.0.1:0")
	defer ln2.Close()
	if err := Serve(context.Background(), &flakyListener{ln2, []error{broken}}, func(net.Conn) {}); err != broken {
		t.Fatalf("got %v", err)
	}
}
