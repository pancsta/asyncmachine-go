//go:build !windows && !js && !wasip1 && !tinygo

package rpc

import (
	"context"
	"fmt"
	"net"
	"os"
	"time"
)

// listenUnix creates a Unix domain socket listener, removing a stale socket
// first. Live sockets are never removed.
func listenUnix(ctx context.Context, addr string) (net.Listener, error) {
	if fi, err := os.Lstat(addr); err == nil && fi.Mode()&os.ModeSocket != 0 {
		// probe for a live socket
		if conn, err := net.DialTimeout("unix", addr,
			100*time.Millisecond); err == nil {

			_ = conn.Close()
			return nil, fmt.Errorf("unix socket %s is already in use", addr)
		}
		if err := os.Remove(addr); err != nil {
			return nil, fmt.Errorf("remove stale unix socket %s: %w", addr, err)
		}
	}

	if ctx.Err() != nil {
		return nil, ctx.Err() // expired
	}
	ln, err := net.Listen("unix", addr)
	if err != nil {
		return nil, err
	}
	if ctx.Err() != nil {
		_ = ln.Close()
		return nil, ctx.Err() // expired
	}

	return ln, nil
}

// dialUnix dials a Unix domain socket.
func dialUnix(ctx context.Context, addr string) (net.Conn, error) {
	var d net.Dialer
	return d.DialContext(ctx, "unix", addr)
}
