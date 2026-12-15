//go:build windows || js || wasip1 || tinygo

package rpc

import (
	"context"
	"net"
)

// listenUnix is not supported on this platform.
func listenUnix(_ context.Context, _ string) (net.Listener, error) {
	return nil, ErrUnixUnsupported
}

// dialUnix is not supported on this platform.
func dialUnix(_ context.Context, _ string) (net.Conn, error) {
	return nil, ErrUnixUnsupported
}
