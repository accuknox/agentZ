package link

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"

	"golang.org/x/net/http/httpproxy"
	"google.golang.org/grpc"
)

// proxyFor returns the address of the plain HTTP proxy that the environment
// names for server. Any other proxy is left to grpc-go, which reads the same
// environment and does not connect directly when a proxy applies.
func proxyFor(server string) string {
	proxy, err := httpproxy.FromEnvironment().ProxyFunc()(&url.URL{Scheme: "https", Host: server})
	if err != nil || proxy == nil || proxy.Scheme != "http" || proxy.User != nil {
		return ""
	}
	return proxy.Host
}

// connectThrough returns a dialer that takes a proxy's address and tunnels to
// server. grpc-go's own waits for the proxy's answer without a limit, and keeps
// the socket even after its connection is closed.
func connectThrough(server string) func(context.Context, string) (net.Conn, error) {
	// These are grpc-go's TCP settings, which leave the intervals to the system.
	dialer := net.Dialer{
		KeepAliveConfig: net.KeepAliveConfig{Enable: true, Idle: -1, Interval: -1, Count: -1},
	}
	return func(ctx context.Context, proxy string) (net.Conn, error) {
		conn, err := dialer.DialContext(ctx, "tcp", proxy)
		if err != nil {
			return nil, err
		}
		// Closing interrupts a write or read that is waiting for the proxy.
		stop := context.AfterFunc(ctx, func() { conn.Close() })
		err = requestTunnel(conn, server)
		if !stop() {
			err = ctx.Err()
		}
		if err != nil {
			conn.Close()
			return nil, fmt.Errorf("connect through the proxy: %w", err)
		}
		return conn, nil
	}
}

func requestTunnel(conn net.Conn, server string) error {
	request := &http.Request{
		Method: http.MethodConnect,
		URL:    &url.URL{Host: server},
		Header: http.Header{"User-Agent": {"grpc-go/" + grpc.Version}},
	}
	if err := request.Write(conn); err != nil {
		return err
	}
	answer := bufio.NewReader(io.LimitReader(conn, maxHeaders))
	response, err := http.ReadResponse(answer, request)
	switch {
	case err != nil:
		// The error can quote what the proxy sent.
		return errors.New("the proxy did not give a valid answer")
	case response.StatusCode != http.StatusOK:
		return fmt.Errorf("the proxy answered with status %d", response.StatusCode)
	case answer.Buffered() > 0:
		// The gateway speaks only after the worker, so this is not from it.
		return errors.New("the proxy sent more than an answer")
	}
	return nil
}
