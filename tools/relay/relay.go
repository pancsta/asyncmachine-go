package relay

import (
	"context"
	"database/sql"
	"encoding/gob"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/andybalholm/brotli"
	"github.com/coder/websocket"
	"github.com/joho/godotenv"
	"github.com/soheilhy/cmux"
	"github.com/teivah/onecontext"
	"gopkg.in/yaml.v3"
	"gorm.io/gorm"

	amgraph "github.com/pancsta/asyncmachine-go/pkg/graph"
	"github.com/pancsta/asyncmachine-go/pkg/graph/gql"
	amhelp "github.com/pancsta/asyncmachine-go/pkg/helpers"
	amhist "github.com/pancsta/asyncmachine-go/pkg/history"
	amhistgorm "github.com/pancsta/asyncmachine-go/pkg/history/gorm"
	amgrpc "github.com/pancsta/asyncmachine-go/pkg/integrations/grpc"
	amrest "github.com/pancsta/asyncmachine-go/pkg/integrations/rest"
	am "github.com/pancsta/asyncmachine-go/pkg/machine"
	arpc "github.com/pancsta/asyncmachine-go/pkg/rpc"
	ssrpc "github.com/pancsta/asyncmachine-go/pkg/rpc/states"
	ssam "github.com/pancsta/asyncmachine-go/pkg/states"
	"github.com/pancsta/asyncmachine-go/pkg/telemetry/dbg"
	"github.com/pancsta/asyncmachine-go/tools/debugger/server"
	typesdbg "github.com/pancsta/asyncmachine-go/tools/debugger/types"
	"github.com/pancsta/asyncmachine-go/tools/relay/states"
	"github.com/pancsta/asyncmachine-go/tools/relay/types"
)

var (
	ssR  = states.RelayStates
	ssT  = states.WsTcpTunStates
	Pass = am.Pass
)

// TagRelay is added to every relay state machine.
var TagRelay = "relay"

type A = types.A

// ListenFunc creates a TCP listener, optionally via WireGuard. TODO move
type ListenFunc func(
	ctx context.Context, network, addr string,
) (net.Listener, error)

type Relay struct {
	Mach    *am.Machine
	Args    types.CliArgs
	HttpMux *http.ServeMux

	AllowedPubKeys atomic.Pointer[[]string]
	AllowedMachIds atomic.Pointer[[]string]

	// WS TCP tunnels
	wsTcpTuns map[string]*WsTcpTun
	// counter of WS TCP tunnels
	cWsTcpTuns int
	dbgClients map[string]*server.Client
	// aRPC client of the arpc-to-dbg command
	arpcClient *arpc.Client
	out        types.OutputFunc
	lastExport time.Time
	http       *http.Server
	httpAddr   string
	rest       *amrest.Server
	grpc       *amgrpc.Server
	netGraph   *amgraph.NetworkGraph
	histGraph  *amgraph.HistoryGraph
	histDbs    []*gorm.DB
	histSqlDbs []*sql.DB
	// in-process userspace WireGuard tunnel (optional)
	wg *WireGuard
}

// New creates a new Relay - state machine, RPC server.
func New(ctx context.Context, args types.CliArgs) (*Relay, error) {
	out := args.Output
	if out == nil {
		out = func(format string, v ...any) {
			fmt.Printf(format, v...)
		}
	}

	if args.Debug {
		out("WASM relay debug, loading .env\n")
		// load .env
		_ = godotenv.Load()
	}

	r := &Relay{
		Args:    args,
		HttpMux: http.NewServeMux(),

		lastExport: time.Now(),
		out:        out,
		dbgClients: make(map[string]*server.Client),
		wsTcpTuns:  make(map[string]*WsTcpTun),
	}
	pubKeys := slices.Clone(args.AllowedPubKeys)
	r.AllowedPubKeys.Store(&pubKeys)
	machIds := slices.Clone(args.AllowedIds)
	r.AllowedMachIds.Store(&machIds)
	if args.Wg != nil {
		wg, err := NewWireGuard(args.Wg.ConfigFiles, args.Wg.EndpointTimeout,
			args.Wg.DeadTimeout, out)
		if err != nil {
			return nil, err
		}
		r.wg = wg
	}
	id := "relay"
	if args.Name != "" {
		id += "-" + args.Name
	}
	mach, err := am.NewCommon(ctx, id, states.RelaySchema, ssR.Names(),
		r, args.Parent, &am.Opts{
			DontPanicToException: args.Debug,
			Tags:                 []string{TagRelay},
		})
	if err != nil {
		if r.wg != nil {
			r.wg.Close()
		}
		return nil, err
	}
	// TODO move to StartEnd
	if r.wg != nil {
		mach.OnDispose(func(string, context.Context) {
			r.wg.Close()
		})
	}
	if args.Debug {
		_ = amhelp.MachDebugEnv(mach)
	}
	r.Mach = mach
	_, _ = arpc.MachReplEnv(mach, &arpc.ReplOpts{
		Args: types.ArgsRpc,
	})
	mach.SemLogger().SetArgsMapper(amhelp.LogArgsMapper)

	return r, nil
}

// ///// ///// /////

// ///// HANDLERS

// ///// ///// /////

var _ = ssR.Start

func (r *Relay) StartState(e *am.Event) {
	a := r.Args
	ctx := r.Mach.NewStateCtx(ssR.Start)

	// start the single WireGuard connection
	if a.Wg != nil {
		r.Mach.Add1(ssR.Wireguard.Connecting, nil)
	}

	if a.RotateDbg != nil {
		cmd := a.RotateDbg
		r.out("starting relay server on %s\n", cmd.ListenAddr)
		for _, addr := range cmd.FwdAddrs {
			r.out("forwarding to %s\n", addr)
		}
		if err := os.MkdirAll(cmd.Dir, 0o755); err != nil {
			r.Mach.EvAddErr(e, err, nil)
			return
		}
		if cmd.OutputMach {
			_ = os.MkdirAll(filepath.Join(cmd.Dir, "machs"), 0o755)
		}
		if cmd.OutputClients {
			_ = r.hExportClients()
		}
		dbgParams := func() *typesdbg.Params {
			return &typesdbg.Params{
				FwdData:      cmd.FwdAddrs,
				FwdReplayMax: cmd.FwdReplayMax,
			}
		}
		srvMux, _, err := server.New(r.Mach, cmd.ListenAddr, dbgParams)
		if err != nil {
			r.Mach.EvAddErr(e, err, nil)
			return
		}
		// addr tag, once the listener is ready
		if cmd.ListenAddr != "" {
			amhelp.TagSetOnMach(r.Mach, ssrpc.TagKeyAddr, cmd.ListenAddr)
		}
		r.Mach.Go(ctx, func() {
			if err := srvMux.Serve(); err != nil &&
				!errors.Is(err, cmux.ErrListenerClosed) &&
				!errors.Is(err, cmux.ErrServerClosed) {

				r.Mach.EvAddErr(e, err, nil)
			}
		})
	}

	if a.Graph != nil {
		r.startGraph(ctx, e)
	}

	if a.Wasm != nil || a.Rest ||
		(a.Graph != nil && (a.Graph.Db || a.Graph.Hist)) {
		r.Mach.Add1(ssR.HttpStarting, nil)
	}

	if a.ArpcToDbg != nil {
		r.startArpcToDbg(ctx, e, a.ArpcToDbg)
	}

	if a.Rest {
		r.startRest()
	}

	if a.Grpc {
		r.startGrpc(ctx, e)
	}
}

// TODO StartEnd

var _ = ssR.HttpStarting

// NETWORK

func (r *Relay) HttpStartingState(e *am.Event) {
	ctx := r.Mach.NewStateCtx(ssR.HttpStarting)

	addr := r.httpListenAddr()
	if addr == "" {
		addr = ":http"
	}
	r.httpAddr = addr
	r.http = &http.Server{
		Addr:    addr,
		Handler: r.HttpMux,
	}

	r.Mach.Fork(ctx, e, func() {
		ln, err := r.Listen(ctx, "tcp", addr)
		if err != nil {
			r.Mach.EvAddErr(e, err, nil)
			return
		}
		go r.Mach.EvAdd1(e, ssR.HttpReady, nil)

		// block
		err = r.http.Serve(ln)
		if err != nil && err != http.ErrServerClosed &&
			!errors.Is(err, net.ErrClosed) {

			// TODO retry?
			r.Mach.EvAddErr(e, err, nil)
		}
		if r.Mach.Is1(ssR.HttpReady) {
			r.Mach.EvRemove1(e, ssR.HttpReady, nil)
		}
	})
}

var _ = ssR.HttpReady

func (r *Relay) HttpReadyState(e *am.Event) {
	r.out("Relay HTTP listening on http://%s\n", r.httpAddr)

	// addr tag, once the listener is ready
	if r.httpAddr != "" {
		amhelp.TagSetOnMach(r.Mach, ssrpc.TagKeyAddr, r.httpAddr)
	}

	// static
	if w := r.Args.Wasm; w != nil && w.StaticDir != "" {
		r.out("Relay serving %s\n", w.StaticDir)
		r.HttpMux.Handle("/", http.FileServer(http.Dir(w.StaticDir)))
	}

	// TODO opts to selectively disable these

	// WASM tunnels
	if w := r.Args.Wasm; w != nil {
		// tun listen
		r.HttpMux.HandleFunc("/listen/",
			r.authMiddleware(func(w http.ResponseWriter, req *http.Request) {
				r.HandleWsTcpListen(e, w, req)
			}))

		// WS->TCP dial
		r.HttpMux.HandleFunc("/dial/",
			r.authMiddleware(func(w http.ResponseWriter, req *http.Request) {
				r.HandleWsTcpDial(e, w, req)
			}))
	}
}

func (r *Relay) HttpReadyEnd(e *am.Event) {
	// close the graph's WebSocket connections when HTTP exits
	if ng := r.netGraph; ng != nil {
		_ = ng.CloseHandler()
	}

	if s := r.http; s != nil {
		r.Mach.AddErr(s.Close(), nil)
	}
}

// WIREGUARD

var _ = ssR.Wireguard.Connecting

func (r *Relay) WireguardConnectingEnter(e *am.Event) bool {
	return r.wg != nil
}

func (r *Relay) WireguardConnectingState(e *am.Event) {
	ctx := r.Mach.NewStateCtx(ssR.Wireguard.Connecting)

	// unblock
	r.Mach.Fork(ctx, e, func() {
		// a failover needs a new device, the initial conn is already active
		if r.wg.NeedsActivate() {
			if err := r.wg.Activate(ctx); err != nil {
				if ctx.Err() != nil {
					return // expired
				}
				r.Mach.EvAddErrState(e, ssR.Wireguard.ErrConnecting, err, nil)
				return
			}
		}
		if ctx.Err() != nil {
			return // expired
		}

		r.Mach.EvAdd1(e, ssR.Wireguard.Connected, nil)
	})
}

var _ = ssR.Wireguard.Connected

func (r *Relay) WireguardConnectedEnter(e *am.Event) bool {
	return r.wg != nil && r.wg.Active()
}

func (r *Relay) WireguardConnectedState(e *am.Event) {
	if r.wg == nil || !r.wg.HasFallbacks() {
		return
	}

	// the first conn is tick 1, failovers are 3, 5, ...
	established := r.Mach.Tick(ssR.Wireguard.Connected) > 1
	poll := r.wg.PollInterval()

	ctx := r.Mach.NewStateCtx(ssR.Wireguard.Connected)

	// unblock
	r.Mach.Fork(ctx, e, func() {
		ticker := time.NewTicker(poll)
		defer ticker.Stop()

		// until the first handshake, use the startup timeout
		timeout := r.wg.StartupTimeout()
		handshaked := false
		lastProgress := time.Now()
		lastUsed := r.wg.Used()
		var lastHs time.Time

		for {
			select {
			case <-ctx.Done():
				return // expired
			case <-ticker.C:
			}

			// only a successful handshake counts as progress
			hs, _, _ := r.wg.Stats()
			if hs.After(lastHs) {
				lastHs = hs
				lastProgress = time.Now()
				if !handshaked {
					// switch to the established tunnel timeout
					handshaked = true
					timeout = r.wg.DeadTimeout()
				}
			}

			used := r.wg.Used()
			// startup needs at least one conn attempt, unless it's a reconnect
			if !handshaked && !established && used == 0 {
				lastProgress = time.Now()
				continue
			}
			// an idle established tunnel without keepalives is not dead yet
			if handshaked && r.wg.Keepalive() == 0 && used == lastUsed {
				lastUsed = used
				lastProgress = time.Now()
				continue
			}
			lastUsed = used

			if time.Since(lastProgress) < timeout {
				continue
			}

			// fallback to the next config
			r.wg.Next()
			r.out("wireguard: no progress for %s, switching to %s\n",
				timeout, r.wg.CurrentFile())
			r.Mach.EvAdd1(e, ssR.Wireguard.Connecting, nil)
			return
		}
	})
}

var _ = ssR.Wireguard.Disconnecting

func (r *Relay) WireguardDisconnectingEnter(e *am.Event) bool {
	return r.wg != nil
}

func (r *Relay) WireguardDisconnectingState(e *am.Event) {
	ctx := r.Mach.NewStateCtx(ssR.Wireguard.Disconnecting)

	// unblock
	r.Mach.Fork(ctx, e, func() {
		r.wg.Close()
		if ctx.Err() != nil {
			return // expired
		}

		r.Mach.EvAdd1(e, ssR.Wireguard.Disconnected, nil)
	})
}

var _ = ssR.Wireguard.Disconnected

func (r *Relay) WireguardDisconnectedEnter(e *am.Event) bool {
	return r.wg != nil
}

func (r *Relay) WireguardDisconnectedState(e *am.Event) {
	r.Mach.Log("WireGuard disconnected")
}

// DBG

var _ = ssR.ClientMsg

func (r *Relay) ClientMsgEnter(e *am.Event) bool {
	args, ok := am.ParseArgsCheck[typesdbg.A](e.Args)
	return ok && args.MsgsTx != nil && args.ConnIds != nil
}

func (r *Relay) ClientMsgState(e *am.Event) {
	args := am.ParseArgs[typesdbg.A](e.Args)
	msgs := args.MsgsTx
	connIds := args.ConnIds

	updatedClients := make(map[string]*server.Client)

	for i, msg := range msgs {

		// TODO check tokens
		machId := msg.MachineID
		c := r.dbgClients[machId]
		if _, ok := r.dbgClients[machId]; !ok {
			r.Mach.Log("Error: client not found: %s\n", machId)
			continue
		}

		if c.MsgStruct == nil {
			r.Mach.Log("Error: schema missing for %s, ignoring tx\n", machId)
			continue
		}

		// verify it's from the same client
		if c.ConnId != connIds[i] {
			r.Mach.Log("Error: conn_id mismatch for %s, ignoring tx\n", machId)
			continue
		}

		// append the msg
		c.MsgTxs = append(c.MsgTxs, msg)
		updatedClients[machId] = c
	}

	for _, c := range updatedClients {
		_ = r.hExportMach(c)
	}
	if len(updatedClients) > 0 {
		_ = r.hExportClients()
	}

	a := r.Args.RotateDbg
	if time.Since(r.lastExport) > a.IntervalTime || r.msgsCount() > a.IntervalTx {
		r.lastExport = time.Now()
		if err := r.hExportData(); err != nil {
			// TODO err handler
			r.out("Error: export failed %s\n", err)
			r.Mach.AddErr(err, nil)
		}
	}
}

var _ = ssR.ConnectEvent

func (r *Relay) ConnectEventEnter(e *am.Event) bool {
	args, ok := am.ParseArgsCheck[typesdbg.A](e.Args)
	if !ok || args.MsgStruct == nil || args.MsgStruct.ID == "" {
		r.Mach.Log("Error: msg_struct malformed\n")
		return false
	}

	return true
}

func (r *Relay) ConnectEventState(e *am.Event) {
	// initial structure data
	args := am.ParseArgs[typesdbg.A](e.Args)
	msg := args.MsgStruct
	connId := args.ConnId
	var c *server.Client

	// update existing client
	if existing, ok := r.dbgClients[msg.ID]; ok {
		if existing.ConnId != "" && existing.ConnId == connId {
			r.Mach.Log("schema changed for %s", msg.ID)
			r.out("schema changed for %s\n", msg.ID)
			// TODO use MsgStructPatch
			// TODO keep old revisions
			existing.MsgStruct = msg
			c = existing
			c.ParseSchema()

		} else {
			r.Mach.Log("client %s already exists, overriding", msg.ID)
			r.out("client %s already exists, overriding\n", msg.ID)
		}
	}

	// create a new client
	if c == nil {
		r.out("new client %s\n", msg.ID)
		c = server.NewClient(connId, msg)
		c.Connected.Store(true)
		r.dbgClients[msg.ID] = c
	}

	_ = r.hExportMach(c)
	_ = r.hExportClients()

	r.Mach.Add1(ssR.InitClient, am.A{"id": msg.ID})
}

var _ = ssR.DisconnectEvent

func (r *Relay) DisconnectEventEnter(e *am.Event) bool {
	_, ok := am.ParseArgsCheck[typesdbg.A](e.Args)
	if !ok {
		r.Mach.Log("Error: DisconnectEvent malformed\n")
		return false
	}

	return true
}

func (r *Relay) DisconnectEventState(e *am.Event) {
	args := am.ParseArgs[typesdbg.A](e.Args)
	connID := args.ConnId
	for _, c := range r.dbgClients {
		if c.ConnId != "" && c.ConnId == connID {
			// mark as disconnected
			c.Connected.Store(false)
			r.Mach.Log("client %s disconnected", c.Id)
			r.out("client %s disconnected\n", c.Id)
			_ = r.hExportClients()
			break
		}
	}

	// export on last client
	if len(r.dbgClients) == 0 {
		if err := r.hExportData(); err != nil {
			// TODO err handler
			r.out("Error: export failed %s\n", err)
			r.Mach.AddErr(err, nil)
		}
	}
}

// ///// ///// /////

// ///// METHODS

// ///// ///// /////

func (r *Relay) Start(e *am.Event) am.Result {
	return r.Mach.EvAdd1(e, ssR.Start, nil)
}

func (r *Relay) Stop(e *am.Event) am.Result {
	// disconnect the WireGuard endpoint
	if r.wg != nil {
		r.Mach.EvAdd1(e, ssR.Wireguard.Disconnecting, nil)
	}

	// close the gRPC API
	if srv := r.grpc; srv != nil {
		_ = srv.Close()
		r.grpc = nil
	}

	// close the network graph and its HTTP handler
	if ng := r.netGraph; ng != nil {
		_ = ng.Close()
		r.netGraph = nil
	}
	r.closeHistory()

	// close the REST API
	if srv := r.rest; srv != nil {
		_ = srv.Close()
		r.rest = nil
	}

	// disconnect the arpc-to-dbg proxy
	if c := r.arpcClient; c != nil {
		if c.NetMach != nil {
			c.Stop(nil, e, true)
		}
		r.arpcClient = nil
	}

	return r.Mach.EvRemove1(e, ssR.Start, nil)
}

func (r *Relay) HandleWsTcpDial(
	e *am.Event, w http.ResponseWriter, req *http.Request,
) {
	// TODO state
	// TODO loop guard to detect flood (fix thread safety)

	// TODO req.Context() needs body to be read to close
	ctx, cancel := onecontext.Merge(r.Mach.Context(), req.Context())
	defer cancel()

	// metric
	r.Mach.EvAdd1(e, ssR.WsDialConn, nil)

	// parse "localhost:1234"
	uri, ok := strings.CutPrefix(req.URL.Path, arpc.WsPathDial)
	if !ok {
		r.Mach.EvAddErrState(e, ssR.ErrNetwork, fmt.Errorf(
			"invalid %s path: %s", arpc.WsPathDial, req.URL.Path,
		), nil)
		return
	}
	id, tcpAddr := path.Split(uri)
	id = strings.TrimSuffix(id, "/")
	r.Mach.Log("WS TCP dial from %s to %s", id, tcpAddr)

	allowedIds := r.AllowedMachIds.Load()
	if allowedIds != nil && len(*allowedIds) > 0 &&
		!slices.Contains(*allowedIds, id) {
		r.Mach.Log("WS TCP dial rejected: ID %s not allowed", id)
		http.Error(w, "Unauthorized ID", http.StatusUnauthorized)
		return
	}

	// websocket
	acceptOpts := &websocket.AcceptOptions{}
	if len(r.Args.AllowedWebsocketOrigins) == 0 {
		acceptOpts.InsecureSkipVerify = true
	} else {
		acceptOpts.OriginPatterns = r.Args.AllowedWebsocketOrigins
	}
	wsConn, err := websocket.Accept(w, req, acceptOpts)
	if err != nil {
		r.Mach.EvAddErrState(e, ssR.ErrNetwork, err, Pass(&A{
			Addr: tcpAddr,
		}))
		return
	}

	// check server matchers
	if w := r.Args.Wasm; w != nil {
		for _, m := range w.DialMatchers {
			if !m.Id.MatchString(id) {
				continue
			}
			r.Mach.Log("WS dial for %s accepted by dial matcher", id)

			netConn := websocket.NetConn(ctx, wsConn, websocket.MessageBinary)
			srv, err := m.NewServer(ctx, id, netConn)
			if err != nil {
				r.Mach.EvAddErr(e,
					fmt.Errorf("failed to create RPC server for %s: %s", id, err), nil)
			} else {
				// stay alive until disconn
				<-srv.Mach.When1(ssrpc.ServerStates.ClientConnected, ctx)
				<-srv.Mach.WhenNot1(ssrpc.ServerStates.ClientConnected, ctx)
				srv.Stop(e, true)
				return
			}
		}
	}

	// dial
	tcpConn, err := r.Dial(ctx, "tcp", tcpAddr)
	if err != nil {
		r.Mach.EvAddErrState(e, ssR.ErrNetwork, err, Pass(&A{
			Addr: tcpAddr,
			Id:   id,
		}))
		wsConn.Close(websocket.StatusInternalError, "dial failed")
		return
	}
	defer tcpConn.Close()
	defer r.Mach.EvAdd1(e, ssR.WsDialDisconn, nil)

	// start
	wsNetConn := websocket.NetConn(ctx, wsConn, websocket.MessageBinary)

	// TCP -> WebSocket (WASM)
	errClient := make(chan error, 1)
	errServer := make(chan error, 1)
	go func() {
		_, err := io.Copy(wsNetConn, tcpConn)
		if err != nil {
			errServer <- err
		}
	}()

	// WebSocket (WASM) -> TCP
	go func() {
		_, err := io.Copy(tcpConn, wsNetConn)
		if err != nil {
			errClient <- err
		}
	}()

	// wait
	select {
	case <-ctx.Done():
	case err := <-errClient:
		r.Mach.Log("WS TCP dial from %s to %s client err: %s",
			id, tcpAddr, err)
	case err := <-errServer:
		r.Mach.Log("WS TCP dial from %s to %s server err: %s",
			id, tcpAddr, err)
	}
}

func (r *Relay) HandleWsTcpListen(
	e *am.Event, w http.ResponseWriter, req *http.Request,
) {
	// TODO state
	// TODO loop guard to detect flood (fix thread safety)

	// TODO req.Context() needs body to be read to close
	ctx, cancel := onecontext.Merge(r.Mach.Context(), req.Context())
	defer cancel()

	// metric
	r.Mach.EvAdd1(e, ssR.WsTunListenConn, nil)

	// parse "machid/localhost:1234"
	uri, ok := strings.CutPrefix(req.URL.Path, arpc.WsPathListen)
	if !ok {
		r.Mach.EvAddErrState(e, ssR.ErrNetwork, fmt.Errorf(
			"invalid %s path: %s", arpc.WsPathListen, req.URL.Path,
		), nil)
		return
	}
	id, tcpAddr := path.Split(uri)
	id = strings.TrimSuffix(id, "/")
	r.Mach.Log("WS TCP tunnel for %s at %s", id, tcpAddr)

	allowedIds := r.AllowedMachIds.Load()
	if allowedIds != nil && len(*allowedIds) > 0 &&
		!slices.Contains(*allowedIds, id) {
		r.Mach.Log("WS TCP tunnel rejected: ID %s not allowed", id)
		http.Error(w, "Unauthorized Machine ID", http.StatusUnauthorized)
		return
	}

	// websocket
	acceptOpts := &websocket.AcceptOptions{}
	if len(r.Args.AllowedWebsocketOrigins) == 0 {
		acceptOpts.InsecureSkipVerify = true
	} else {
		acceptOpts.OriginPatterns = r.Args.AllowedWebsocketOrigins
	}
	conn, err := websocket.Accept(w, req, acceptOpts)
	if err != nil {
		r.Mach.EvAddErrState(e, ssR.ErrNetwork, err, Pass(&A{
			Addr: tcpAddr,
			Id:   id,
		}))
		return
	}

	// check client matchers
	if w := r.Args.Wasm; w != nil {
		for _, m := range w.TunnelMatchers {
			if !m.Id.MatchString(id) {
				continue
			}
			r.Mach.Log("WS tunnel for %s accepted by tunnel matcher", id)

			netConn := websocket.NetConn(ctx, conn, websocket.MessageBinary)
			client, err := m.NewClient(ctx, id, netConn)
			if err != nil {
				r.Mach.EvAddErr(e,
					fmt.Errorf("failed to create RPC client for %s: %s", id, err), nil)
			} else {
				// stay alive until disconn
				<-client.Mach.When1(ssrpc.ClientStates.Connected, ctx)
				<-client.Mach.WhenNot1(ssrpc.ClientStates.Connected, ctx)
				client.Stop(nil, e, true)
				return
			}
		}
	}

	// init tun
	var tunMach *am.Machine
	ok = r.Mach.Eval("listen_init", func() {
		// rm old TODO also by duped IDs
		if tun, ok2 := r.wsTcpTuns[tcpAddr]; ok2 &&
			!strings.HasSuffix(tcpAddr, ":0") {

			r.Mach.Log("disposing existing WS TCP tunnel for %s at %s", id, tcpAddr)
			amhelp.Dispose(tun.Mach)
			time.Sleep(100 * time.Millisecond)
		}

		// init mach
		idTun := fmt.Sprintf("%s-wt-%d", r.Mach.Id(), r.cWsTcpTuns)
		r.cWsTcpTuns++
		tun, err := NewWsTcpTun(ctx, conn, id, tcpAddr, req.RemoteAddr, idTun,
			r.Mach, r.Args.Debug)
		if err != nil {
			r.Mach.EvAddErr(e,
				fmt.Errorf("failed to create tun mach %s: %s", idTun, err), nil)
			return
		}
		tun.Listen = r.Listen

		// ok
		tunMach = tun.Mach
		r.wsTcpTuns[tcpAddr] = tun
	}, ctx)
	// err
	if !ok || tunMach == nil {
		_ = conn.Close(websocket.StatusInternalError, "tun creation failed")
		return
	}

	// REPL addr file
	addrFile := ""
	if w := r.Args.Wasm; w != nil && w.ReplAddrDir != "" &&
		strings.HasPrefix(id, "repl-") {

		name := id + ".addr"
		r.Mach.Log("REPL detected, creating %s", name)
		addrFile = filepath.Join(w.ReplAddrDir, name)
		if err := os.MkdirAll(w.ReplAddrDir, 0o755); err != nil {
			r.Mach.EvAddErr(e, err, nil)
			return
		}
		err := os.WriteFile(addrFile, []byte(tcpAddr), 0o644)
		if err != nil {
			r.Mach.EvAddErr(e, fmt.Errorf(
				"failed to write REPL addr file %s: %s", name, err,
			), nil)
		}
	}

	// start and wait
	tunMach.EvAdd1(e, ssT.Start, nil)
	<-tunMach.WhenDisposed()

	// clean up
	r.Mach.Eval("listen_end", func() {
		amhelp.Dispose(tunMach)
		r.Mach.EvAdd1(e, ssR.WsTunListenDisconn, nil)
		if addrFile != "" {
			_ = os.Remove(addrFile)
		}
	}, ctx)
}

// ///// ///// /////

// ///// SUB HANDLERS

// ///// ///// /////

// TODO ExportDataState
func (r *Relay) hExportData() error {
	// TODO export text logs
	// TODO configurable suffix
	count := r.msgsCount()
	r.out("exporting %d transitions for %d clients\n", count, len(r.dbgClients))

	a := r.Args.RotateDbg
	filename := a.Filename + "-" + time.Now().Format("2006-01-02T15-04-05")

	// create file
	gobPath := filepath.Join(a.Dir, filename+".gob.br")
	fh, err := os.Create(gobPath)
	if err != nil {
		return err
	}
	defer func() {
		r.Mach.AddErr(fh.Close(), nil)
	}()

	// prepare the format
	data := make([]*server.Exportable, len(r.dbgClients))
	i := 0
	for _, c := range r.dbgClients {
		data[i] = c.Exportable
		i++
	}

	// create a new brotli writer
	brCompress := brotli.NewWriter(fh)
	defer func() {
		r.Mach.AddErr(brCompress.Close(), nil)
	}()

	// encode
	encoder := gob.NewEncoder(brCompress)
	err = encoder.Encode(data)
	if err != nil {
		return err
	}

	// flush old msgs
	for _, c := range r.dbgClients {
		c.Exportable.MsgTxs = nil
	}

	return nil
}

func (r *Relay) hExportMach(c *server.Client) error {
	a := r.Args.RotateDbg
	if a == nil || !a.OutputMach || c == nil || c.MsgStruct == nil {
		return nil
	}

	machsDir := filepath.Join(a.Dir, "machs")
	if err := os.MkdirAll(machsDir, 0o755); err != nil {
		return err
	}

	var machTime am.Time
	var qTick uint64
	var machTick uint32

	if len(c.MsgTxs) > 0 {
		lastTx := c.MsgTxs[len(c.MsgTxs)-1]
		machTime = lastTx.Clocks
		qTick = lastTx.QueueTick
		machTick = uint32(len(c.MsgTxs) - 1)
	} else {
		machTime = make(am.Time, len(c.MsgStruct.StatesIndex))
	}

	ser := &am.Serialized{
		ID:          c.Id,
		StateNames:  c.MsgStruct.StatesIndex,
		Time:        machTime,
		QueueTick:   qTick,
		MachineTick: machTick,
	}

	data, err := yaml.Marshal(ser)
	if err != nil {
		return err
	}

	filePath := filepath.Join(machsDir, c.Id+".yml")
	err = os.WriteFile(filePath, data, 0o644)
	if err != nil {
		return err
	}

	filePath = filepath.Join(machsDir, c.Id+".schema.yml")
	schemaData, err := yaml.Marshal(c.MsgStruct.States)
	if err != nil {
		return err
	}

	return os.WriteFile(filePath, schemaData, 0o644)
}

func (r *Relay) hExportClients() error {
	a := r.Args.RotateDbg
	if a == nil || !a.OutputClients {
		return nil
	}

	if a.Dir != "" {
		if err := os.MkdirAll(a.Dir, 0o755); err != nil {
			return err
		}
	}

	ids := slices.Collect(maps.Keys(r.dbgClients))
	slices.Sort(ids)

	var txtFile string
	for _, id := range ids {
		c := r.dbgClients[id]
		if c == nil {
			continue
		}
		var state string
		var lastTx *dbg.DbgMsgTx
		if len(c.MsgTxs) > 0 {
			lastTx = c.MsgTxs[len(c.MsgTxs)-1]
		}
		if lastTx != nil && c.MsgStruct != nil {
			index := c.MsgStruct.StatesIndex
			readyIdx := slices.Index(index, ssam.BasicStates.Ready)
			startIdx := slices.Index(index, ssam.BasicStates.Start)
			errIdx := slices.Index(index, am.StateException)
			isErrNow := errIdx != -1 && am.IsActiveTick(lastTx.Clocks[errIdx])
			if readyIdx != -1 && am.IsActiveTick(lastTx.Clocks[readyIdx]) {
				state = "R"
			} else if startIdx != -1 && am.IsActiveTick(lastTx.Clocks[startIdx]) {
				state = "S"
			}
			if isErrNow {
				state = "E" + state
			}
		}
		if state == "" {
			state = " "
		}

		label := fmt.Sprintf("%s %s|%d", c.Id, state, len(c.MsgTxs))
		if !c.Connected.Load() {
			label += " (disconnected)"
		}
		txtFile += label + "\n"
		if c.MsgStruct != nil {
			for _, tag := range c.MsgStruct.Tags {
				txtFile += "  #" + tag + "\n"
			}
		}
	}

	filePath := filepath.Join(a.Dir, "clients.txt")
	return os.WriteFile(filePath, []byte(txtFile), 0o644)
}

// TODO SetArgs

// ///// ///// /////

// ///// PRIVATE

// ///// ///// /////

// startRest exposes state machines over the JSON REST API at /rest/.
func (r *Relay) startRest() {
	srv := amrest.New(r.Mach.Context(), r.restMachs())
	r.rest = srv
	handler := http.StripPrefix("/rest", srv.Handler())
	r.HttpMux.Handle("/rest/", r.authMiddleware(handler.ServeHTTP))
	r.out("REST API at http://%s/rest/\n", r.httpListenAddr())
}

// restMachs returns the machines exposed over REST and gRPC.
func (r *Relay) restMachs() amhelp.MachGroup {
	if len(r.Args.RestMachs) > 0 {
		return amhelp.MachGroup(r.Args.RestMachs)
	}

	return amhelp.MachGroup{r.Mach}
}

// graphMachs returns the machines mirrored in the NetworkGraph.
func (r *Relay) graphMachs() amhelp.MachGroup {
	machs := amhelp.MachGroup{r.Mach}
	seen := map[string]struct{}{r.Mach.Id(): {}}

	for _, mach := range r.Args.RestMachs {
		if mach == nil {
			continue
		}
		if _, ok := seen[mach.Id()]; ok {
			continue
		}
		seen[mach.Id()] = struct{}{}
		machs = append(machs, mach)
	}

	return machs
}

// startGrpc exposes state machines over the gRPC API.
func (r *Relay) startGrpc(ctx context.Context, e *am.Event) {
	a := r.Args
	srv := amgrpc.New(ctx, r.restMachs())
	r.grpc = srv
	r.out("gRPC API listening on %s\n", a.GrpcAddr)

	r.Mach.Fork(ctx, e, func() {
		ln, err := r.Listen(ctx, "tcp", a.GrpcAddr)
		if err != nil {
			r.Mach.EvAddErr(e, err, nil)
			return
		}
		if err := srv.Serve(ln); err != nil {
			r.Mach.EvAddErr(e, err, nil)
		}
	})
}

// startGraph runs a NetworkGraph, optionally with a DB graph and a SQL history
// graph, exposed over the relay HTTP API at /graph/.
func (r *Relay) startGraph(ctx context.Context, e *am.Event) {
	a := r.Args
	ga := a.Graph
	if ga == nil {
		return
	}

	g, err := amgraph.New(r.Mach)
	if err != nil {
		r.Mach.EvAddErr(e, err, nil)
		return
	}

	if ga.Hist {
		histDir := ga.HistDir
		if histDir == "" {
			histDir = filepath.Join(a.Dir, "history")
		}
		if err := os.MkdirAll(histDir, 0o755); err != nil {
			r.Mach.EvAddErr(e, err, nil)
			return
		}

		shards := max(1, ga.HistShards)
		dbs := make([]*gorm.DB, 0, shards)
		for i := range shards {
			name := filepath.Join(histDir, fmt.Sprintf("hist-%d", i))
			db, sqlDb, err := amhistgorm.NewDb(name, a.Debug)
			if err != nil {
				r.Mach.EvAddErr(e, err, nil)
				r.closeHistory()
				return
			}
			sqlDb.SetMaxOpenConns(1)
			dbs = append(dbs, db)
			r.histDbs = append(r.histDbs, db)
			r.histSqlDbs = append(r.histSqlDbs, sqlDb)
		}

		hg, err := amgraph.NewHistoryGraph(g, dbs, amhistgorm.Config{
			BaseConfig: amhist.BaseConfig{StoreTransitions: true},
		}, amgraph.HistoryGraphOpts{
			OnErr: func(err error) {
				r.Mach.AddErr(err, nil)
			},
		})
		if err != nil {
			r.Mach.EvAddErr(e, err, nil)
			r.closeHistory()
			return
		}
		r.histGraph = hg
	}

	var ngOpts amgraph.NetworkGraphOpts
	if ga.Db {
		ngOpts.Db = gql.NewDb(g)
	}
	if ga.Key != "" {
		key, err := hex.DecodeString(ga.Key)
		if err != nil {
			r.Mach.EvAddErr(e, fmt.Errorf(
				"invalid --graph-key, expected 32 bytes hex: %w", err), nil)
			r.closeHistory()
			return
		}
		if len(key) != 32 {
			r.Mach.EvAddErr(e, fmt.Errorf(
				"invalid --graph-key, expected 32 bytes hex, got %d", len(key)), nil)
			r.closeHistory()
			return
		}
		cr, err := amgraph.NewCipher(ga.Id, key)
		if err != nil {
			r.Mach.EvAddErr(e, err, nil)
			r.closeHistory()
			return
		}
		ngOpts.Cipher = cr
	}

	ngOpts.Listener = func(addr string) (net.PacketConn, error) {
		return r.ListenPacket(ctx, addr)
	}
	ngOpts.Dial = func(addr string) (net.Conn, error) {
		return r.Dial(ctx, "udp", addr)
	}

	ng, err := amgraph.NewNetworkGraph(ctx, ga.Addr, g, ngOpts)
	if err != nil {
		r.Mach.EvAddErr(e, err, nil)
		r.closeHistory()
		return
	}
	r.netGraph = ng

	for _, mach := range r.graphMachs() {
		if _, err := ng.TraceMach(mach); err != nil {
			r.Mach.EvAddErr(e, err, nil)
		}
	}
	for _, peer := range ga.Peers {
		if peer != "" {
			ng.EmitToAddr(peer)
		}
	}

	if ga.Db || ga.Hist {
		h, err := ng.NewHandler(amgraph.DbServerOpts{
			ApiKeys: a.AllowedPubKeys,
		})
		if err != nil {
			r.Mach.EvAddErr(e, err, nil)
			return
		}
		r.HttpMux.Handle("/graph/", http.StripPrefix("/graph", h))
	}

	r.out("NetworkGraph listening on udp://%s\n", ng.Addr)
}

// closeHistory closes the history graph and its SQL shards.
func (r *Relay) closeHistory() {
	if hg := r.histGraph; hg != nil {
		_ = hg.Close()
		r.histGraph = nil
	}
	for _, db := range r.histSqlDbs {
		_ = db.Close()
	}
	r.histSqlDbs = nil
	r.histDbs = nil
}

func (r *Relay) msgsCount() int {
	count := 0
	for _, c := range r.dbgClients {
		count += len(c.MsgTxs)
	}

	return count
}

func (r *Relay) authMiddleware(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, req *http.Request) {
		keysPtr := r.AllowedPubKeys.Load()
		if keysPtr != nil && len(*keysPtr) > 0 {
			pk := req.Header.Get("X-API-Key")
			if pk == "" {
				rawHeader := req.Header.Get("Sec-WebSocket-Protocol")
				if rawHeader != "" {
					protocols := strings.Split(rawHeader, ",")
					for _, p := range protocols {
						p = strings.TrimSpace(p)
						if !strings.EqualFold(p, "X-API-Key") && p != "" {
							pk = p
							break
						}
					}
				}
			}
			valid := false
			if pk != "" {
				for _, k := range *keysPtr {
					if pk == k {
						valid = true
						break
					}
				}
			}
			if !valid {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusUnauthorized)
				_, _ = w.Write([]byte(`{"error":"Unauthorized"}`))
				return
			}
		}
		next(w, req)
	}
}

// startArpcToDbg connects an aRPC client to the server and proxies the client's
// NetMach telemetry to am-dbg. The client is created without a local schema
// definition, so the remote schema (including relations) is synced from the
// aRPC server during the hello handshake.
func (r *Relay) startArpcToDbg(
	ctx context.Context, e *am.Event, cmd *types.ArgsArpcToDbg,
) {
	r.out("connecting to aRPC %s, telemetry to %s\n", cmd.RpcAddr, cmd.DbgAddr)

	// no local schema, the remote one is synced via the hello handshake
	client, err := arpc.NewClient(ctx, cmd.RpcAddr, "arpc-to-dbg", nil,
		&arpc.ClientOpts{
			Parent: r.Mach,
			// dial via the WireGuard tunnel when the addr matches
			Dial: r.Dial,
			// prevent env-based auto-attach to AM_DBG_ADDR
			DebugDisable: true,
		})
	if err != nil {
		r.Mach.EvAddErr(e, err, nil)
		return
	}
	r.arpcClient = client

	client.Start(nil)

	r.Mach.Go(ctx, func() {
		select {
		case <-client.Mach.When1(ssrpc.ClientStates.Ready, ctx):
			if client.Mach.Not1(ssrpc.ClientStates.Ready) {
				return // expired
			}
		case <-client.Mach.When1(ssrpc.ClientStates.ConnRetryFailed, ctx):
			err := errors.New("aRPC connection failed")
			r.Mach.EvAddErr(e, err, nil)
			r.Mach.EvRemove1(e, ssR.Start, nil)
			return
		case <-ctx.Done():
			return
		}

		// Attach after the handshake, when the machines are idle: the NetMach
		// state names and schema are only populated then, and the dbg tracer
		// sends the schema once on MachineInit. This way am-dbg receives the
		// remote schema with rels. Attaching earlier would race with the
		// machines' queue processing.
		if client.NetMach == nil {
			r.Mach.EvAddErr(e, errors.New("aRPC netmach missing"), nil)
			return
		}
		logLvl := am.LogOps
		for _, mach := range []am.Api{r.Mach, client.Mach, client.NetMach} {
			if err := amhelp.MachDebug(mach, cmd.DbgAddr, logLvl, false,
				amhelp.SemConfigEnv(true)); err != nil {
				r.Mach.EvAddErr(e, err, nil)
				return
			}
		}
		r.out("connected, streaming telemetry to %s\n", cmd.DbgAddr)
	})
}

// httpListenAddr returns the relay HTTP listen address.
func (r *Relay) httpListenAddr() string {
	if w := r.Args.Wasm; w != nil && w.ListenAddr != "" {
		return w.ListenAddr
	}

	return r.Args.HttpAddr
}

// Listen creates a TCP listener, via WireGuard for addrs from its virtual
// network, or via the OS stack otherwise. Useful with [arpc.Server.Listener],
// without WebSocket tunnels.
func (r *Relay) Listen(
	ctx context.Context, network, addr string,
) (net.Listener, error) {
	if r.wg != nil {
		return r.wg.Listen(ctx, network, addr)
	}

	return listenTCP(ctx, network, addr)
}

// Dial creates a TCP conn, via WireGuard for addrs from its virtual network,
// or via the OS stack otherwise. Useful with [arpc.ClientOpts.Dial], without
// WebSocket tunnels.
func (r *Relay) Dial(
	ctx context.Context, network, addr string,
) (net.Conn, error) {
	if r.wg != nil {
		return r.wg.Dial(ctx, network, addr)
	}

	var d net.Dialer
	return d.DialContext(ctx, network, addr)
}

// ListenPacket creates a packet conn, via WireGuard for addrs from its virtual
// network, or via the OS stack otherwise. Useful with
// [amgraph.NetworkGraphOpts.Listener].
func (r *Relay) ListenPacket(
	ctx context.Context, addr string,
) (net.PacketConn, error) {
	if r.wg != nil {
		return r.wg.ListenPacket(ctx, addr)
	}

	var lc net.ListenConfig
	return lc.ListenPacket(ctx, "udp", addr)
}
