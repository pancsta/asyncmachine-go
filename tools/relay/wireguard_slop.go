package relay

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"golang.zx2c4.com/wireguard/conn"
	"golang.zx2c4.com/wireguard/device"
	"golang.zx2c4.com/wireguard/tun/netstack"
)

const (
	wgDefaultMTU            = 1420
	wgLogPrefix             = "(wg) "
	wgDefaultStartupTimeout = 10 * time.Second
	wgDefaultDeadTimeout    = 180 * time.Second
	wgDefaultPoll           = 5 * time.Second
)

// WireGuard is an in-process userspace WireGuard manager. It has a single
// active endpoint at a time and can fall back to other configs.
type WireGuard struct {
	cfgFiles []string
	cfgs     []*wgConfig
	// idx is the current config index
	idx int

	// startupTimeout is the initial handshake timeout
	startupTimeout time.Duration
	// deadTimeout is the no-handshake timeout of an established tunnel
	deadTimeout time.Duration
	out         func(string, ...any)

	mu   sync.RWMutex
	dev  *device.Device
	net  *netstack.Net
	cfg  *wgConfig
	port int

	// used counts WG-bound conns and listeners
	used atomic.Uint64
}

// NewWireGuard parses wg-quick config files and starts the first usable
// endpoint. The first config is the primary one, the rest are fallbacks.
func NewWireGuard(
	configFiles []string, startupTimeout, deadTimeout time.Duration,
	out func(string, ...any),
) (*WireGuard, error) {
	if len(configFiles) == 0 {
		return nil, errors.New("wireguard: no config files")
	}
	if startupTimeout <= 0 {
		startupTimeout = wgDefaultStartupTimeout
	}
	if deadTimeout <= 0 {
		deadTimeout = wgDefaultDeadTimeout
	}

	w := &WireGuard{
		cfgFiles:       configFiles,
		startupTimeout: startupTimeout,
		deadTimeout:    deadTimeout,
		out:            out,
	}
	for _, file := range configFiles {
		f, err := os.Open(file)
		if err != nil {
			return nil, fmt.Errorf("wireguard config: %w", err)
		}
		cfg, err := parseWgConfig(f)
		f.Close()
		if err != nil {
			return nil, fmt.Errorf("wireguard config %s: %w", file, err)
		}
		w.cfgs = append(w.cfgs, cfg)
	}
	if err := w.validateFallbacks(); err != nil {
		return nil, err
	}

	// start the first config which can create a device
	var lastErr error
	for i := range w.cfgs {
		w.idx = i
		if err := w.activate(nil, i); err != nil {
			lastErr = err
			continue
		}
		if out != nil {
			out("WireGuard %s\n", w)
		}
		return w, nil
	}

	return nil, fmt.Errorf("wireguard: %w", lastErr)
}

// newWireGuard creates a single-config manager, used by tests.
func newWireGuard(cfg *wgConfig) (*WireGuard, error) {
	w := &WireGuard{
		cfgFiles:       []string{"test"},
		cfgs:           []*wgConfig{cfg},
		startupTimeout: wgDefaultStartupTimeout,
		deadTimeout:    wgDefaultDeadTimeout,
	}
	if err := w.activate(nil, 0); err != nil {
		return nil, err
	}

	return w, nil
}

// validateFallbacks checks that all fallback configs are client configs of the
// same virtual network.
func (w *WireGuard) validateFallbacks() error {
	if len(w.cfgs) < 2 {
		return nil
	}
	first := w.cfgs[0]
	if first.listening() {
		// fallbacks are only for client configs
		return fmt.Errorf("wireguard: config %s must be a client config",
			w.cfgFiles[0])
	}

	for i, cfg := range w.cfgs[1:] {
		file := w.cfgFiles[i+1]
		if cfg.listening() {
			return fmt.Errorf("wireguard: config %s must be a client config", file)
		}
		if !sameWgAddrs(first.Addresses, cfg.Addresses) {
			return fmt.Errorf(
				"wireguard: config %s must allocate the same [Interface] Address "+
					"as %s", file, w.cfgFiles[0])
		}
	}

	return nil
}

// activate creates a device for the config at idx and swaps it in.
func (w *WireGuard) activate(ctx context.Context, idx int) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if ctx.Err() != nil {
		return ctx.Err() // expired
	}

	cfg := w.cfgs[idx]
	dev, tnet, port, err := startWgDevice(cfg)
	if err != nil {
		return err
	}
	if ctx.Err() != nil {
		dev.Close()
		return ctx.Err() // expired
	}

	w.mu.Lock()
	oldDev := w.dev
	w.dev, w.net, w.cfg, w.port = dev, tnet, cfg, port
	w.idx = idx
	w.mu.Unlock()

	if oldDev != nil {
		oldDev.Close()
	}

	return nil
}

// startWgDevice creates and starts a userspace WireGuard device.
func startWgDevice(cfg *wgConfig) (
	*device.Device, *netstack.Net, int, error,
) {
	addrs := make([]netip.Addr, len(cfg.Addresses))
	for i, p := range cfg.Addresses {
		addrs[i] = p.Addr()
	}

	mtu := cfg.MTU
	if mtu <= 0 {
		mtu = wgDefaultMTU
	}
	tunDev, tnet, err := netstack.CreateNetTUN(addrs, cfg.DNS, mtu)
	if err != nil {
		return nil, nil, 0, fmt.Errorf("wireguard netstack: %w", err)
	}

	dev := device.NewDevice(tunDev, conn.NewDefaultBind(),
		device.NewLogger(device.LogLevelError, wgLogPrefix))
	uapi, err := cfg.uapi()
	if err != nil {
		dev.Close()
		return nil, nil, 0, err
	}
	if err := dev.IpcSet(uapi); err != nil {
		dev.Close()
		return nil, nil, 0, fmt.Errorf("wireguard ipc: %w", err)
	}
	if err := dev.Up(); err != nil {
		dev.Close()
		return nil, nil, 0, fmt.Errorf("wireguard up: %w", err)
	}

	port := 0
	out, err := dev.IpcGet()
	if err == nil {
		for line := range strings.SplitSeq(out, "\n") {
			if v, ok := strings.CutPrefix(line, "listen_port="); ok {
				port, _ = strconv.Atoi(strings.TrimSpace(v))
				break
			}
		}
	}

	return dev, tnet, port, nil
}

// Close stops the active WireGuard endpoint.
func (w *WireGuard) Close() {
	w.mu.Lock()
	dev := w.dev
	w.dev, w.net, w.cfg = nil, nil, nil
	w.mu.Unlock()

	if dev != nil {
		dev.Close()
	}
}

// Listening reports whether the active config listens for incoming conns.
func (w *WireGuard) Listening() bool {
	w.mu.RLock()
	defer w.mu.RUnlock()

	return w.cfg != nil && w.cfg.listening()
}

// Port returns the UDP port of the active endpoint.
func (w *WireGuard) Port() int {
	w.mu.RLock()
	defer w.mu.RUnlock()

	return w.port
}

// Active reports whether an endpoint is up.
func (w *WireGuard) Active() bool {
	w.mu.RLock()
	defer w.mu.RUnlock()

	return w.net != nil
}

// HasFallbacks reports whether more than one config is available.
func (w *WireGuard) HasFallbacks() bool {
	return len(w.cfgs) > 1
}

// NeedsActivate reports whether the current config is not active.
func (w *WireGuard) NeedsActivate() bool {
	w.mu.RLock()
	defer w.mu.RUnlock()

	return w.net == nil || w.cfg != w.cfgs[w.idx]
}

// Next advances to the next config, wrapping around.
func (w *WireGuard) Next() bool {
	if len(w.cfgs) < 2 {
		return false
	}

	w.mu.Lock()
	w.idx = (w.idx + 1) % len(w.cfgs)
	w.mu.Unlock()

	return true
}

// CurrentFile returns the config file of the current config.
func (w *WireGuard) CurrentFile() string {
	w.mu.RLock()
	defer w.mu.RUnlock()

	return w.cfgFiles[w.idx]
}

// Activate starts the current config and swaps it in.
func (w *WireGuard) Activate(ctx context.Context) error {
	w.mu.RLock()
	idx := w.idx
	w.mu.RUnlock()

	return w.activate(ctx, idx)
}

// StartupTimeout returns the initial handshake timeout.
func (w *WireGuard) StartupTimeout() time.Duration {
	return w.startupTimeout
}

// Keepalive returns the smallest positive keepalive of the active config.
func (w *WireGuard) Keepalive() time.Duration {
	w.mu.RLock()
	cfg := w.cfg
	w.mu.RUnlock()
	if cfg == nil {
		return 0
	}

	var minKeep time.Duration
	for _, peer := range cfg.Peers {
		if peer.Keepalive <= 0 {
			continue
		}
		keep := time.Duration(peer.Keepalive) * time.Second
		if minKeep == 0 || keep < minKeep {
			minKeep = keep
		}
	}

	return minKeep
}

// PollInterval returns the handshake polling interval, respecting keepalive.
func (w *WireGuard) PollInterval() time.Duration {
	if keep := w.Keepalive(); keep > 0 {
		return keep
	}

	return wgDefaultPoll
}

// DeadTimeout returns the timeout for an established tunnel without a new
// handshake. Defaults to WireGuard's REJECT_AFTER_TIME.
func (w *WireGuard) DeadTimeout() time.Duration {
	return w.deadTimeout
}

// Stats returns the last handshake time and traffic counters of the active
// endpoint.
func (w *WireGuard) Stats() (handshake time.Time, rx, tx uint64) {
	w.mu.RLock()
	dev := w.dev
	w.mu.RUnlock()
	if dev == nil {
		return
	}
	out, err := dev.IpcGet()
	if err != nil {
		return
	}

	for line := range strings.SplitSeq(out, "\n") {
		if v, ok := strings.CutPrefix(line, "last_handshake_time_sec="); ok {
			sec, _ := strconv.ParseInt(strings.TrimSpace(v), 10, 64)
			if sec > 0 {
				hs := time.Unix(sec, 0)
				if hs.After(handshake) {
					handshake = hs
				}
			}
		} else if v, ok := strings.CutPrefix(line, "rx_bytes="); ok {
			n, _ := strconv.ParseUint(strings.TrimSpace(v), 10, 64)
			rx += n
		} else if v, ok := strings.CutPrefix(line, "tx_bytes="); ok {
			n, _ := strconv.ParseUint(strings.TrimSpace(v), 10, 64)
			tx += n
		}
	}

	return
}

// Used returns the number of WG-bound conns and listeners so far.
func (w *WireGuard) Used() uint64 {
	return w.used.Load()
}

func (w *WireGuard) String() string {
	w.mu.RLock()
	cfg, port := w.cfg, w.port
	w.mu.RUnlock()
	if cfg == nil {
		return "stopped"
	}

	if cfg.listening() {
		return fmt.Sprintf("listening on udp :%d, %d address(es), %d peer(s)",
			port, len(cfg.Addresses), len(cfg.Peers))
	}

	return fmt.Sprintf("client, %d address(es), %d peer(s)",
		len(cfg.Addresses), len(cfg.Peers))
}

// Dial dials addr via the WireGuard tunnel if it belongs to the virtual
// network, or via the OS stack otherwise.
func (w *WireGuard) Dial(
	ctx context.Context, network, addr string,
) (net.Conn, error) {
	cfg, tnet := w.current()
	if tnet == nil || !matchDialCfg(ctx, cfg, tnet, addr) {
		var d net.Dialer
		return d.DialContext(ctx, network, addr)
	}

	w.used.Add(1)
	return tnet.DialContext(ctx, network, addr)
}

// Listen listens on addr via the WireGuard tunnel if it's a local address of
// the virtual network, or via the OS stack otherwise.
func (w *WireGuard) Listen(
	ctx context.Context, network, addr string,
) (net.Listener, error) {
	cfg, tnet := w.current()
	if tnet == nil || !matchListenCfg(ctx, cfg, tnet, addr) {
		return listenTCP(ctx, network, addr)
	}

	ip, port, err := listenAddr(ctx, cfg, tnet, addr)
	if err != nil {
		return nil, err
	}
	w.used.Add(1)

	return tnet.ListenTCP(&net.TCPAddr{
		IP:   net.IP(ip.AsSlice()),
		Port: port,
		Zone: ip.Zone(),
	})
}

// ListenPacket creates a packet conn, via WireGuard for addrs from its virtual
// network, or via the OS stack otherwise.
func (w *WireGuard) ListenPacket(
	ctx context.Context, addr string,
) (net.PacketConn, error) {
	cfg, tnet := w.current()
	if tnet == nil || !matchListenCfg(ctx, cfg, tnet, addr) {
		var lc net.ListenConfig
		return lc.ListenPacket(ctx, "udp", addr)
	}

	ip, port, err := listenAddr(ctx, cfg, tnet, addr)
	if err != nil {
		return nil, err
	}
	w.used.Add(1)

	return tnet.ListenUDPAddrPort(netip.AddrPortFrom(ip, uint16(port)))
}

// current returns the active config and netstack.
func (w *WireGuard) current() (*wgConfig, *netstack.Net) {
	w.mu.RLock()
	defer w.mu.RUnlock()

	return w.cfg, w.net
}

// listenAddr resolves a local listen addr of the virtual network.
func listenAddr(
	ctx context.Context, cfg *wgConfig, tnet *netstack.Net, addr string,
) (netip.Addr, int, error) {
	host, portStr, err := net.SplitHostPort(addr)
	if err != nil {
		return netip.Addr{}, 0, err
	}
	ip, err := netip.ParseAddr(strings.Trim(host, "[]"))
	if err != nil {
		// a hostname resolved to a local address via the WG DNS
		ip = localIPCfg(ctx, cfg, tnet, addr)
		if !ip.IsValid() {
			return netip.Addr{}, 0, fmt.Errorf(
				"wireguard: cannot resolve %s", addr)
		}
	}
	port, err := strconv.Atoi(portStr)
	if err != nil || port < 0 || port > 65535 {
		return netip.Addr{}, 0, fmt.Errorf("wireguard: invalid port in %s", addr)
	}

	return ip, port, nil
}

// matchDialCfg reports whether addr routes through the virtual network - either
// its own addresses or the peers' allowed IPs.
func matchDialCfg(
	ctx context.Context, cfg *wgConfig, tnet *netstack.Net, addr string,
) bool {
	if cfg == nil {
		return false
	}
	for _, ip := range hostIPs(ctx, cfg, tnet, addr) {
		if skipIP(ip) {
			continue
		}
		for _, p := range cfg.Addresses {
			if p.Contains(ip) {
				return true
			}
		}
		for _, peer := range cfg.Peers {
			for _, p := range peer.AllowedIPs {
				if p.Contains(ip) {
					return true
				}
			}
		}
	}

	return false
}

// matchListenCfg reports whether addr is a local address of the virtual
// network.
func matchListenCfg(
	ctx context.Context, cfg *wgConfig, tnet *netstack.Net, addr string,
) bool {
	return localIPCfg(ctx, cfg, tnet, addr).IsValid()
}

// localIPCfg returns the IP of addr's host if it's a local address of the
// virtual network, resolving hostnames via the WG DNS.
func localIPCfg(
	ctx context.Context, cfg *wgConfig, tnet *netstack.Net, addr string,
) netip.Addr {
	if cfg == nil {
		return netip.Addr{}
	}
	for _, ip := range hostIPs(ctx, cfg, tnet, addr) {
		if skipIP(ip) {
			continue
		}
		for _, p := range cfg.Addresses {
			if p.Addr() == ip {
				return ip
			}
		}
	}

	return netip.Addr{}
}

// hostIPs returns the IPs of addr's host, resolving hostnames via the WG DNS.
func hostIPs(
	ctx context.Context, cfg *wgConfig, tnet *netstack.Net, addr string,
) []netip.Addr {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		host = addr
	}
	host = strings.Trim(host, "[]")

	if ip, err := netip.ParseAddr(host); err == nil {
		return []netip.Addr{ip}
	}
	// never resolve localhost via the tunnel DNS
	if host == "localhost" || strings.HasSuffix(host, ".localhost") {
		return nil
	}
	if tnet == nil || len(cfg.DNS) == 0 {
		return nil
	}

	// don't block conns on an unreachable DNS server
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	ss, err := tnet.LookupContextHost(ctx, host)
	if err != nil {
		return nil
	}
	ips := make([]netip.Addr, 0, len(ss))
	for _, s := range ss {
		if ip, err := netip.ParseAddr(s); err == nil {
			ips = append(ips, ip)
		}
	}

	return ips
}

// skipIP excludes IPs never routed via the virtual network.
func skipIP(ip netip.Addr) bool {
	return !ip.IsValid() || ip.IsLoopback() || ip.IsUnspecified()
}

// ///// ///// /////

// ///// CONFIG

// ///// ///// /////

// wgConfig is a wg-quick style WireGuard config.
type wgConfig struct {
	PrivateKey    string
	Addresses     []netip.Prefix
	ListenPort    int
	HasListenPort bool
	DNS           []netip.Addr
	MTU           int
	Peers         []wgPeer
}

type wgPeer struct {
	PublicKey    string
	PresharedKey string
	AllowedIPs   []netip.Prefix
	Endpoint     string
	Keepalive    int
}

// listening reports whether the config listens for incoming WireGuard conns.
func (c *wgConfig) listening() bool {
	return c.HasListenPort && len(c.Addresses) > 0
}

// parseWgConfig parses a wg-quick style config.
func parseWgConfig(r io.Reader) (*wgConfig, error) {
	cfg := &wgConfig{}
	var peer *wgPeer

	sc := bufio.NewScanner(r)
	for lineNo := 1; sc.Scan(); lineNo++ {
		line := strings.TrimSpace(sc.Text())
		if i := strings.IndexByte(line, '#'); i != -1 {
			line = strings.TrimSpace(line[:i])
		}
		if line == "" || strings.HasPrefix(line, ";") {
			continue
		}

		// section
		if strings.HasPrefix(line, "[") && strings.HasSuffix(line, "]") {
			switch strings.ToLower(strings.TrimSpace(line[1 : len(line)-1])) {
			case "interface":
				peer = nil
			case "peer":
				cfg.Peers = append(cfg.Peers, wgPeer{})
				peer = &cfg.Peers[len(cfg.Peers)-1]
			default:
				return nil, fmt.Errorf("line %d: unknown section %s", lineNo, line)
			}
			continue
		}

		key, val, ok := strings.Cut(line, "=")
		if !ok {
			return nil, fmt.Errorf("line %d: invalid line %q", lineNo, line)
		}
		key = strings.ToLower(strings.TrimSpace(key))
		val = strings.TrimSpace(val)

		var err error
		if peer == nil {
			err = cfg.parseInterfaceKey(key, val)
		} else {
			err = peer.parseKey(key, val)
		}
		if err != nil {
			return nil, fmt.Errorf("line %d: %w", lineNo, err)
		}
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}

	// validate
	if cfg.PrivateKey == "" {
		return nil, errors.New("missing [Interface] PrivateKey")
	}
	if _, err := wgKeyHex(cfg.PrivateKey); err != nil {
		return nil, fmt.Errorf("invalid PrivateKey: %w", err)
	}
	if len(cfg.Addresses) == 0 {
		return nil, errors.New("missing [Interface] Address")
	}
	if cfg.MTU <= 0 {
		cfg.MTU = wgDefaultMTU
	}
	for i := range cfg.Peers {
		p := &cfg.Peers[i]
		if p.PublicKey == "" {
			return nil, fmt.Errorf("missing [Peer] PublicKey (peer %d)", i+1)
		}
		if _, err := wgKeyHex(p.PublicKey); err != nil {
			return nil, fmt.Errorf("invalid PublicKey (peer %d): %w", i+1, err)
		}
		if p.PresharedKey != "" {
			if _, err := wgKeyHex(p.PresharedKey); err != nil {
				return nil, fmt.Errorf("invalid PresharedKey (peer %d): %w", i+1, err)
			}
		}
	}

	return cfg, nil
}

func (c *wgConfig) parseInterfaceKey(key, val string) error {
	switch key {
	case "privatekey":
		c.PrivateKey = val
	case "address":
		ps, err := parseWgPrefixes(val)
		if err != nil {
			return err
		}
		c.Addresses = ps
	case "listenport":
		p, err := strconv.Atoi(val)
		if err != nil || p < 0 || p > 65535 {
			return fmt.Errorf("invalid ListenPort %q", val)
		}
		c.ListenPort = p
		c.HasListenPort = true
	case "dns":
		as, err := parseWgAddrs(val)
		if err != nil {
			return err
		}
		c.DNS = as
	case "mtu":
		mtu, err := strconv.Atoi(val)
		if err != nil || mtu <= 0 {
			return fmt.Errorf("invalid MTU %q", val)
		}
		c.MTU = mtu
	}

	return nil
}

func (p *wgPeer) parseKey(key, val string) error {
	switch key {
	case "publickey":
		p.PublicKey = val
	case "presharedkey":
		p.PresharedKey = val
	case "allowedips":
		ps, err := parseWgPrefixes(val)
		if err != nil {
			return err
		}
		p.AllowedIPs = ps
	case "endpoint":
		p.Endpoint = val
	case "persistentkeepalive":
		n, err := strconv.Atoi(val)
		if err != nil || n < 0 {
			return fmt.Errorf("invalid PersistentKeepalive %q", val)
		}
		p.Keepalive = n
	}

	return nil
}

// uapi renders the config as a WireGuard UAPI string.
func (c *wgConfig) uapi() (string, error) {
	priv, err := wgKeyHex(c.PrivateKey)
	if err != nil {
		return "", err
	}

	// UAPI is line based, without empty lines (they terminate the op)
	var b strings.Builder
	b.WriteString("private_key=" + priv + "\n")
	if c.HasListenPort {
		fmt.Fprintf(&b, "listen_port=%d\n", c.ListenPort)
	}

	for _, p := range c.Peers {
		pub, err := wgKeyHex(p.PublicKey)
		if err != nil {
			return "", err
		}
		b.WriteString("public_key=" + pub + "\n")

		if p.PresharedKey != "" {
			psk, err := wgKeyHex(p.PresharedKey)
			if err != nil {
				return "", err
			}
			b.WriteString("preshared_key=" + psk + "\n")
		}
		for _, ip := range p.AllowedIPs {
			b.WriteString("allowed_ip=" + ip.String() + "\n")
		}
		if p.Endpoint != "" {
			b.WriteString("endpoint=" + p.Endpoint + "\n")
		}
		if p.Keepalive > 0 {
			fmt.Fprintf(&b, "persistent_keepalive_interval=%d\n", p.Keepalive)
		}
	}

	return b.String(), nil
}

// sameWgAddrs compares two sets of interface addresses.
func sameWgAddrs(a, b []netip.Prefix) bool {
	if len(a) != len(b) {
		return false
	}
	set := make(map[netip.Prefix]struct{}, len(a))
	for _, p := range a {
		set[p] = struct{}{}
	}
	for _, p := range b {
		if _, ok := set[p]; !ok {
			return false
		}
	}

	return true
}

// ///// ///// /////

// ///// UTILS

// ///// ///// /////

// parseWgPrefixes parses a comma separated list of CIDRs (or bare IPs).
func parseWgPrefixes(val string) ([]netip.Prefix, error) {
	var out []netip.Prefix
	for s := range strings.SplitSeq(val, ",") {
		s = strings.TrimSpace(s)
		if s == "" {
			continue
		}
		if p, err := netip.ParsePrefix(s); err == nil {
			out = append(out, p)
			continue
		}
		ip, err := netip.ParseAddr(s)
		if err != nil {
			return nil, fmt.Errorf("invalid IP %q", s)
		}
		out = append(out, netip.PrefixFrom(ip, ip.BitLen()))
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("empty value %q", val)
	}

	return out, nil
}

// parseWgAddrs parses a comma separated list of IPs.
func parseWgAddrs(val string) ([]netip.Addr, error) {
	var out []netip.Addr
	for s := range strings.SplitSeq(val, ",") {
		s = strings.TrimSpace(s)
		if s == "" {
			continue
		}
		ip, err := netip.ParseAddr(s)
		if err != nil {
			return nil, fmt.Errorf("invalid IP %q", s)
		}
		out = append(out, ip)
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("empty value %q", val)
	}

	return out, nil
}

// wgKeyHex converts a base64 WireGuard key into UAPI's hex format.
func wgKeyHex(key string) (string, error) {
	raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(key))
	if err != nil {
		return "", err
	}
	if len(raw) != 32 {
		return "", fmt.Errorf("invalid key length %d", len(raw))
	}

	return hex.EncodeToString(raw), nil
}

// listenTCP is the default OS TCP listener factory.
func listenTCP(
	ctx context.Context, network, addr string,
) (net.Listener, error) {
	var lc net.ListenConfig
	return lc.Listen(ctx, network, addr)
}
