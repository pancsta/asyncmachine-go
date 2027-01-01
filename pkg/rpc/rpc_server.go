package rpc

// TODO call ClientBye on Disposing

import (
	"context"
	"net"
	"net/http"
	"net/url"
	"os"
	"path"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/pancsta/asyncmachine-go/internal/nofmt"
	"github.com/pancsta/asyncmachine-go/internal/utils"
	amhelp "github.com/pancsta/asyncmachine-go/pkg/helpers"
	am "github.com/pancsta/asyncmachine-go/pkg/machine"
	"github.com/pancsta/asyncmachine-go/pkg/rpc/states"
	ampipe "github.com/pancsta/asyncmachine-go/pkg/states/pipes"
)

var (
	ssS  = states.ServerStates
	ssSs = states.StateSourceStates
)

type ServerOpts struct {
	// Parent is a parent state machine for a new Server state machine.
	Parent am.Api // Typed arguments struct pointer
	// optional list of typed args
	Args []am.ArgsApi
	// optional RPC args parser, defaults to [amhelp.NewArgsUnmarshaller] when
	// [ServerOpts.Args] present. Useful for REPLs.
	ArgsUnmarshaller amhelp.ArgsUnmarshallerFn

	// WebSocket

	// Listen on a WebSocket connection instead of TCP.
	WebSocket bool
	// HTTP URL without proto to tunnel the TCP listen over a WebSocket conn.
	// See WsListenPath.
	WebSocketTunnel string
	// WebSocketTunnelPubKey is the API key used for authenticating with the
	// WebSocket tunnel.
	WebSocketTunnelPubKey string

	// Authentication

	// AllowedMachIds will limit clients to specified machine IDs (optional).
	AllowedMachIds []string
	// AllowedWsOrigins is a list of allowed origins for WebSocket
	// connections (optional).
	AllowedWsOrigins []string
	// AllowedWsPubKeys is a list of allowed API keys for WebSocket (optional).
	AllowedWsPubKeys []string
}

// Server is an RPC server that can be bound to a worker machine and provide
// remote access to its states and methods.
type Server struct {
	*ExceptionHandler
	Mach *am.Machine

	// Source is a state Source, either a local or remote RPC worker.
	Source am.Api
	// Addr is the address of the server on the network.
	Addr string
	// DeliveryTimeout is a timeout to SendPayload to the client.
	DeliveryTimeout time.Duration
	// Listener can be set manually before starting the server.
	Listener atomic.Pointer[net.Listener]
	// Conn can be set manually before starting the server. TODO atomic?
	Conn       net.Conn
	LogEnabled bool
	CallCount  uint64
	// List of typed arguments.
	Args []am.ArgsApi
	Opts ServerOpts

	// settings - live

	// PushInterval is the interval for clock updates, effectively throttling
	// the number of updates sent to the client within the interval window.
	// 0 means pushes are disabled. Setting to a very small value will make
	// pushes instant.
	PushInterval atomic.Pointer[time.Duration]
	// AllowedMachIds will limit clients to specified IDs (optional).
	AllowedMachIds atomic.Pointer[[]string]
	// AllowedWsPubKeys will limit clients to specified public keys (optional).
	// Requires [ServerOpts.AllowedWsPubKeys] to be set.
	AllowedWsPubKeys atomic.Pointer[[]string]
	// TODO AllowedWsOrigins

	// settings - stopped

	// WsTunReconn enables retrying the WebSocket tunnel.
	WsTunReconn bool
	// WsTunConnTimeout is the maximum time to wait for a WebSocket tunnel
	// connection to be established.
	WsTunConnTimeout time.Duration
	// WsTunConnRetries is the number of retries for a connection.
	WsTunConnRetries int
	// WsTunConnRetryTimeout is the maximum time to retry a connection.
	WsTunConnRetryTimeout time.Duration
	// WsTunConnRetryDelay is the time to wait between retries. If
	// WsTunConnRetryBackoff is set, this is the initial delay and doubles on each
	// retry.
	WsTunConnRetryDelay time.Duration
	// WsTunConnRetryBackoff is the maximum time to wait between retries.
	WsTunConnRetryBackoff time.Duration

	// security

	// internal

	rpcServer *rpcServer
	// rpcClient is the internal rpc2 client.
	rpcClient atomic.Pointer[rpcClient]
	tracer    *SourceTracer
	// TODO bind the a machine ticker (if handlers bound)
	ticker *time.Ticker

	// lock data collection (RemoteHello and tracer data)
	lockCollection sync.Mutex
	// lock exporting updates (PushClient and responses to mutations)
	lockExport sync.Mutex
	// lock lastPush and lastPushData
	lastPushMx sync.Mutex
	// server is currently responding to a client, and pushing should be skipped
	// respInProgress atomic.Bool

	// ID of the currently connected client.
	clientId        atomic.Pointer[string]
	lastPush        time.Time
	lastPushData    *TracerData
	httpSrv         *http.Server
	wsTunRetryRound atomic.Int32
	Config          *SourceConfig
}

// serverTracer couples a [SourceTracer] with server-side pushes and schema
// syncs.
type serverTracer struct {
	*SourceTracer
	server *Server
}

func (t *serverTracer) TransitionEnd(tx *am.Transition) {
	t.SourceTracer.TransitionEnd(tx)
	go t.server.PushClient()
}

func (t *serverTracer) SchemaChange(mach am.Api, oldSchema am.Schema) {
	t.SourceTracer.SchemaChange(mach, oldSchema)
	t.server.schemaChange(mach, oldSchema)
}

// interfaces
var (
	_ serverRpcMethods    = &Server{}
	_ clientServerMethods = &Server{}
)

// NewServer creates a new RPC server, bound to a worker machine.
// The source machine has to implement [states.StateSourceStatesDef] interface.
//
// addr: can be empty if [Server.Listener] or [Server.Conn] is set later.
func NewServer(
	ctx context.Context, addr string, name string, stateSource am.Api,
	opts *ServerOpts,
) (*Server, error) {
	// TODO SPLIT

	if name == "" {
		name = "rpc"
	}
	if opts == nil {
		opts = &ServerOpts{}
	}
	if opts.Args != nil && opts.ArgsUnmarshaller == nil {
		opts.ArgsUnmarshaller = amhelp.NewArgsUnmarshaller(opts.Args)
	}
	// TODO WASM auto-tunnel
	if opts.WebSocketTunnel != "" && addr == "" {
		return nil, nofmt.Errorf("addr required for WebSocketTunnel")
	}
	if opts.WebSocket && addr == "" {
		return nil, nofmt.Errorf("addr required for WebSocket")
	}
	if opts.WebSocket && amhelp.IsWasm() {
		return nil, nofmt.Errorf("WebSocket server not supported in browser WASM")
	}
	if opts.WebSocket && IsUnixAddr(addr) {
		return nil, nofmt.Errorf("WebSocket server not supported for Unix sockets")
	}

	// check the source
	if stateSource == nil {
		return nil, nofmt.Errorf("stateSource required")
	}
	if !stateSource.StatesVerified() {
		return nil, nofmt.Errorf(
			"net source states not verified, call VerifyStates()",
		)
	}
	hasHandlers := len(stateSource.Handlers()) > 0

	if hasHandlers && !stateSource.Has(ssSs.Names()) {
		// error only when some handlers bound, skip deterministic machines
		err := nofmt.Errorf(
			"%w: StateSource mach with handlers has to implement "+
				"pkg/rpc/states.StateSourceStatesDef",
			am.ErrSchema,
		)

		return nil, err
	}

	// TODO validate state names

	s := &Server{
		ExceptionHandler: &ExceptionHandler{},
		Addr:             addr,
		DeliveryTimeout:  5 * time.Second,
		LogEnabled:       os.Getenv(EnvAmRpcLogServer) != "",
		Source:           stateSource,
		Args:             opts.Args,
		Opts:             *opts,

		WsTunReconn:           true,
		WsTunConnTimeout:      3 * time.Second,
		WsTunConnRetryTimeout: 5 * time.Minute,
		WsTunConnRetries:      50,
		WsTunConnRetryDelay:   time.Second,
		WsTunConnRetryBackoff: 10 * time.Second,

		lastPushData: &TracerData{},
	}
	interval := 250 * time.Millisecond
	s.PushInterval.Store(&interval)
	s.AllowedWsPubKeys.Store(&opts.AllowedWsPubKeys)
	s.AllowedMachIds.Store(&opts.AllowedMachIds)

	// state machine
	mach, err := am.NewCommon(ctx, "rs-"+name, states.ServerSchema, ssS.Names(),
		nil, opts.Parent, &am.Opts{
			Tags: []string{states.TagRpcServer},
		})
	if err != nil {
		return nil, err
	}
	if _, err = BindHandlersServer(s, mach); err != nil {
		return nil, err
	}
	mach.SemLogger().SetArgsMapper(amhelp.LogArgsMapper)
	mach.SetGroups(states.ServerGroups, ssS)

	// bind to source via Tracer API (inactive until activated)
	s.Config = &SourceConfig{}
	s.tracer = NewSourceTracer(mach.Id(), s.Config)
	if _, err = stateSource.BindTracer(&serverTracer{
		SourceTracer: s.tracer,
		server:       s,
	}); err != nil {
		return nil, err
	}

	mach.OnDispose(func(id string, ctx context.Context) {
		if l := s.Listener.Load(); l != nil {
			_ = (*l).Close()
			s.Listener.Store(nil)
		}
		s.rpcServer = nil
		if s.tracer != nil {
			_ = s.Source.DetachTracer(s.tracer.TracerId())
		}
	})
	s.Mach = mach
	// optional env debug
	if os.Getenv(EnvAmRpcDbg) != "" {
		_ = amhelp.MachDebugEnv(mach)
	}

	// states
	if opts.WebSocketTunnel != "" {
		mach.Add1(ssS.WebSocketTunnel, nil)
	}

	// longer timeouts
	if amhelp.IsDebug() {
		s.log("debug, extending timeouts")
		s.WsTunConnRetryTimeout *= 10
	}

	// debug
	// mach.AddBreakpoint1("", ssS.RpcReady, true)
	// mach.AddBreakpoint1("", ssS.RpcReady, false)

	return s, nil
}

// ///// ///// /////

// ///// HANDLERS

// ///// ///// /////

var _ = am.StateException

func (s *Server) ExceptionState(e *am.Event) {
	// call super
	s.ExceptionHandler.ExceptionState(e)

	// WebsocketTunnel
	if s.Mach.Is1(ssS.WebSocketTunnel) {
		// clean up on errs
		if s.Conn != nil {
			_ = s.Conn.Close()
		}

		// retry?
		add, _ := e.Transition().TimeIndexDiff()
		shouldRetry := s.wsTunRetryRound.Load() < int32(s.WsTunConnRetries) &&
			s.WsTunReconn
		if add.Is1(ssS.ErrNetwork) && shouldRetry {
			s.log("WebSocket exception retry")
			s.Mach.Remove1(ssS.Exception, nil)
			s.Mach.Add1(ssS.RpcStarting, nil)
		}
	}
}

var _ = ssS.Start

func (s *Server) StartState(e *am.Event) {
	mach := s.Mach
	ctx := mach.NewStateCtx(ssS.Start)

	// start websocket server early
	if s.Opts.WebSocket {
		s.httpSrv = &http.Server{
			Addr:    s.Addr,
			Handler: s.newWebsocketHandler(e),
		}

		mach.Fork(ctx, e, func() {
			err := s.httpSrv.ListenAndServe()
			if err != nil {
				// add err to mach
				AddErrNetwork(e, mach, err)
				// add outcome to mach
				mach.Remove1(ssS.RpcStarting, nil)
			}
		})
	}
}

func (s *Server) StartEnd(e *am.Event) {
	if s.Opts.WebSocket {
		if s.Conn != nil {
			_ = s.Conn.Close()
		}
		go func() {
			_ = s.httpSrv.Shutdown(s.Mach.Context())
		}()
	} else if s.Mach.Is1(ssS.WebSocketTunnel) && s.Conn != nil {
		_ = s.Conn.Close()
	}
	if am.ParseArgs[A](e.Args).Dispose {
		s.Mach.Dispose()
	}
}

var _ = ssS.RpcStarting

func (s *Server) RpcStartingEnter(e *am.Event) bool {
	// check listening
	if s.Addr == "" && s.Listener.Load() == nil && s.Conn == nil {
		return false
	}

	return true
}

func (s *Server) RpcStartingState(e *am.Event) {
	mach := s.Mach
	ctxStart := mach.NewStateCtx(ssS.Start)
	s.log("Starting RPC on %s", s.Addr)
	s.bindRpcHandlers()

	// skip for websocket server
	if s.Opts.WebSocket {
		return
	}

	mach.Fork(ctxStart, e, func() {
		// has to be ctxStart, not ctxRpcStarting
		// websocket listener (HTTP)
		if s.Opts.WebSocketTunnel != "" {
			addr := "ws://" + s.Addr + s.Opts.WebSocketTunnel
			delay := s.WsTunConnRetryDelay
			start := time.Now()

			// TODO WsTunConnectingState
			// go func() {
			// retry loop
			s.Conn = nil
			for ctxStart.Err() == nil &&
				(s.WsTunReconn || s.wsTunRetryRound.Load() == 0) &&
				s.wsTunRetryRound.Load() < int32(s.WsTunConnRetries) {

				// wait for time or exit
				s.wsTunRetryRound.Add(1)
				if !amhelp.Wait(ctxStart, delay) {
					return // expired
				}

				// dial
				s.log("Dialing (round %d) %s", s.wsTunRetryRound.Load(), addr)
				var protocols []string
				if s.Opts.WebSocketTunnelPubKey != "" {
					protocols = []string{"X-API-Key", s.Opts.WebSocketTunnelPubKey}
				}
				conn, err := dialWebSocket(ctxStart, addr, protocols,
					s.WsTunConnTimeout)
				if err != nil {
					s.log("WebSocket err")
					if ctxStart.Err() == nil && isNetTimeout(err) {
						AddErrNetworkTimeout(e, mach, err)
					} else {
						AddErrNetwork(e, mach, err)
					}

				} else {
					s.log("WebSocket OK")
					s.log("Tunnel OK")
					s.Conn = conn
					// reset the retry counter
					s.wsTunRetryRound.Store(0)
					break
				}

				// double the delay when backoff set
				if s.WsTunConnRetryBackoff > 0 {
					delay *= 2
					if delay > s.WsTunConnRetryBackoff {
						delay = s.WsTunConnRetryBackoff
					}
				}

				// last try?
				if t := s.WsTunConnRetryTimeout; t > 0 && time.Since(start) > t {
					s.log("WebSocket RetryTimeout")
					break
				}

				// try again
			}

			// failed?
			if s.Conn == nil {
				s.log("WebSocket tunnel failure")
				mach.EvRemove1(e, ssS.RpcStarting, nil)
				return
			}

			// existing connection
		} else if s.Conn != nil {
			s.log("Using existing connection %s", s.Conn.LocalAddr())
			s.Addr = s.Conn.LocalAddr().String()

			// existing listener
		} else if l := s.Listener.Load(); l != nil {
			// update Addr from listener (support for external and :0)
			s.Addr = (*l).Addr().String()

			// new listener
		} else {
			// create a listener if not provided
			// use Start as the context
			lis, err := listenAddr(ctxStart, s.Addr)
			if err != nil {
				// add err to mach
				AddErrNetwork(e, mach, err)
				// add outcome to mach
				mach.EvRemove1(e, ssS.RpcStarting, nil)

				return
			}

			s.Listener.Store(&lis)
			// update Addr from listener (support for external and :0)
			s.Addr = lis.Addr().String()
		}

		// next
		mach.EvAdd1(e, ssS.RpcAccepting, nil)
	})
}

var _ = ssS.RpcAccepting

func (s *Server) RpcAcceptingEnter(e *am.Event) bool {
	return s.Listener.Load() != nil || s.Conn != nil
}

func (s *Server) RpcAcceptingState(e *am.Event) {
	ctx := s.Mach.NewStateCtx(ssS.RpcAccepting)
	ctxStart := s.Mach.NewStateCtx(ssS.Start)
	srv := s.rpcServer

	s.log("RPC started on %s", s.Addr)

	// addr tag, unless the server creator (eg iroh) already set a dialable addr
	if amhelp.TagValue(s.Mach.Tags(), states.TagKeyAddr) == "" {
		amhelp.TagSetOnMach(s.Mach, states.TagKeyAddr, s.Addr)
	}

	// unblock
	s.Mach.Fork(ctx, e, func() {
		// fork to accept TODO state?
		s.Mach.Go(ctx, func() {
			// mark as ready
			s.Mach.EvAdd1(e, ssS.RpcReady, Pass(&A{
				Addr: s.Addr,
			}))

			// accept (block)
			lis := s.Listener.Load()
			if s.Conn != nil {
				srv.ServeConn(s.Conn)
			} else if lis != nil {
				srv.Accept(*lis)
			} else {
				AddErrNetwork(e, s.Mach, nofmt.Errorf("no listener"))
				s.Mach.EvRemove1(e, ssS.RpcReady, nil)

				return
			}
			if ctxStart.Err() != nil {
				return // expired
			}

			// clean up
			if lis != nil {
				(*lis).Close()
				s.Listener.Store(nil)
			}
			if ctxStart.Err() != nil {
				return // expired
			}

			// restart on failed listener
			if s.Mach.Is1(ssS.Start) {
				s.log("restarting on failed listener")
				s.Mach.EvRemove1(e, ssS.RpcReady, nil)
				s.Mach.EvAdd1(e, ssS.RpcStarting, nil)
			}
		})

		// bind to RPC server events (or override)
		srv.OnDisconnect(func(client *rpcClient) {
			s.Mach.EvRemove1(e, ssS.ClientConnected, Pass(&AClientConnected{
				Client: client,
			}))
		})
		srv.OnConnect(func(client *rpcClient) {
			s.Mach.EvAdd1(e, ssS.ClientConnected, Pass(&AClientConnected{
				Client: client,
			}))
		})
	})
}

var _ = ssS.RpcReady

func (s *Server) RpcReadyEnter(e *am.Event) bool {
	// only from RpcAccepting
	return s.Mach.Is1(ssS.RpcAccepting)
}

// RpcReadyState starts a ticker to compensate for clock push debounces.
func (s *Server) RpcReadyState(e *am.Event) {
	if s.Opts.WebSocketTunnel != "" {
		s.log("ws tunnel ok: %s", s.Opts.WebSocketTunnel)
	}

	// no ticker for instant clocks
	if *s.PushInterval.Load() == 0 {
		return
	}

	ctx := s.Mach.NewStateCtx(ssS.RpcReady)
	if s.ticker == nil {
		s.ticker = time.NewTicker(*s.PushInterval.Load())
	}

	// avoid dispose
	t := s.ticker

	s.Mach.Fork(ctx, e, func() {
		// push clock updates, debounced by getLatestUpdate
		for {
			select {
			case <-ctx.Done():
				s.ticker.Stop()
				return

			case <-t.C:
				s.PushClient()
			}
		}
	})
}

var _ = ssS.HandshakeDone

func (s *Server) HandshakeDoneState(e *am.Event) {
	export, _, _ := s.Source.Export()

	// locks
	s.lockCollection.Lock()
	defer s.lockCollection.Unlock()

	// push meantime changes
	lastTSum := s.lastPushSnapshot().MTrackedTimeSum
	if export.Time.Sum(s.tracer.TrackedStateIdxs) != lastTSum {
		s.PushClient()
	}
}

func (s *Server) HandshakeDoneEnd(e *am.Event) {
	if c := s.rpcClient.Load(); c != nil {
		_ = c.Close()
		// s.rpcClient = nil
	}
}

// ///// ///// /////

// ///// METHODS

// ///// ///// /////

// Start starts the server, optionally creating a Listener (if Addr provided).
// Results in either RpcReady or Exception.
func (s *Server) Start(e *am.Event) am.Result {
	return s.Mach.EvAdd1(e, ssS.Start, nil)
}

// Stop stops the server, and optionally disposes resources.
func (s *Server) Stop(e *am.Event, dispose bool) am.Result {
	// TODO waitTillCtx
	if s.Mach == nil {
		return am.Canceled
	}
	if dispose {
		s.log("disposing")
	}
	amhelp.DisposeEv(s.Mach, e)

	return am.Executed
}

// SendPayload sends a payload to the client.
//
// srcEvent: optional event for tracing.
func (s *Server) SendPayload(
	ctx context.Context, srcEvent *am.Event, payload *MsgSrvPayload,
) error {
	// TODO add SendPayloadAsync calling RemoteSendingPayload first
	// TODO bind to an async state

	if s.Mach.Not1(ssS.ClientConnected) || s.Mach.Not1(ssS.HandshakeDone) {
		return ErrNoConn
	}

	// check destination
	id := s.ClientId()
	if payload.Destination != "" && id != payload.Destination {
		return nofmt.Errorf("%w: %s != %s", ErrDestination, payload.Destination, id)
	}

	defer s.Mach.PanicToErr(nil)

	payload.Token = utils.RandId(0)
	if srcEvent != nil {
		payload.Source = srcEvent.MachineId
		payload.SourceTx = srcEvent.TransitionId
	}
	s.log("sending payload %s from %s to %s", payload.Name, payload.Source,
		payload.Destination)

	// TODO failsafe
	return s.rpcClient.Load().CallWithContext(ctx,
		ClientSendPayload.Value, payload, &MsgEmpty{})
}

func (s *Server) ClientId() string {
	id := s.clientId.Load()
	if id == nil {
		return ""
	}

	return *id
}

// GetKind returns a kind of RPC component (server / client).
func (s *Server) GetKind() Kind {
	return KindServer
}

func (s *Server) log(msg string, args ...any) {
	if !s.LogEnabled {
		return
	}
	s.Mach.Log(msg, args...)
}

func (s *Server) bindRpcHandlers() {
	// new RPC instance, release prev resources
	s.rpcServer = newRpcServer()
	if os.Getenv(EnvAmRpcLogServer) != "" &&
		os.Getenv(am.EnvAmTestRunner) == "" {

		setRpcDebugLog(true)
	}

	s.rpcServer.Handle(ServerHello.Value, s.RemoteHello)
	s.rpcServer.Handle(ServerHandshake.Value, s.RemoteHandshake)
	s.rpcServer.Handle(ServerAdd.Value, s.RemoteAdd)
	s.rpcServer.Handle(ServerAddNS.Value, s.RemoteAddNS)
	s.rpcServer.Handle(ServerRemove.Value, s.RemoteRemove)
	s.rpcServer.Handle(ServerSet.Value, s.RemoteSet)
	s.rpcServer.Handle(ServerSync.Value, s.RemoteSync)
	s.rpcServer.Handle(ServerArgs.Value, s.RemoteArgs)
	s.rpcServer.Handle(ServerBye.Value, s.RemoteBye)

	// TODO RemoteWhenArgs

	// s.rpcServer.Handle("RemoteLog", s.RemoteLog)
	// s.rpcServer.Handle("RemoteWhenArgs", s.RemoteWhenArgs)
}

// schemaChange syncs a source schema change to the client. It is called by
// [SourceTracer.SchemaChange].
func (s *Server) schemaChange(mach am.Api, _ am.Schema) {
	s.lockCollection.Lock()
	defer s.lockCollection.Unlock()

	if !s.tracer.Active.Load() {
		return
	}

	msg := &MsgSrvHello{}
	msg.Serialized, msg.Schema, _ = mach.Export()
	msg.StatesCount = uint32(len(msg.Serialized.StateNames))
	allStates := msg.Serialized.StateNames

	// client-bound indexes when no schema synced
	export := msg.Serialized
	if !s.tracer.Config.SyncSchema.Load() {
		export.StateNames = am.StatesShared(export.StateNames,
			s.tracer.TrackedStates)
		export.Time = export.Time.Filter(s.tracer.TrackedStateIdxs)

		// zero non-tracked for consistent checksums
	} else {
		for i := range allStates {
			if slices.Contains(s.tracer.TrackedStateIdxs, i) {
				continue
			}
			export.Time[i] = 0
		}
	}

	// init cache
	if s.tracer.TrackedStates == nil {
		s.tracer.calcTrackedStates(allStates)
	}

	// memorize
	s.lastPushMx.Lock()
	d := s.lastPushData
	d.MTime = export.Time
	d.QueueTick = export.QueueTick
	d.MTrackedTimeSum = export.Time.Sum(s.tracer.TrackedStateIdxs)
	d.Checksum = Checksum(d.MTrackedTimeSum, d.QueueTick, d.MachTick)
	s.lastPushMx.Unlock()

	// fork and push
	go func() {
		client := s.rpcClient.Load()
		if client == nil {
			return
		}

		s.lockExport.Lock()
		defer s.lockExport.Unlock()

		// send
		err := client.CallWithContext(mach.Context(), ClientSchemaChange.Value,
			msg, &MsgEmpty{})
		mach.AddErr(err, nil)
	}()
}

// PushClient triggers a manual push of an update to the client. It can be
// either a single or a multi update. It can also be throttled and happen later.
func (s *Server) PushClient() {
	c := s.rpcClient.Load()
	if c == nil {
		return
	}

	// push disabled or not ready
	if *s.PushInterval.Load() == 0 || s.Mach.Not1(ssS.HandshakeDone) {
		return
	}

	// skip if currently exporting
	if !s.lockExport.TryLock() {
		s.log("skip parallel export")
		return
	}
	defer s.lockExport.Unlock()

	// collect
	data := s.tracer.DataLatest.Load()
	if data == nil {
		return
	}

	s.lastPushMx.Lock()
	last := *s.lastPushData
	lastPush := s.lastPush
	s.lastPushMx.Unlock()

	// no change
	if last.MTrackedTimeSum == data.MTrackedTimeSum &&
		last.QueueTick == data.QueueTick {

		// s.log("skip no diff")
		return
	}

	// too often
	if time.Since(lastPush) < *s.PushInterval.Load() {
		// s.log("update too soon")
		return
	}

	// sync
	s.log("pushClient:try t%d", data.MTrackedTimeSum)
	var err error
	if s.tracer.Config.SyncMutations.Load() {
		var muts []TracerMutation
		if queue := s.tracer.DataQueue.Swap(nil); queue != nil {
			muts = *queue
		}
		s.tracer.DataLatest.Store(nil)

		err = s.pushUpdateMutations(muts, &last)
	} else {
		err = s.pushUpdateLatest(data, &last)
	}
	if err != nil {
		s.Mach.Remove1(ssS.ClientConnected, nil)
		AddErr(nil, s.Mach, "pushClient", err)

		return
	}
	s.log("pushClient:ok t%d", data.MTrackedTimeSum)

	s.storeLastPush(data)
}

// call via by PushClient
func (s *Server) pushUpdateMutations(
	muts []TracerMutation, last *TracerData,
) error {
	c := s.rpcClient.Load()
	if c == nil {
		return nil
	}
	defer s.Mach.PanicToErr(nil)

	// calculate diffs
	updateMuts := calcUpdateMutations(s.tracer.Config.SyncSchema.Load(), muts,
		last)

	// nothing to push
	if len(updateMuts.MutationType) == 0 {
		return nil
	}

	// notify without a response
	s.CallCount++

	// TODO failsafe retry (stateful)
	return c.Notify(ClientUpdateMutations.Value, updateMuts)
}

// call via by PushClient
func (s *Server) pushUpdateLatest(data, last *TracerData) error {
	c := s.rpcClient.Load()
	if c == nil {
		return nil
	}
	defer s.Mach.PanicToErr(nil)

	// calculate diff
	update := calcUpdate(s.tracer.Config.SyncSchema.Load(), data, last,
		s.tracer.Config.SyncShallowClocks.Load())

	// nothing to push
	if len(update.Indexes) == 0 {
		return nil
	}

	// notify without a response
	s.CallCount++
	// fmt.Printf("[S] update %v\n", update)
	// fmt.Printf("[S] time %v\n", data.mTime)

	// TODO failsafe retry (stateful)
	return c.Notify(ClientUpdate.Value, update)
}

// newMsgMutation creates a new response to a mutation call from the client.
// Requires [s.lockExport]
func (s *Server) newMsgMutation(
	mut am.Result, data *TracerData,
) *MsgSrvMutation {
	r := MsgSrvMutation{Result: mut}
	last := s.lastPushSnapshot()
	// calculate diff
	if s.tracer.Config.SyncMutations.Load() {
		var muts []TracerMutation
		if queue := s.tracer.DataQueue.Swap(nil); queue != nil {
			muts = *queue
		}
		s.tracer.DataLatest.Store(nil)

		r.Mutations = calcUpdateMutations(s.tracer.Config.SyncSchema.Load(), muts,
			last)
	} else {
		r.Update = calcUpdate(s.tracer.Config.SyncSchema.Load(), data,
			last, s.tracer.Config.SyncShallowClocks.Load())
	}

	// fmt.Printf("[S] QueueTick: %d - %d\n", data.queueTick, s.lastPushQTick)
	// fmt.Printf("[S] MachTick: %d - %d\n", data.machTick, s.lastPushMachTick)

	s.storeLastPush(data)

	return &r
}

func (s *Server) storeLastPush(data *TracerData) {
	s.lastPushMx.Lock()
	s.lastPush = time.Now()
	s.lastPushData = data
	s.lastPushMx.Unlock()
}

func (s *Server) lastPushSnapshot() *TracerData {
	s.lastPushMx.Lock()
	defer s.lastPushMx.Unlock()
	ret := *s.lastPushData

	return &ret
}

func (s *Server) newWebsocketHandler(e *am.Event) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		// check origin
		if !wsOriginAllowed(r, s.Opts.AllowedWsOrigins) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"error": "forbidden origin"}`))
			return
		}

		// check API key
		keysPtr := s.AllowedWsPubKeys.Load()
		if keysPtr != nil && len(*keysPtr) > 0 {
			pk := r.Header.Get("X-API-Key")
			if pk == "" {
				rawHeader := r.Header.Get("Sec-WebSocket-Protocol")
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
				_, _ = w.Write([]byte(`{"error": "unauthorized"}`))
				return
			}
		}

		// handle
		ws := &wsHandlerServer{
			s:     s,
			event: e.Export(),
		}
		ws.ServeHTTP(w, r)
	}
}

// ///// ///// /////

// ///// REMOTE METHODS

// ///// ///// /////
// TODO add local errs

func (s *Server) RemoteHello(
	client *rpcClient, req *MsgCliHello, resp *MsgSrvHello,
) error {
	// validate
	if s.Mach.Not1(ssS.Start) {
		return am.ErrCanceled
	}
	if req == nil || req.Id == "" {
		s.Mach.Remove1(ssS.Handshaking, nil)
		AddErrRpcStr(nil, s.Mach, "handshake failed: ID missing")

		return ErrInvalidParams
	}

	// locks
	s.lockCollection.Lock()
	defer s.lockCollection.Unlock()

	// check access TODO test
	authIds := s.AllowedMachIds.Load()
	if authIds != nil && len(*authIds) > 0 && !slices.Contains(*authIds, req.Id) {
		s.Mach.Remove1(ssS.Handshaking, nil)

		return nofmt.Errorf("%w: %d keys, but not '%s'",
			ErrNoAccess, len(*authIds), req.Id)
	}

	// set up sync
	cfg := s.tracer.Config
	cfg.SyncAllowedStates.Store(&req.AllowedStates)
	cfg.SyncSkippedStates.Store(&req.SkippedStates)
	cfg.SyncShallowClocks.Store(req.ShallowClocks)
	cfg.SyncMutations.Store(req.SyncMutations)
	cfg.SyncSchema.Store(req.SyncSchema)

	// prep the mach msg
	export, schema, _ := s.Source.Export()
	s.tracer.calcTrackedStates(export.StateNames)
	s.tracer.Active.Store(true)
	statesCount := len(export.StateNames)
	tTrackedSum := export.Time.Filter(s.tracer.TrackedStateIdxs).Sum(nil)

	// client-bound indexes when no schema synced
	if !req.SyncSchema {
		export.StateNames = am.StatesShared(export.StateNames,
			s.tracer.TrackedStates)
		export.Time = export.Time.Filter(s.tracer.TrackedStateIdxs)

		// zero non-tracked for consistent checksums
	} else {
		for i := range export.StateNames {
			if slices.Contains(s.tracer.TrackedStateIdxs, i) {
				continue
			}
			export.Time[i] = 0
		}
	}
	*resp = MsgSrvHello{
		Serialized:  export,
		StatesCount: uint32(statesCount),
	}

	// return the schema if requested
	if req.SyncSchema {
		if req.SchemaHash == "" ||
			req.SchemaHash != amhelp.SchemaHash(schema) {

			resp.Schema = schema
		}
	}

	// memorize
	s.lastPushMx.Lock()
	s.lastPushData.MTime = export.Time
	s.lastPushData.QueueTick = export.QueueTick
	s.lastPushData.MTrackedTimeSum = tTrackedSum
	s.lastPush = time.Now()
	s.lastPushMx.Unlock()
	s.clientId.Store(&req.Id)

	s.log("RemoteHello: t%v q%d", tTrackedSum, export.QueueTick)
	s.Mach.Add1(ssS.Handshaking, nil)

	// TODO timeout for RemoteHandshake via push loop

	return nil
}

func (s *Server) RemoteHandshake(
	client *rpcClient, _ *MsgEmpty, _ *MsgEmpty,
) error {
	if s.Mach.Not1(ssS.Start) {
		return am.ErrCanceled
	}
	id := s.clientId.Load()
	if id == nil {
		return ErrNoConn
	}
	sum := s.Source.Time(nil).Sum(nil)
	qTick := s.Source.QueueTick()
	s.log("RemoteHandshake: t%v q%d", sum, qTick)

	// accept the client
	s.rpcClient.Store(client)
	s.Mach.Add1(ssS.HandshakeDone, Pass(&A{
		Id: *id,
	}))

	return nil
}

func (s *Server) RemoteAdd(
	_ *rpcClient, req *MsgCliMutation, resp *MsgSrvMutation,
) error {
	//

	if s.Mach.Not1(ssS.Start) {
		return am.ErrCanceled
	}
	s.lockExport.Lock()
	defer s.lockExport.Unlock()

	// validate
	if req.States == nil {
		return ErrInvalidParams
	}

	// typed args
	args := req.Args
	if s.Opts.ArgsUnmarshaller != nil {
		args = s.Opts.ArgsUnmarshaller(args)
	}

	// execute
	var val am.Result
	if req.Event != nil {
		val = s.Source.EvAdd(req.Event, amhelp.IndexesToStates(
			s.Source.StateNames(), req.States,
		), args)
	} else {
		// TODO eval
		val = s.Source.Add(amhelp.IndexesToStates(s.Source.StateNames(),
			req.States), args)
	}
	waitMutation(s.Source, val)

	// return
	data := s.tracer.DataLatest.Load()
	*resp = *s.newMsgMutation(val, data)

	return nil
}

func (s *Server) RemoteAddNS(
	_ *rpcClient, req *MsgCliMutation, _ *MsgEmpty,
) error {
	if s.Mach.Not1(ssS.Start) {
		return am.ErrCanceled
	}
	s.lockExport.Lock()
	defer s.lockExport.Unlock()

	// validate
	if req.States == nil {
		return ErrInvalidParams
	}

	// typed args
	args := req.Args
	if s.Opts.ArgsUnmarshaller != nil {
		args = s.Opts.ArgsUnmarshaller(args)
	}

	// execute TODO event trace
	_ = s.Source.Add(amhelp.IndexesToStates(s.Source.StateNames(), req.States),
		args)

	return nil
}

func (s *Server) RemoteRemove(
	_ *rpcClient, req *MsgCliMutation, resp *MsgSrvMutation,
) error {
	if s.Mach.Not1(ssS.Start) {
		return am.ErrCanceled
	}
	s.lockExport.Lock()
	defer s.lockExport.Unlock()

	// validate
	if req.States == nil {
		return ErrInvalidParams
	}

	// typed args
	args := req.Args
	if s.Opts.ArgsUnmarshaller != nil {
		args = s.Opts.ArgsUnmarshaller(args)
	}

	// execute TODO event trace
	val := s.Source.Remove(amhelp.IndexesToStates(s.Source.StateNames(),
		req.States), args)
	waitMutation(s.Source, val)

	// return
	data := s.tracer.DataLatest.Load()
	*resp = *s.newMsgMutation(val, data)

	return nil
}

func (s *Server) RemoteSet(
	_ *rpcClient, req *MsgCliMutation, resp *MsgSrvMutation,
) error {
	if s.Mach.Not1(ssS.Start) {
		return am.ErrCanceled
	}
	s.lockExport.Lock()
	defer s.lockExport.Unlock()

	// validate
	if req.States == nil {
		return ErrInvalidParams
	}

	// typed args
	args := req.Args
	if s.Opts.ArgsUnmarshaller != nil {
		args = s.Opts.ArgsUnmarshaller(args)
	}

	// execute TODO event trace
	val := s.Source.Set(amhelp.IndexesToStates(s.Source.StateNames(),
		req.States), args)
	waitMutation(s.Source, val)

	// return
	data := s.tracer.DataLatest.Load()
	*resp = *s.newMsgMutation(val, data)

	return nil
}

func (s *Server) RemoteSync(
	_ *rpcClient, _ *MsgEmpty, resp *MsgSrvSync,
) error {
	if s.Mach.Not1(ssS.Start) {
		return am.ErrCanceled
	}
	s.Mach.Add1(ssS.MetricSync, nil)

	*resp = MsgSrvSync{
		Time:      s.Source.Time(nil),
		QueueTick: s.Source.QueueTick(),
	}
	s.log("RemoteSync: [%v]", resp.Time)

	return nil
}

// RemoteArgs returns a list of registered arguments.
func (s *Server) RemoteArgs(
	_ *rpcClient, _ *MsgEmpty, resp *MsgSrvArgs,
) error {
	if s.Mach.Not1(ssS.Start) {
		return am.ErrCanceled
	}

	// args TODO cache
	if s.Args == nil {
		return nil
	}

	ret, err := amhelp.ArgsNames(s.Args)
	if err != nil {
		return err
	}

	(*resp).Args = ret
	return nil
}

// RemoteBye means the client says goodbye and will disconnect shortly.
func (s *Server) RemoteBye(
	_ *rpcClient, _ *MsgEmpty, _ *MsgEmpty,
) error {
	if s.Mach.Not1(ssS.Start) {
		return am.ErrCanceled
	}
	s.log("RemoteBye")

	s.Mach.Remove1(ssS.ClientConnected, Pass(&A{
		Addr: s.Addr,
	}))
	go func() {
		select {
		case <-time.After(100 * time.Millisecond):
			s.log("rpc.Close timeout")
		case <-amhelp.ExecAndClose(func() {
			if c := s.rpcClient.Load(); c != nil {
				_ = c.Close()
			}
		}):
			s.log("rpc.Close")
		}

		time.Sleep(100 * time.Millisecond)
		s.Mach.Remove1(ssS.HandshakeDone, nil)
	}()

	// forget client
	s.rpcClient.Store(nil)
	s.clientId.Store(nil)

	return nil
}

// ///// ///// /////

// ///// MISC

// ///// ///// /////

// BindServer binds RpcReady and HandshakeDone with Add/Remove, to custom
// states.
func BindServer(
	source, target *am.Machine, rpcReady, clientReady string,
) (string, error) {
	// TODO use ampipe.BindMany
	if rpcReady == "" || clientReady == "" {
		return "", nofmt.Errorf("rpcReady and clientConn must be set")
	}

	h := &struct {
		RpcReadyState am.HandlerFinal
		RpcReadyEnd   am.HandlerFinal

		HandshakeDoneState am.HandlerFinal
		HandshakeDoneEnd   am.HandlerFinal
	}{
		RpcReadyState: ampipe.Add(source, target, ssS.RpcReady, rpcReady),
		RpcReadyEnd:   ampipe.Remove(source, target, ssS.RpcReady, rpcReady),

		HandshakeDoneState: ampipe.Add(source, target, ssS.ClientConnected,
			clientReady),
		HandshakeDoneEnd: ampipe.Remove(source, target, ssS.ClientConnected,
			clientReady),
	}

	return source.HandlersBind(h)
}

// BindServerMulti binds RpcReady, ClientConnected, and ClientDisconnected.
// RpcReady is Add/Remove, the other two are Add-only to passed multi states.
func BindServerMulti(
	source, target *am.Machine, rpcReady, clientConn, clientDisconn string,
) (string, error) {
	if rpcReady == "" || clientConn == "" || clientDisconn == "" {
		return "", nofmt.Errorf(
			"rpcReady, clientConn, and clientDisconn must be set")
	}
	// TODO use ampipe.BindMany

	h := &struct {
		RpcReadyState am.HandlerFinal
		RpcReadyEnd   am.HandlerFinal

		HandshakeDoneState am.HandlerFinal
		HandshakeDoneEnd   am.HandlerFinal
	}{
		RpcReadyState: ampipe.Add(source, target, ssS.RpcReady, rpcReady),
		RpcReadyEnd:   ampipe.Remove(source, target, ssS.RpcReady, rpcReady),

		HandshakeDoneState: ampipe.Add(source, target,
			ssS.ClientConnected, clientConn),
		HandshakeDoneEnd: ampipe.Add(source, target,
			ssS.ClientConnected, clientDisconn),
	}

	return source.HandlersBind(h)
}

// BindServerRpcReady bind RpcReady using Add to a custom multi state.
func BindServerRpcReady(source, target *am.Machine,
	rpcReady string,
) (string, error) {
	// TODO use ampipe.Bind
	h := &struct {
		RpcReadyState am.HandlerFinal
	}{
		RpcReadyState: ampipe.Add(source, target, ssS.RpcReady, rpcReady),
	}

	return source.HandlersBind(h)
}

// waitMutation waits until a queued mutation is processed.
func waitMutation(mach am.Api, res am.Result) {
	if res >= am.Queued {
		<-mach.WhenQueue(res)
	}
}

// CalcUpdate calculates a new update based on previously pushed data.
func CalcUpdate(
	syncSchema bool, data, lastPush *TracerData, shallowClocks bool,
) *MsgSrvUpdate {
	return calcUpdate(syncSchema, data, lastPush, shallowClocks)
}

// calcUpdate calculates a new update based on previously pushed data.
func calcUpdate(
	syncSchema bool, data, lastPush *TracerData, shallowClocks bool,
) *MsgSrvUpdate {
	var idxs []uint16
	var ticks []uint32
	if shallowClocks {
		idxs, ticks = genShallowUpdate(syncSchema, data, lastPush)
	} else {
		idxs, ticks = genDeepUpdate(syncSchema, data, lastPush)
	}

	return &MsgSrvUpdate{
		QueueTick: uint16(data.QueueTick - lastPush.QueueTick),
		MachTick:  uint8(data.MachTick - lastPush.MachTick),
		Indexes:   idxs,
		Ticks:     ticks,
		Checksum:  data.Checksum,
	}
}

// calcUpdate calculates a new mutation update based on the queue and previously
// pushed data.
func calcUpdateMutations(
	syncSchema bool, muts []TracerMutation, prev *TracerData,
) *MsgSrvUpdateMuts {
	ret := &MsgSrvUpdateMuts{}
	for i := range muts {
		mut := &muts[i]
		ret.MutationType = append(ret.MutationType, mut.MutType)
		called := make([]uint16, len(mut.CalledIdxs))
		for ii := range mut.CalledIdxs {
			called[ii] = uint16(mut.CalledIdxs[ii])
		}
		ret.CalledStates = append(ret.CalledStates, called)
		ret.Updates = append(ret.Updates, *calcUpdate(syncSchema, &mut.Data, prev,
			false))

		prev = &mut.Data
	}

	return ret
}

func genDeepUpdate(
	syncSchema bool, data, lastPush *TracerData,
) (indexes []uint16, ticks []uint32) {
	indexes = make([]uint16, 0, len(data.Tracked))
	ticks = make([]uint32, 0, len(data.Tracked))

	for trackedIdx := range data.Tracked {
		stateIdx := data.TrackedIdxs[trackedIdx]
		prev := lastPush.MTime
		now := data.MTime

		// client has shorter state names
		pushedIdx := uint16(stateIdx)
		if !syncSchema {
			pushedIdx = uint16(trackedIdx)
		}

		// first call or new schema
		if prev == nil || trackedIdx >= len(prev) {
			if now[trackedIdx] == 0 {
				continue
			}
			indexes = append(indexes, pushedIdx)
			ticks = append(ticks, uint32(now[pushedIdx]))

			// regular update
		} else if prev[pushedIdx] != now[pushedIdx] {
			indexes = append(indexes, pushedIdx)
			ticks = append(ticks, uint32(now[pushedIdx]-prev[pushedIdx]))
		}
	}

	return indexes, ticks
}

func genShallowUpdate(
	syncSchema bool, data, lastPush *TracerData,
) (indexes []uint16, ticks []uint32) {
	indexes = make([]uint16, 0, len(data.Tracked))
	ticks = make([]uint32, 0, len(data.Tracked))

	for trackedIdx := range data.Tracked {
		stateIdx := data.TrackedIdxs[trackedIdx]
		prev := lastPush.MTime
		now := data.MTime

		// client has shorter state names
		pushedIdx := uint16(stateIdx)
		if !syncSchema {
			pushedIdx = uint16(trackedIdx)
		}

		// first call or new schema
		if prev == nil || int(pushedIdx) >= len(prev) {
			if now[pushedIdx] == 0 {
				continue
			}
			indexes = append(indexes, pushedIdx)
			tick := 0
			if am.IsActiveTick(now[pushedIdx]) {
				tick = 1
			}
			ticks = append(ticks, uint32(tick))

			// regular update
		} else if prev[pushedIdx]%2 != now[pushedIdx]%2 {
			indexes = append(indexes, pushedIdx)
			ticks = append(ticks, uint32(1))
		}
	}

	return indexes, ticks
}

// wsOriginAllowed checks the Origin header against the allowed patterns. An
// empty list allows any origin. Patterns can be either hosts or full origins
// and support wildcards, eg "*.example.com".
func wsOriginAllowed(r *http.Request, allowed []string) bool {
	if len(allowed) == 0 {
		return true
	}

	origin := r.Header.Get("Origin")
	if origin == "" {
		return false
	}
	u, err := url.Parse(origin)
	if err != nil || u.Host == "" {
		return false
	}
	host := u.Hostname()

	for _, pattern := range allowed {
		pattern = strings.TrimSpace(pattern)
		if pattern == "" {
			continue
		}
		// full origins as well as bare hosts
		if pu, err := url.Parse(pattern); err == nil && pu.Host != "" {
			if matchWSHost(pu.Hostname(), host) {
				return true
			}
			continue
		}
		if matchWSHost(pattern, host) {
			return true
		}
	}

	return false
}

func matchWSHost(pattern, host string) bool {
	if pattern == host {
		return true
	}
	if strings.Contains(pattern, "*") {
		ok, err := path.Match(pattern, host)
		return err == nil && ok
	}

	return false
}
