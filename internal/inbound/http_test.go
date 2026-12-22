package inbound

import (
	"bufio"
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/ddday9/cypher/internal/config"
	"github.com/ddday9/cypher/internal/netx"
)

// dialDispatcher connects straight to the destination.
type dialDispatcher struct{ Dispatcher }

func (dialDispatcher) Dispatch(ctx context.Context, _ string, d netx.Destination) (net.Conn, error) {
	var nd net.Dialer
	return nd.DialContext(ctx, "tcp", d.String())
}

func startHTTP(t *testing.T) string {
	t.Helper()
	in, err := New(config.InboundConfig{Tag: "http", Type: "http", Listen: "127.0.0.1:0"}, dialDispatcher{})
	if err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go netx.Serve(ctx, ln, func(c net.Conn) { in.handleHTTP(ctx, c) })
	return ln.Addr().String()
}

// A site that drops the kept-alive connection between two requests must not
// turn the second one into "502 Bad Gateway".
func TestHTTPProxyStaleUpstream(t *testing.T) {
	site, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer site.Close()
	go func() {
		for {
			c, err := site.Accept()
			if err != nil {
				return
			}
			go func() { // answers one request, promises keep-alive, hangs up
				defer c.Close()
				if _, err := http.ReadRequest(bufio.NewReader(c)); err == nil {
					io.WriteString(c, "HTTP/1.1 200 OK\r\nContent-Length: 2\r\n\r\nok")
				}
			}()
		}
	}()
	c, err := net.Dial("tcp", startHTTP(t))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	c.SetDeadline(time.Now().Add(10 * time.Second))
	br := bufio.NewReader(c)
	for i := range 3 {
		io.WriteString(c, "GET http://"+site.Addr().String()+"/ HTTP/1.1\r\nHost: x\r\n\r\n")
		resp, err := http.ReadResponse(br, nil)
		if err != nil {
			t.Fatalf("request %d: %v", i+1, err)
		}
		b, _ := io.ReadAll(resp.Body)
		if resp.StatusCode != 200 || string(b) != "ok" {
			t.Fatalf("request %d: %s %q", i+1, resp.Status, b)
		}
		time.Sleep(50 * time.Millisecond) // let the hang-up arrive
	}
}

func TestHTTPProxyUploadExpectContinue(t *testing.T) {
	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		io.WriteString(w, "got "+string(b))
	}))
	defer site.Close()
	proxy, _ := url.Parse("http://" + startHTTP(t))
	cl := &http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{
		Proxy: http.ProxyURL(proxy), ExpectContinueTimeout: 5 * time.Second}}
	for range 2 {
		req, _ := http.NewRequest(http.MethodPost, site.URL, strings.NewReader("data"))
		req.Header.Set("Expect", "100-continue")
		start := time.Now()
		resp, err := cl.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != 200 || string(b) != "got data" {
			t.Fatalf("%s %q", resp.Status, b)
		}
		if d := time.Since(start); d > 3*time.Second {
			t.Fatalf("the client had to give up waiting for 100 Continue (%v)", d)
		}
	}
}
