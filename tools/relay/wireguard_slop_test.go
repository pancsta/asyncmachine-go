package relay

import (
	"context"
	"crypto/ecdh"
	crand "crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/pancsta/asyncmachine-go/internal/testing/utils"
	amhelp "github.com/pancsta/asyncmachine-go/pkg/helpers"
	amhelpt "github.com/pancsta/asyncmachine-go/pkg/helpers/testing"
	arpc "github.com/pancsta/asyncmachine-go/pkg/rpc"
	ssrpc "github.com/pancsta/asyncmachine-go/pkg/rpc/states"
	"github.com/pancsta/asyncmachine-go/tools/relay/types"
)

func TestWgConfigParse(t *testing.T) {
	priv, pub, psk := wgTestKeys(t)

	conf := fmt.Sprintf(`
# a listening config
[Interface]
PrivateKey = %s
Address = 10.99.0.1/24, fd00:99::1/64
ListenPort = 51820
DNS = 10.99.0.1
MTU = 1280

[Peer]
PublicKey = %s
PresharedKey = %s
AllowedIPs = 10.99.0.2/32, fd00:99::2/128
Endpoint = 127.0.0.1:51820
PersistentKeepalive = 25
`, priv, pub, psk)

	cfg, err := parseWgConfig(strings.NewReader(conf))
	require.NoError(t, err)
	assert.True(t, cfg.listening())
	assert.Equal(t, 51820, cfg.ListenPort)
	assert.Equal(t, 1280, cfg.MTU)
	assert.Len(t, cfg.Addresses, 2)
	assert.Equal(t, []netip.Addr{netip.MustParseAddr("10.99.0.1")}, cfg.DNS)
	assert.Len(t, cfg.Peers, 1)
	assert.Equal(t, 25, cfg.Peers[0].Keepalive)
	assert.Equal(t, "127.0.0.1:51820", cfg.Peers[0].Endpoint)
	assert.Len(t, cfg.Peers[0].AllowedIPs, 2)

	// keys are converted to hex for the UAPI
	uapi, err := cfg.uapi()
	require.NoError(t, err)
	assert.Contains(t, uapi, "private_key="+wgTestHex(t, priv))
	assert.Contains(t, uapi, "preshared_key="+wgTestHex(t, psk))
	assert.Contains(t, uapi, "allowed_ip=10.99.0.2/32")
	assert.Contains(t, uapi, "persistent_keepalive_interval=25")
	assert.NotContains(t, uapi, "\n\n")

	// client config - no ListenPort
	client, err := parseWgConfig(strings.NewReader(fmt.Sprintf(`
[Interface]
PrivateKey = %s
Address = 10.99.0.2/32

[Peer]
PublicKey = %s
AllowedIPs = 0.0.0.0/0
`, priv, pub)))
	require.NoError(t, err)
	assert.False(t, client.listening())
	assert.Equal(t, wgDefaultMTU, client.MTU)
	uapi, err = client.uapi()
	require.NoError(t, err)
	assert.NotContains(t, uapi, "listen_port=")

	// invalid key
	_, err = parseWgConfig(strings.NewReader(`
[Interface]
PrivateKey = invalid
Address = 10.99.0.1/32
`))
	assert.Error(t, err)

	// missing address
	_, err = parseWgConfig(strings.NewReader(`
[Interface]
PrivateKey = ` + priv))
	assert.Error(t, err)
}

func TestWgMatch(t *testing.T) {
	priv, pub, _ := wgTestKeys(t)
	cfg := &wgConfig{
		PrivateKey: priv,
		Addresses: []netip.Prefix{
			netip.MustParsePrefix("10.99.0.1/24"),
			netip.MustParsePrefix("fd00:99::1/64"),
		},
		Peers: []wgPeer{{
			PublicKey: pub,
			AllowedIPs: []netip.Prefix{
				netip.MustParsePrefix("10.88.0.2/32"),
			},
		}},
	}
	w := &WireGuard{cfg: cfg}
	ctx := context.Background()

	// own network
	assert.True(t, matchDialCfg(ctx, w.cfg, nil, "10.99.0.5:80"))
	assert.True(t, matchDialCfg(ctx, w.cfg, nil, "[fd00:99::5]:80"))

	// peer allowed IPs
	assert.True(t, matchDialCfg(ctx, w.cfg, nil, "10.88.0.2:80"))

	// OS network
	assert.False(t, matchDialCfg(ctx, w.cfg, nil, "10.1.2.3:80"))
	assert.False(t, matchDialCfg(ctx, w.cfg, nil, "127.0.0.1:80"))
	assert.False(t, matchDialCfg(ctx, w.cfg, nil, "0.0.0.0:80"))

	// listen only on own addresses
	assert.True(t, matchListenCfg(ctx, w.cfg, nil, "10.99.0.1:80"))
	assert.True(t, matchListenCfg(ctx, w.cfg, nil, "[fd00:99::1]:80"))
	assert.False(t, matchListenCfg(ctx, w.cfg, nil, "10.88.0.2:80"))
	assert.False(t, matchListenCfg(ctx, w.cfg, nil, "localhost:80"))
}

func TestWgTunnel(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping a WireGuard tunnel test in short mode")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	srv, cli := wgTestPair(t)
	defer srv.Close()
	defer cli.Close()

	// relay helpers, as wired for /listen/ and /dial/ and the public API
	relaySrv := &Relay{wg: srv}
	relayCli := &Relay{wg: cli}

	// listen inside the server's virtual network
	ln, err := relaySrv.Listen(ctx, "tcp", "10.99.0.1:8080")
	require.NoError(t, err)
	defer ln.Close()
	go wgTestEcho(ln)

	// dial from the client's virtual network
	conn, err := relayCli.Dial(ctx, "tcp", "10.99.0.1:8080")
	require.NoError(t, err)
	defer conn.Close()
	assert.Equal(t, "ping", wgTestEchoRoundtrip(t, conn, "ping"))

	// listen inside the client's virtual network
	ln, err = relayCli.Listen(ctx, "tcp", "10.99.0.2:8081")
	require.NoError(t, err)
	defer ln.Close()
	go wgTestEcho(ln)

	// dial from the server's virtual network
	conn, err = relaySrv.Dial(ctx, "tcp", "10.99.0.2:8081")
	require.NoError(t, err)
	defer conn.Close()
	assert.Equal(t, "pong", wgTestEchoRoundtrip(t, conn, "pong"))

	// non-matching addrs stay on the OS stack
	ln, err = relayCli.Listen(ctx, "tcp", "127.0.0.1:0")
	require.NoError(t, err)
	_ = ln.Close()

	// localhost is never resolved via the tunnel DNS
	start := time.Now()
	ln, err = relayCli.Listen(ctx, "tcp", "localhost:0")
	require.NoError(t, err)
	assert.Less(t, time.Since(start), time.Second)
	_ = ln.Close()
}

// TestWgRpc wires an aRPC server and client over WireGuard, without WebSocket
// tunnels, using Relay.Listen, Relay.Dial, and ClientOpts.Dial.
func TestWgRpc(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping a WireGuard aRPC test in short mode")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	srvWg, cliWg := wgTestPair(t)
	defer srvWg.Close()
	defer cliWg.Close()

	relaySrv := &Relay{wg: srvWg}
	relayCli := &Relay{wg: cliWg}

	// aRPC server listens inside its virtual network
	port := wgTestFreeAddr(t, "tcp").Port()
	ln, err := relaySrv.Listen(ctx, "tcp", fmt.Sprintf("10.99.0.1:%d", port))
	require.NoError(t, err)
	defer ln.Close()

	src := utils.NewNoRelsNetSrc(t, nil, "-wg-rpc")
	srv, err := arpc.NewServer(ctx, "", "wg-rpc", src, nil)
	require.NoError(t, err)
	srv.Listener.Store(&ln)
	srv.Start(nil)
	defer amhelp.Dispose(srv.Mach)
	amhelpt.WaitForAll(t, "srv RpcReady", ctx, 5*time.Second,
		srv.Mach.When1(ssrpc.ServerStates.RpcReady, ctx))

	// aRPC client dials via the relay's WireGuard dialer
	client, err := arpc.NewClient(ctx, fmt.Sprintf("10.99.0.1:%d", port),
		"wg-rpc-cli", src.Schema(), &arpc.ClientOpts{
			Dial: relayCli.Dial,
		})
	require.NoError(t, err)
	client.Start(nil)
	amhelpt.WaitForAll(t, "client Ready", ctx, 5*time.Second,
		client.Mach.When1(ssrpc.ClientStates.Ready, ctx))
	defer client.Stop(nil, nil, true)
	assert.NotNil(t, client.NetMach)
}

// TestWgArpcToDbg ensures --arpc-to-dbg dials its aRPC server via WireGuard.
func TestWgArpcToDbg(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping a WireGuard aRPC test in short mode")
	}
	// disable am-dbg telemetry, only test the aRPC conn
	t.Setenv(amhelp.EnvAmTestRunner, "1")

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	srvPriv, srvPub, _ := wgTestKeys(t)
	cliPriv, cliPub, _ := wgTestKeys(t)
	udpAddr := wgTestFreeAddr(t, "udp")

	// a WG endpoint listening in-process, with a fixed pubkey and port
	srv, err := newWireGuard(&wgConfig{
		PrivateKey:    srvPriv,
		Addresses:     []netip.Prefix{netip.MustParsePrefix("10.99.0.1/24")},
		HasListenPort: true,
		ListenPort:    int(udpAddr.Port()),
		Peers: []wgPeer{{
			PublicKey:  cliPub,
			AllowedIPs: []netip.Prefix{netip.MustParsePrefix("10.99.0.2/32")},
		}},
	})
	require.NoError(t, err)
	defer srv.Close()

	// aRPC server inside the WG network
	port := wgTestFreeAddr(t, "tcp").Port()
	ln, err := (&Relay{wg: srv}).Listen(ctx, "tcp",
		fmt.Sprintf("10.99.0.1:%d", port))
	require.NoError(t, err)
	defer ln.Close()

	src := utils.NewNoRelsNetSrc(t, nil, "-wg-arpc-to-dbg")
	rpcSrv, err := arpc.NewServer(ctx, "", "wg-arpc-to-dbg", src, nil)
	require.NoError(t, err)
	rpcSrv.Listener.Store(&ln)
	rpcSrv.Start(nil)
	defer amhelp.Dispose(rpcSrv.Mach)
	amhelpt.WaitForAll(t, "rpcSrv RpcReady", ctx, 5*time.Second,
		rpcSrv.Mach.When1(ssrpc.ServerStates.RpcReady, ctx))

	// relay config, connecting to the WG endpoint
	conf := filepath.Join(t.TempDir(), "wg-client.conf")
	require.NoError(t, os.WriteFile(conf, []byte(fmt.Sprintf(`
[Interface]
PrivateKey = %s
Address = 10.99.0.2/32

[Peer]
PublicKey = %s
AllowedIPs = 10.99.0.1/32
Endpoint = 127.0.0.1:%d
PersistentKeepalive = 1
`, cliPriv, srvPub, udpAddr.Port())), 0o644))

	r, err := New(ctx, types.CliArgs{
		Dir: t.TempDir(),
		Wg:  &types.ArgsWireGuard{ConfigFiles: []string{conf}},
		ArpcToDbg: &types.ArgsArpcToDbg{
			RpcAddr: fmt.Sprintf("10.99.0.1:%d", port),
			DbgAddr: "127.0.0.1:1",
		},
	})
	require.NoError(t, err)
	defer amhelp.Dispose(r.Mach)
	r.Start(nil)
	<-r.Mach.When1(ssR.Start, ctx)
	require.NotNil(t, r.arpcClient)
	amhelpt.WaitForAll(t, "arpc-to-dbg Ready", ctx, 5*time.Second,
		r.arpcClient.Mach.When1(ssrpc.ClientStates.Ready, ctx))
	assert.NotNil(t, r.arpcClient.NetMach)
}

// TestHttpTunnelsWasmOnly ensures /dial/ and /listen/ exist only with --wasm.
func TestHttpTunnelsWasmOnly(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping an HTTP test in short mode")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	addr := wgTestFreeAddr(t, "tcp")
	r, err := New(ctx, types.CliArgs{
		HttpAddr: fmt.Sprintf("127.0.0.1:%d", addr.Port()),
		Rest:     true,
	})
	require.NoError(t, err)
	r.Start(nil)
	defer amhelp.Dispose(r.Mach)
	<-r.Mach.When1(ssR.HttpReady, ctx)

	res, err := http.Get(fmt.Sprintf(
		"http://127.0.0.1:%d/dial/foo/127.0.0.1:1", addr.Port()))
	require.NoError(t, err)
	defer res.Body.Close()
	assert.Equal(t, http.StatusNotFound, res.StatusCode)
}

func TestWgRelayHttp(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping a WireGuard HTTP test in short mode")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	srvPriv, srvPub, _ := wgTestKeys(t)
	cliPriv, cliPub, _ := wgTestKeys(t)

	// a free UDP port for the WG endpoint and a free TCP port for HTTP
	udpAddr := wgTestFreeAddr(t, "udp")
	tcpAddr := wgTestFreeAddr(t, "tcp")

	// static files served over the tunnel
	staticDir := t.TempDir()
	require.NoError(t, os.WriteFile(
		filepath.Join(staticDir, "index.html"), []byte("over-wg"), 0o644,
	))

	// server config, listening inside the WG network
	configFile := filepath.Join(t.TempDir(), "wg.conf")
	require.NoError(t, os.WriteFile(configFile, []byte(fmt.Sprintf(`
[Interface]
PrivateKey = %s
Address = 10.99.0.1/24
ListenPort = %d

[Peer]
PublicKey = %s
AllowedIPs = 10.99.0.2/32
`, srvPriv, udpAddr.Port(), cliPub)), 0o644))

	relay, err := New(ctx, types.CliArgs{
		Wasm: &types.ArgsWasm{
			ListenAddr: fmt.Sprintf("10.99.0.1:%d", tcpAddr.Port()),
			StaticDir:  staticDir,
		},
		Wg: &types.ArgsWireGuard{ConfigFiles: []string{configFile}},
	})
	require.NoError(t, err)
	relay.Start(nil)
	defer amhelp.Dispose(relay.Mach)
	<-relay.Mach.When1(ssR.HttpReady, ctx)

	// client, dialing the server via WG
	cli, err := newWireGuard(&wgConfig{
		PrivateKey: cliPriv,
		Addresses:  []netip.Prefix{netip.MustParsePrefix("10.99.0.2/32")},
		Peers: []wgPeer{{
			PublicKey:  srvPub,
			AllowedIPs: []netip.Prefix{netip.MustParsePrefix("10.99.0.1/32")},
			Endpoint:   udpAddr.String(),
			Keepalive:  1,
		}},
	})
	require.NoError(t, err)
	defer cli.Close()

	httpClient := &http.Client{Transport: &http.Transport{DialContext: cli.Dial}}
	res, err := httpClient.Get(
		fmt.Sprintf("http://10.99.0.1:%d/", tcpAddr.Port()))
	require.NoError(t, err)
	defer res.Body.Close()
	body, err := io.ReadAll(res.Body)
	require.NoError(t, err)
	assert.Equal(t, http.StatusOK, res.StatusCode)
	assert.Contains(t, string(body), "over-wg")
}

// wgTestPair returns connected server and client WireGuard endpoints.
func wgTestPair(t *testing.T) (srv, cli *WireGuard) {
	t.Helper()

	srvPriv, srvPub, _ := wgTestKeys(t)
	cliPriv, cliPub, _ := wgTestKeys(t)

	var err error
	srv, err = newWireGuard(&wgConfig{
		PrivateKey:    srvPriv,
		Addresses:     []netip.Prefix{netip.MustParsePrefix("10.99.0.1/24")},
		HasListenPort: true,
		ListenPort:    0, // random
		Peers: []wgPeer{{
			PublicKey:  cliPub,
			AllowedIPs: []netip.Prefix{netip.MustParsePrefix("10.99.0.2/32")},
		}},
	})
	require.NoError(t, err)
	require.NotZero(t, srv.Port())
	assert.True(t, srv.Listening())

	cli, err = newWireGuard(&wgConfig{
		PrivateKey: cliPriv,
		Addresses:  []netip.Prefix{netip.MustParsePrefix("10.99.0.2/32")},
		DNS:        []netip.Addr{netip.MustParseAddr("10.99.0.1")},
		Peers: []wgPeer{{
			PublicKey:  srvPub,
			AllowedIPs: []netip.Prefix{netip.MustParsePrefix("10.99.0.1/32")},
			Endpoint:   fmt.Sprintf("127.0.0.1:%d", srv.Port()),
			Keepalive:  1,
		}},
	})
	if err != nil {
		srv.Close()
	}
	require.NoError(t, err)
	assert.False(t, cli.Listening())

	return srv, cli
}

// wgTestFreeAddr reserves and releases an addr on localhost.
func wgTestFreeAddr(t *testing.T, network string) netip.AddrPort {
	t.Helper()

	if network == "udp" {
		c, err := net.ListenPacket("udp", "127.0.0.1:0")
		require.NoError(t, err)
		defer c.Close()

		return c.LocalAddr().(*net.UDPAddr).AddrPort()
	}

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	defer ln.Close()

	return ln.Addr().(*net.TCPAddr).AddrPort()
}

// wgTestKeys returns base64 private, public, and preshared keys.
func wgTestKeys(t *testing.T) (priv, pub, psk string) {
	t.Helper()

	k, err := ecdh.X25519().GenerateKey(crand.Reader)
	require.NoError(t, err)
	pskRaw := make([]byte, 32)
	_, err = crand.Read(pskRaw)
	require.NoError(t, err)

	return base64.StdEncoding.EncodeToString(k.Bytes()),
		base64.StdEncoding.EncodeToString(k.PublicKey().Bytes()),
		base64.StdEncoding.EncodeToString(pskRaw)
}

func wgTestHex(t *testing.T, key string) string {
	t.Helper()

	raw, err := base64.StdEncoding.DecodeString(key)
	require.NoError(t, err)

	return hex.EncodeToString(raw)
}

func wgTestEcho(ln net.Listener) {
	for {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		go func() {
			defer c.Close()
			_, _ = io.Copy(c, c)
		}()
	}
}

func wgTestEchoRoundtrip(t *testing.T, conn net.Conn, msg string) string {
	t.Helper()

	require.NoError(t, conn.SetDeadline(time.Now().Add(5*time.Second)))
	_, err := conn.Write([]byte(msg))
	require.NoError(t, err)

	buf := make([]byte, len(msg))
	_, err = io.ReadFull(conn, buf)
	require.NoError(t, err)

	return string(buf)
}

func TestWgStates(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	_, srvPub, _ := wgTestKeys(t)
	cliPriv, _, _ := wgTestKeys(t)
	conf := wgTestWriteConf(t, "wg.conf", wgTestClientConf(
		cliPriv, srvPub, "127.0.0.1:51820", "10.99.0.1/32", 25))

	r, err := New(ctx, types.CliArgs{
		Dir: t.TempDir(),
		Wg:  &types.ArgsWireGuard{ConfigFiles: []string{conf}},
	})
	require.NoError(t, err)
	r.Start(nil)
	defer amhelp.Dispose(r.Mach)

	amhelpt.WaitForAll(t, "wg connected", ctx, 5*time.Second,
		r.Mach.When1(ssR.Wireguard.Connected, ctx))
	assert.True(t, r.wg.Active())

	r.Stop(nil)
	amhelpt.WaitForAll(t, "wg disconnected", ctx, 5*time.Second,
		r.Mach.When1(ssR.Wireguard.Disconnected, ctx))
	assert.False(t, r.wg.Active())
}

func TestWgFailover(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping a WireGuard failover test in short mode")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	defer cancel()

	srvPriv, srvPub, _ := wgTestKeys(t)
	cliPriv, cliPub, _ := wgTestKeys(t)
	srv := wgTestServer(t, srvPriv, cliPub, "10.99.0.2/32")
	defer srv.Close()

	// a dead endpoint followed by a live one
	dead := wgTestFreeAddr(t, "udp")
	confA := wgTestWriteConf(t, "a.conf", wgTestClientConf(
		cliPriv, srvPub, dead.String(), "10.99.0.1/32", 1))
	live := fmt.Sprintf("127.0.0.1:%d", srv.Port())
	confB := wgTestWriteConf(t, "b.conf", wgTestClientConf(
		cliPriv, srvPub, live, "10.99.0.1/32", 1))

	r, err := New(ctx, types.CliArgs{
		Dir: t.TempDir(),
		Wg: &types.ArgsWireGuard{
			ConfigFiles:     []string{confA, confB},
			EndpointTimeout: 300 * time.Millisecond,
			DeadTimeout:     300 * time.Millisecond,
		},
	})
	require.NoError(t, err)
	r.Start(nil)
	defer amhelp.Dispose(r.Mach)
	amhelpt.WaitForAll(t, "wg connected", ctx, 5*time.Second,
		r.Mach.When1(ssR.Wireguard.Connected, ctx))

	addr := "10.99.0.1:8080"
	ln, err := (&Relay{wg: srv}).Listen(ctx, "tcp", addr)
	require.NoError(t, err)
	defer ln.Close()
	go wgTestEcho(ln)

	// keep dialing to mark the tunnel as used
	go wgTestDialLoop(ctx, r, addr)

	// wait for the fallback config to become connected
	require.Eventually(t, func() bool {
		return r.wg.CurrentFile() == confB &&
			r.Mach.Is1(ssR.Wireguard.Connected) &&
			r.Mach.Tick(ssR.Wireguard.Connected) > 1
	}, 10*time.Second, 50*time.Millisecond)

	// the fallback works
	conn, err := r.Dial(ctx, "tcp", addr)
	require.NoError(t, err)
	defer conn.Close()
	assert.Equal(t, "wf", wgTestEchoRoundtrip(t, conn, "wf"))
}

func TestWgEstablishedFailover(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping a WireGuard failover test in short mode")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	defer cancel()

	srvAPriv, srvAPub, _ := wgTestKeys(t)
	srvBPriv, srvBPub, _ := wgTestKeys(t)
	cliPriv, cliPub, _ := wgTestKeys(t)
	srvA := wgTestServer(t, srvAPriv, cliPub, "10.99.0.2/32")
	defer srvA.Close()
	srvB := wgTestServer(t, srvBPriv, cliPub, "10.99.0.2/32")
	defer srvB.Close()

	confA := wgTestWriteConf(t, "a.conf", wgTestClientConf(
		cliPriv, srvAPub, fmt.Sprintf("127.0.0.1:%d", srvA.Port()),
		"10.99.0.1/32", 1))
	confB := wgTestWriteConf(t, "b.conf", wgTestClientConf(
		cliPriv, srvBPub, fmt.Sprintf("127.0.0.1:%d", srvB.Port()),
		"10.99.0.1/32", 1))

	r, err := New(ctx, types.CliArgs{
		Dir: t.TempDir(),
		Wg: &types.ArgsWireGuard{
			ConfigFiles:     []string{confA, confB},
			EndpointTimeout: 300 * time.Millisecond,
			DeadTimeout:     300 * time.Millisecond,
		},
	})
	require.NoError(t, err)
	r.Start(nil)
	defer amhelp.Dispose(r.Mach)
	amhelpt.WaitForAll(t, "wg connected", ctx, 5*time.Second,
		r.Mach.When1(ssR.Wireguard.Connected, ctx))

	addr := "10.99.0.1:8081"
	lnA, err := (&Relay{wg: srvA}).Listen(ctx, "tcp", addr)
	require.NoError(t, err)
	go wgTestEcho(lnA)

	// establish the tunnel
	conn, err := r.Dial(ctx, "tcp", addr)
	require.NoError(t, err)
	assert.Equal(t, "up", wgTestEchoRoundtrip(t, conn, "up"))
	_ = conn.Close()

	// kill the established server, keep using the tunnel
	_ = lnA.Close()
	srvA.Close()
	go wgTestDialLoop(ctx, r, addr)

	require.Eventually(t, func() bool {
		return r.wg.CurrentFile() == confB &&
			r.Mach.Is1(ssR.Wireguard.Connected) &&
			r.Mach.Tick(ssR.Wireguard.Connected) > 1
	}, 15*time.Second, 50*time.Millisecond)

	// the fallback works
	lnB, err := (&Relay{wg: srvB}).Listen(ctx, "tcp", addr)
	require.NoError(t, err)
	defer lnB.Close()
	go wgTestEcho(lnB)

	conn, err = r.Dial(ctx, "tcp", addr)
	require.NoError(t, err)
	defer conn.Close()
	assert.Equal(t, "up2", wgTestEchoRoundtrip(t, conn, "up2"))
}

func TestWgFallbackValidation(t *testing.T) {
	priv, pub, _ := wgTestKeys(t)
	conf := func(addr string) string {
		return wgTestWriteConf(t, "wg.conf", fmt.Sprintf(`
[Interface]
PrivateKey = %s
Address = %s

[Peer]
PublicKey = %s
AllowedIPs = 10.99.0.1/32
Endpoint = 127.0.0.1:51820
`, priv, addr, pub))
	}

	// different [Interface] Address
	_, err := NewWireGuard([]string{
		conf("10.99.0.2/32"),
		conf("10.99.0.3/32"),
	}, 0, 0, nil)
	assert.Error(t, err)

	// a listening config can't be a fallback
	listen := wgTestWriteConf(t, "wg.conf", fmt.Sprintf(`
[Interface]
PrivateKey = %s
Address = 10.99.0.1/24
ListenPort = 51820

[Peer]
PublicKey = %s
AllowedIPs = 10.99.0.2/32
`, priv, pub))
	_, err = NewWireGuard([]string{
		listen,
		conf("10.99.0.2/32"),
	}, 0, 0, nil)
	assert.Error(t, err)
}

func TestWgUdp(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping a WireGuard UDP test in short mode")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	srv, cli := wgTestPair(t)
	defer srv.Close()
	defer cli.Close()

	relaySrv := &Relay{wg: srv}
	relayCli := &Relay{wg: cli}

	ln, err := relaySrv.ListenPacket(ctx, "10.99.0.1:9090")
	require.NoError(t, err)
	defer ln.Close()

	// echo a single packet
	go func() {
		buf := make([]byte, 64)
		n, addr, err := ln.ReadFrom(buf)
		if err == nil {
			_, _ = ln.WriteTo(buf[:n], addr)
		}
	}()

	conn, err := relayCli.Dial(ctx, "udp", "10.99.0.1:9090")
	require.NoError(t, err)
	defer conn.Close()

	require.NoError(t, conn.SetDeadline(time.Now().Add(5*time.Second)))
	_, err = conn.Write([]byte("udp"))
	require.NoError(t, err)

	buf := make([]byte, 64)
	n, err := conn.Read(buf)
	require.NoError(t, err)
	assert.Equal(t, "udp", string(buf[:n]))
}

// wgTestServer creates a listening WireGuard endpoint.
func wgTestServer(t *testing.T, priv, peerPub, peerIP string) *WireGuard {
	t.Helper()

	srv, err := newWireGuard(&wgConfig{
		PrivateKey:    priv,
		Addresses:     []netip.Prefix{netip.MustParsePrefix("10.99.0.1/24")},
		HasListenPort: true,
		ListenPort:    0, // random
		Peers: []wgPeer{{
			PublicKey:  peerPub,
			AllowedIPs: []netip.Prefix{netip.MustParsePrefix(peerIP)},
		}},
	})
	require.NoError(t, err)

	return srv
}

// wgTestClientConf renders a client config.
func wgTestClientConf(
	priv, srvPub, endpoint, allowedIP string, keepalive int,
) string {
	return fmt.Sprintf(`
[Interface]
PrivateKey = %s
Address = 10.99.0.2/32

[Peer]
PublicKey = %s
AllowedIPs = %s
Endpoint = %s
PersistentKeepalive = %d
`, priv, srvPub, allowedIP, endpoint, keepalive)
}

// wgTestWriteConf writes a config file into a temp dir.
func wgTestWriteConf(t *testing.T, name, contents string) string {
	t.Helper()

	path := filepath.Join(t.TempDir(), name)
	require.NoError(t, os.WriteFile(path, []byte(contents), 0o644))

	return path
}

// wgTestDialLoop keeps dialing to mark the tunnel as used.
func wgTestDialLoop(ctx context.Context, r *Relay, addr string) {
	for ctx.Err() == nil {
		dctx, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
		conn, err := r.Dial(dctx, "tcp", addr)
		cancel()
		if err == nil {
			_ = conn.Close()
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
}
