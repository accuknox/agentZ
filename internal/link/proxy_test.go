package link

import (
	"bufio"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"
)

// startProxy passes each CONNECT to answer, then reports that the worker closed the connection.
func startProxy(t *testing.T, answer func(net.Conn, *http.Request)) (addr string, closed <-chan struct{}) {
	t.Helper()
	listener := listen(t)
	t.Cleanup(func() { listener.Close() })
	ended := make(chan struct{}, 64)
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				request, err := http.ReadRequest(bufio.NewReader(conn))
				if err != nil {
					t.Errorf("read the CONNECT: %v", err)
					return
				}
				answer(conn, request)
				_, _ = io.Copy(io.Discard, conn)
				ended <- struct{}{}
			}()
		}
	}()
	return listener.Addr().String(), ended
}

func waitClosed(t *testing.T, closed <-chan struct{}) {
	t.Helper()
	select {
	case <-closed:
	case <-time.After(5 * time.Second):
		t.Error("the worker kept its connection to the proxy")
	}
}

type proxyFailureCase struct {
	send  string
	again bool
	late  bool
}

func TestProxyFailureClosesTheConnection(t *testing.T) {
	const ok = "HTTP/1.1 200 OK\r\n"
	cases := map[string]proxyFailureCase{
		"silent":          {late: true},
		"unfinished":      {send: ok, late: true},
		"endless headers": {send: ok + "A: " + strings.Repeat("a", 1000) + "\r\n", again: true},
		"refused":         {send: "HTTP/1.1 407 private\r\nX: private\r\nContent-Length: 7\r\n\r\nprivate"},
		"not HTTP":        {send: "private\r\n\r\n"},
		"bad header":      {send: ok + "private\r\n\r\n"},
		"extra data":      {send: ok + "\r\nprivate"},
	}
	for name, tt := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			proxy, closed := startProxy(t, func(conn net.Conn, _ *http.Request) {
				_, err := io.WriteString(conn, tt.send)
				for err == nil && tt.again {
					_, err = io.WriteString(conn, tt.send[len(ok):])
				}
			})
			limit := 5 * time.Second
			if tt.late {
				limit = 100 * time.Millisecond
			}
			ctx, cancel := context.WithTimeout(t.Context(), limit)
			defer cancel()
			conn, err := connectThrough("gateway.test:443")(ctx, proxy)
			if err == nil {
				conn.Close()
				t.Fatal("the tunnel opened")
			}
			if late := errors.Is(err, context.DeadlineExceeded); late != tt.late || strings.Contains(err.Error(), "private") {
				t.Errorf("the dial returned %v", err)
			}
			waitClosed(t, closed)
		})
	}
}

type proxyChoice struct{ https, no, server, want string }

func TestProxyFor(t *testing.T) {
	cases := map[string]proxyChoice{
		"none": {server: "gateway.test:443"},
		"proxy": {
			https:  "http://proxy.test:3128",
			server: "gateway.test:443",
			want:   "proxy.test:3128",
		},
		"excluded": {https: "http://proxy.test:3128", no: ".test", server: "gateway.test:443"},
		"loopback": {https: "http://proxy.test:3128", server: "127.0.0.1:443"},
		"password": {https: "http://user:private@proxy.test:3128", server: "gateway.test:443"},
		"TLS":      {https: "https://proxy.test:3128", server: "gateway.test:443"},
	}
	for name, tt := range cases {
		t.Run(name, func(t *testing.T) {
			t.Setenv("HTTPS_PROXY", tt.https)
			t.Setenv("NO_PROXY", tt.no)
			if got := proxyFor(tt.server); got != tt.want {
				t.Errorf("the proxy is %q, want %q", got, tt.want)
			}
		})
	}
}
