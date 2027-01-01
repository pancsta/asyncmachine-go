// Package rpc is a transparent RPC for state machines.
//
//go:generate go run ./gen
package rpc

import (
	"context"
	"encoding/gob"
	"errors"
	"math"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/orsinium-labs/enum"

	"github.com/pancsta/asyncmachine-go/internal/nofmt"
	amhelp "github.com/pancsta/asyncmachine-go/pkg/helpers"
	am "github.com/pancsta/asyncmachine-go/pkg/machine"
	"github.com/pancsta/asyncmachine-go/pkg/rpc/states"
)

func init() {
	gob.Register(am.Relation(0))
}

const (
	// EnvAmRpcLogServer enables machine logging for RPC server.
	EnvAmRpcLogServer = "AM_RPC_LOG_SERVER"
	// EnvAmRpcLogClient enables machine logging for RPC client.
	EnvAmRpcLogClient = "AM_RPC_LOG_CLIENT"
	// EnvAmRpcLogClientVerbose enables machine logging for RPC client in verbose
	// mode.
	EnvAmRpcLogClientVerbose = "AM_RPC_LOG_CLIENT_VERBOSE"
	// EnvAmRpcLogMux enables machine logging for RPC multiplexers.
	EnvAmRpcLogMux = "AM_RPC_LOG_MUX"
	// EnvAmRpcDbg enables env-based debugging for RPC and am-relay components.
	EnvAmRpcDbg = "AM_RPC_DBG"
	// EnvAmReplAddr is a REPL address to listen on. "1" expands to 127.0.0.1:0.
	EnvAmReplAddr = "AM_REPL_ADDR"
	// EnvAmReplDir is a dir path to save the address file as
	// $AM_REPL_DIR/mach-id.addr. Optional.
	EnvAmReplDir = "AM_REPL_DIR"

	WsPathListen = "/listen/"
	WsPathDial   = "/dial/"
)

var ss = states.SharedStates

var Pass = am.Pass

// ErrUnixUnsupported indicates Unix domain sockets are not supported on this
// platform.
var ErrUnixUnsupported = errors.New("unix domain sockets are not supported")

// IsUnixAddr reports whether addr is a Unix domain socket path. Absolute paths
// (/tmp/my.sock) and ./ or ../ relative paths are supported. TCP (host:port)
// and TCP+WS (host:port/path) addresses are not.
func IsUnixAddr(addr string) bool {
	a := strings.TrimSpace(addr)
	if a == "" {
		return false
	}

	// host:port/path is a TCP addr with a WebSocket path
	if i := strings.IndexByte(a, '/'); i > 0 {
		if _, _, err := net.SplitHostPort(a[:i]); err == nil {
			return false
		}
	}
	// host:port, optionally followed by a trailing slash (WS marker)
	if _, _, err := net.SplitHostPort(strings.TrimSuffix(a, "/")); err == nil {
		return false
	}

	return strings.HasPrefix(a, "/") ||
		strings.HasPrefix(a, "./") ||
		strings.HasPrefix(a, "../")
}

// listenAddr creates a TCP or Unix domain socket listener.
func listenAddr(ctx context.Context, addr string) (net.Listener, error) {
	if IsUnixAddr(addr) {
		return listenUnix(ctx, addr)
	}

	return listenTCP(ctx, "tcp4", addr)
}

// dialAddr dials a TCP or Unix domain socket address.
func dialAddr(
	ctx context.Context, addr string, timeout time.Duration,
) (net.Conn, error) {
	if IsUnixAddr(addr) {
		dCtx := ctx
		if timeout > 0 {
			var cancel context.CancelFunc
			dCtx, cancel = context.WithTimeout(ctx, timeout)
			defer cancel()
		}

		return dialUnix(dCtx, addr)
	}

	d := net.Dialer{Timeout: timeout}
	return d.DialContext(ctx, "tcp4", addr)
}

// ///// ///// /////

// ///// TYPES

// ///// ///// /////

// RPC methods

type (
	ServerMethod enum.Member[string]
	ClientMethod enum.Member[string]
)

var (
	// methods define on the server

	ServerAdd       = ServerMethod{"Add"}
	ServerAddNS     = ServerMethod{"AddNS"}
	ServerRemove    = ServerMethod{"Remove"}
	ServerSet       = ServerMethod{"Set"}
	ServerHello     = ServerMethod{"Hello"}
	ServerHandshake = ServerMethod{"Handshake"}
	ServerLog       = ServerMethod{"Log"}
	ServerSync      = ServerMethod{"Sync"}
	ServerArgs      = ServerMethod{"ArgsBase"}
	ServerBye       = ServerMethod{"Close"}

	ServerMethods = enum.New(ServerAdd, ServerAddNS, ServerRemove, ServerSet,
		ServerHello, ServerHandshake, ServerLog, ServerSync, ServerArgs, ServerBye)

	// methods define on the client

	ClientUpdate          = ClientMethod{"ClientSetClock"}
	ClientUpdateMutations = ClientMethod{"ClientSetClockMany"}
	ClientPushAllTicks    = ClientMethod{"ClientPushAllTicks"}
	ClientSendPayload     = ClientMethod{"ClientSendPayload"}
	ClientBye             = ClientMethod{"ClientBye"}
	ClientSchemaChange    = ClientMethod{"SchemaChange"}

	ClientMethods = enum.New(ClientUpdate, ClientPushAllTicks,
		ClientSendPayload, ClientBye, ClientSchemaChange)
)

// MSGS

// TODO perf: shorten names via gob.GobEncoder

// MsgCliHello is the client saying hello to the server.
type MsgCliHello struct {
	// ID of the client saying Hello.
	Id string
	// Client wants to synchronize the schema.
	SyncSchema bool
	// Hash of the current schema, or "". Schema is always full and not affected
	// by [MsgCliHello.AllowedStates] or [MsgCliHello.SkippedStates].
	SchemaHash    string
	SyncMutations bool
	AllowedStates am.S
	SkippedStates am.S
	ShallowClocks bool
	// TODO WhenArgs: []{ map[string]string: token }
}

// MsgSrvHello is the server saying hello to the client.
type MsgSrvHello struct {
	Schema     am.Schema
	Serialized *am.Serialized
	// total source states count
	StatesCount uint32
}

// MsgCliMutation is the client requesting a mutation from the server.
type MsgCliMutation struct {
	States []int
	Args   am.A
	Event  *am.Event
}

// MsgSrvMutation is the server replying to a mutation request for the client.
type MsgSrvMutation struct {
	Update    *MsgSrvUpdate
	Mutations *MsgSrvUpdateMuts
	Result    am.Result
}

// MsgSrvPayload is the server sending a payload to the client.
type MsgSrvPayload struct {
	// Name is used to distinguish different payload types at the destination.
	Name string
	// Destination is an optional machine ID that is supposed to receive the
	// payload. Useful when using rpc.Mux.
	Destination string
	// Data is the payload data. The Consumer has to know the type.
	Data any

	// internal

	// Token is a unique random ID for the payload. Autofilled by the server.
	Token string
	// Source is the machine ID that sent the payload. Autofilled by the server.
	Source string
	// SourceTx is transition ID. Autofilled by the server.
	SourceTx string
}

// MsgSrvSync is the server replying to a full sync request from the client.
type MsgSrvSync struct {
	Time      am.Time
	QueueTick uint64
	MachTick  uint32
}

type MsgSrvArgs struct {
	Args []string
}

// TODO type MsgCliWhenArgs struct {}

// MsgEmpty is an empty message of either the server or client.
type MsgEmpty struct{}

// MsgSrvUpdate is the server telling the client about a net source's update.
type MsgSrvUpdate struct {
	// Indexes of incremented states.
	Indexes []uint16
	// Clock diffs of incremented states.
	// TODO optimize: []uint16 and send 2 updates when needed
	Ticks []uint32
	// TODO optimize: for shallow clocks
	// Active []bool
	// QueueTick is an incremental diff for the queue tick.
	QueueTick uint16
	// MachTick is an incremental diff for the machine tick.
	MachTick uint8
	// Checksum is the modulo of uint16 from all ticks.
	Checksum uint16
	// DBGSum       uint64
	// DBGLastSum   uint64
	// DBGQTick     uint64
	// DBGLastQTick uint64
}

// MsgSrvUpdateMuts is like [MsgSrvUpdate] but contains several clock updates
// (one for each mutation), as well as extra mutation info.
type MsgSrvUpdateMuts struct {
	// TODO mind partially accepted auto states (fake called states).
	// Auto         bool
	MutationType []am.MutationType
	CalledStates [][]uint16
	Updates      []MsgSrvUpdate
}

// clientServerMethods is a shared interface for RPC client/server.
type clientServerMethods interface {
	GetKind() Kind
}

// Kind of the RCP component.
type Kind string

const (
	KindClient Kind = "client"
	KindServer Kind = "server"
)

type ReplOpts struct {
	// optional dir path to save the address file as addrDir/mach-id.addr
	AddrDir string
	// optional channel to send err to, once ready
	ErrCh chan<- error
	// optional channel to send the address to, once ready
	AddrCh chan<- string
	// See [ServerOpts.Args].
	Args []am.ArgsApi
	// See [ServerOpts.ArgsUnmarshaller].
	ArgsUnmarshaller amhelp.ArgsUnmarshallerFn
	// Listen on a WebSocket connection instead of TCP.
	WebSocket bool
	// HTTP URL without proto to tunnel the TCP listen over a WebSocket conn.
	// See WsListenPath.
	WebSocketTunnel string

	// internal

	InternalForceTest bool

	// TODO accept Name
}

// ///// ///// /////

// ///// ARGS TODO update

// ///// ///// /////

const APrefix = "am_rpc"

type Args struct {
	am.ArgsBase `json:"-"`
}

func (Args) ArgsPrefix() string {
	return APrefix
}

// ----- TODO per-state args

// A represents typed arguments of the RPC package. It's a typesafe alternative
// to [am.A].
type A struct {
	Args `json:"-"`

	Id        string `log:"id"`
	Name      string `log:"name"`
	MachTime  am.Time
	QueueTick uint64
	MachTick  uint32
	Addr      string `log:"addr"`
	Err       error
	Method    string `log:"addr"`
	StartedAt time.Time
	Dispose   bool
}

// -----

type AServerPayload struct {
	Args `json:"-"`

	Name    string `log:"name"`
	Payload *MsgSrvPayload
}

func (AServerPayload) ArgsState() string {
	return ssC.ServerPayload
}

// -----

type AClientConnected struct {
	Args `json:"-"`

	Client *rpcClient
}

func (AClientConnected) ArgsState() string {
	return ssS.ClientConnected
}

// ----- RPC boilerplate

// ArgsRpc will be available in the REPL.
var ArgsRpc = []am.ArgsApi{A{}}

func init() {
	for _, arg := range ArgsRpc {
		gob.Register(arg)
	}
}

// // DEBUG for perf testing TODO tag
// type MsgSrvUpdate am.Time

// ///// ///// /////

// ///// RPC APIS

// ///// ///// /////

// serverRpcMethods is the main RPC server's exposed methods.
type serverRpcMethods interface {
	// rpc

	RemoteHello(client *rpcClient, args *MsgCliHello, resp *MsgSrvHello) error

	// mutations

	RemoteAdd(
		client *rpcClient, args *MsgCliMutation, resp *MsgSrvMutation) error
	RemoteRemove(
		client *rpcClient, args *MsgCliMutation, resp *MsgSrvMutation) error
	RemoteSet(
		client *rpcClient, args *MsgCliMutation, reply *MsgSrvMutation) error
}

// clientRpcMethods is the RPC server exposed by the RPC client for bi-di comm.
type clientRpcMethods interface {
	RemoteUpdate(worker *rpcClient, args *MsgSrvUpdate, resp *MsgEmpty) error
	RemoteUpdateMutations(
		worker *rpcClient, args *MsgSrvUpdateMuts, resp *MsgEmpty) error
	RemoteSendingPayload(
		worker *rpcClient, file *MsgSrvPayload, resp *MsgEmpty) error
	RemoteSendPayload(
		worker *rpcClient, file *MsgSrvPayload, resp *MsgEmpty) error
}

// ///// ///// /////

// ///// ERRORS

// ///// ///// /////

// sentinel errors

var (
	// ErrClient group

	ErrInvalidParams = errors.New("invalid params")
	ErrInvalidResp   = errors.New("invalid response")
	ErrRpc           = errors.New("rpc")
	ErrNoAccess      = errors.New("no access")
	ErrNoConn        = errors.New("not connected")
	ErrDestination   = errors.New("wrong destination")

	// ErrNetwork group

	ErrNetwork        = errors.New("network error")
	ErrNetworkTimeout = errors.New("network timeout")

	// TODO ErrDelivery
)

// wrapping error setters

func AddErrRpcStr(e *am.Event, mach *am.Machine, msg string) am.Result {
	err := nofmt.Errorf("%w: %s", ErrRpc, msg)
	return mach.EvAddErrState(e, ss.ErrRpc, err, nil)
}

func AddErrParams(e *am.Event, mach *am.Machine, err error) am.Result {
	err = nofmt.Errorf("%w: %w", ErrInvalidParams, err)
	return mach.AddErrState(ss.ErrRpc, err, nil)
}

func AddErrResp(e *am.Event, mach *am.Machine, err error) am.Result {
	err = nofmt.Errorf("%w: %w", ErrInvalidResp, err)
	return mach.AddErrState(ss.ErrRpc, err, nil)
}

func AddErrNetwork(e *am.Event, mach *am.Machine, err error) am.Result {
	return mach.AddErrState(ss.ErrNetwork, err, nil)
}

func AddErrNetworkTimeout(e *am.Event, mach *am.Machine, err error) am.Result {
	return mach.AddErrState(ss.ErrNetworkTimeout, err, nil)
}

func AddErrNoConn(e *am.Event, mach *am.Machine, err error) am.Result {
	err = nofmt.Errorf("%w: %w", ErrNoConn, err)
	return mach.AddErrState(ss.ErrNetwork, err, nil)
}

// AddErr detects sentinels from error msgs and calls the proper error setter.
// TODO also return error for compat
func AddErr(e *am.Event, mach *am.Machine, msg string, err error) {
	if msg != "" {
		err = nofmt.Errorf("%w: %s", err, msg)
	}

	if strings.HasPrefix(err.Error(), "gob: ") {
		AddErrResp(e, mach, err)
	} else if strings.Contains(err.Error(), "rpc2: can't find method") {
		AddErrRpcStr(e, mach, err.Error())
	} else if strings.Contains(err.Error(), "connection is shut down") ||
		strings.Contains(err.Error(), "unexpected EOF") {

		// TODO bind to sentinels io.ErrUnexpectedEOF, rpc2.ErrShutdown
		mach.AddErrState(ss.ErrRpc, err, nil)
	} else if strings.Contains(err.Error(), "timeout") {
		AddErrNetwork(e, mach, errors.Join(err, ErrNetworkTimeout))
	} else if _, ok := err.(*net.OpError); ok {
		AddErrNetwork(e, mach, err)
	} else {
		mach.AddErr(err, nil)
	}
}

// ExceptionHandler is a shared exception handler for RPC server and
// client.
type ExceptionHandler struct {
	*am.ExceptionHandler
}

var _ = ss.Exception

func (h *ExceptionHandler) ExceptionEnter(e *am.Event) bool {
	args := am.ParseArgs[A](e.Args)
	mach := e.Machine()

	isRpcClient := mach.Has(am.S{ssC.Disconnecting, ssC.Disconnected})
	if errors.Is(args.Err, ErrNetwork) && isRpcClient &&
		mach.Any1(ssC.Disconnecting, ssC.Disconnected) {

		// skip network errors on client disconnect
		e.Machine().Log("ignoring ErrNetwork on Disconnecting/Disconnected")
		return false
	}

	return true
}

// ///// ///// /////

// ///// LOGGER

// ///// ///// /////

type semLogger struct {
	mach    *NetworkMachine
	steps   atomic.Bool
	graph   atomic.Bool
	pipes   []am.Pipe
	pipesMx sync.Mutex
}

// implement [SemLogger]
var _ am.SemLogger = &semLogger{}

func (s *semLogger) SetArgsMapper(mapper am.LogArgsMapperFn) {
	// TODO
}

func (s *semLogger) SetArgsMapperDef(additional ...string) {
	// TODO
}

func (s *semLogger) ArgsMapper() am.LogArgsMapperFn {
	// TODO
	return nil
}

func (s *semLogger) EnableId(val bool) {
	s.mach.logId.Store(val)
}

func (s *semLogger) IsId() bool {
	return s.mach.logId.Load()
}

func (s *semLogger) SetLogger(fn am.LoggerFn) {
	if fn == nil {
		s.mach.logger.Store(nil)

		return
	}
	s.mach.logger.Store(&fn)
}

func (s *semLogger) Logger() am.LoggerFn {
	if l := s.mach.logger.Load(); l != nil {
		return *l
	}

	return nil
}

func (s *semLogger) SetLevel(lvl am.LogLevel) {
	s.mach.logLevel.Store(&lvl)
}

func (s *semLogger) Level() am.LogLevel {
	return *s.mach.logLevel.Load()
}

func (s *semLogger) SetEmpty(lvl am.LogLevel) {
	var logger am.LoggerFn = func(_ am.LogLevel, msg string, args ...any) {
		// no-op
	}
	s.mach.logger.Store(&logger)
	s.mach.logLevel.Store(&lvl)
}

func (s *semLogger) SetSimple(
	logf func(format string, args ...any), level am.LogLevel,
) {
	var logger am.LoggerFn = func(_ am.LogLevel, msg string, args ...any) {
		logf(msg, args...)
	}
	s.mach.logger.Store(&logger)
	s.mach.logLevel.Store(&level)
}

func (s *semLogger) AddPipeOut(isAdd bool, sourceState, targetMach string) {
	if !s.IsGraph() {
		return
	}

	kind := "remove"
	if isAdd {
		kind = "add"
	}
	s.mach.log(am.LogOps, "[pipe-out:%s] %s to %s", kind, sourceState,
		targetMach)

	// store
	s.pipesMx.Lock()
	defer s.pipesMx.Unlock()
	s.pipes = append(s.pipes, am.Pipe{
		IsAdd:       isAdd,
		SourceState: sourceState,
		TargetMach:  targetMach,
	})
}

func (s *semLogger) AddPipeIn(isAdd bool, targetState, sourceMach string) {
	if !s.IsGraph() {
		return
	}

	kind := "remove"
	if isAdd {
		kind = "add"
	}
	s.mach.log(am.LogOps, "[pipe-in:%s] %s from %s", kind, targetState,
		sourceMach)

	// store
	s.pipesMx.Lock()
	defer s.pipesMx.Unlock()
	s.pipes = append(s.pipes, am.Pipe{
		IsAdd:       isAdd,
		TargetState: targetState,
		SourceMach:  sourceMach,
	})
}

func (s *semLogger) RemovePipes(machId string) {
	if !s.IsGraph() {
		return
	}

	s.mach.log(am.LogOps, "[pipe:gc] %s", machId)

	s.pipesMx.Lock()
	defer s.pipesMx.Unlock()
	s.pipes = slices.DeleteFunc(s.pipes, func(p am.Pipe) bool {
		return p.SourceMach == machId || p.TargetMach == machId
	})
}

func (s *semLogger) Pipes() []*am.LogEntry {
	if !s.IsGraph() {
		return nil
	}

	s.pipesMx.Lock()
	defer s.pipesMx.Unlock()

	ret := make([]*am.LogEntry, len(s.pipes))
	for i, p := range s.pipes {
		kind := "remove"
		if p.IsAdd {
			kind = "add"
		}

		// outbound
		var text string
		if p.SourceState != "" {
			text = nofmt.Sprintf("[pipe-out:%s] %s to %s", kind, p.SourceState,
				p.TargetMach)
		} else {
			text = nofmt.Sprintf("[pipe-in:%s] %s from %s", kind, p.TargetState,
				p.SourceMach)
		}
		ret[i] = &am.LogEntry{
			Level: am.LogOps,
			Text:  text,
		}
	}

	return ret
}

func (s *semLogger) SetTags() {
	if !s.IsGraph() {
		return
	}

	s.mach.log(am.LogOps, "[tags] #%s", slices.Concat(s.mach.Tags()))
}

func (s *semLogger) IsSteps() bool {
	return s.steps.Load()
}

func (s *semLogger) EnableSteps(enable bool) {
	s.steps.Store(enable)
}

func (s *semLogger) IsGraph() bool {
	return s.graph.Load()
}

func (s *semLogger) EnableGraph(enable bool) {
	s.graph.Store(enable)
}

// TODO more data types

func (s *semLogger) EnableStateCtx(val bool) {
	// TODO
}

func (s *semLogger) IsStateCtx() bool {
	return true
}

func (s *semLogger) EnableWhen(val bool) {
	// TODO
}

func (s *semLogger) IsWhen() bool {
	return true
}

func (s *semLogger) EnableArgs(val bool) {
	// TODO params for synthetic log
}

func (s *semLogger) IsArgs() bool {
	return true
}

func (s *semLogger) EnableQueued(val bool) {
	// TODO
}

func (s *semLogger) IsQueued() bool {
	return true
}

func (s *semLogger) EnableCan(enable bool) {
	// TODO
}

func (s *semLogger) IsCan() bool {
	return true
}

// ///// ///// /////

// ///// REMOTE HANDLERS

// ///// ///// /////
// handler represents a single event consumer, synchronized by channels.
type handler struct {
	h   any
	id  string
	num int
	mx  sync.Mutex
	// TODO
	opts  *am.BindOpts
	isMap bool

	// maps
	negotiations map[string]am.HandlerNegotiation
	finals       map[string]am.HandlerFinal

	// reflect
	methods      *reflect.Value
	methodCache  map[string]reflect.Value
	missingCache map[string]struct{}
}

// ///// ///// /////

// ///// TRACERS

// ///// ///// /////

type TracerData struct {
	MTrackedTimeSum uint64
	// MTime is full machine time
	MTime     am.Time
	QueueTick uint64
	MachTick  uint32
	// tracked-states-only Checksum
	Checksum uint16
	Tracked  am.S
	// Tracked idx -> machine idx
	TrackedIdxs []int
	// mach time on the client according to tracked states
	// TODO?
	// mTimeSumClient uint64
}

type TracerMutation struct {
	MutType    am.MutationType
	CalledIdxs []int
	Data       TracerData
}

type SourceConfig struct {
	// sync all mutations, one by one
	// Useful for per-tick subscriptions and handler call mirroring.
	SyncMutations atomic.Bool
	// allowlist for tracked states
	SyncAllowedStates atomic.Pointer[am.S]
	// exclude these states from tracked states
	SyncSkippedStates atomic.Pointer[am.S]
	// pull the schema from the source
	SyncSchema atomic.Bool
	// sync only active / inactive (max +1 tick per state or +2 for multi states)
	SyncShallowClocks atomic.Bool
}

// SourceTracer is a tracer for source state-machines, used by the RPC server
// to produce updates for the RPC client.
type SourceTracer struct {
	*am.TracerNoOp

	// Config holds the synchronization configuration.
	Config *SourceConfig
	// Active enables transition collection.
	Active atomic.Bool
	// DataLatest is the latest collected tracer data.
	DataLatest atomic.Pointer[TracerData]
	// DataQueue contains unsent mutation updates.
	DataQueue atomic.Pointer[[]TracerMutation]

	// TrackedStates is the list of states this tracer is syncing.
	TrackedStates am.S
	// TrackedStateIdxs maps tracked states to machine indexes.
	TrackedStateIdxs []int
}

func NewSourceTracer(id string, config *SourceConfig) *SourceTracer {
	if config == nil {
		config = &SourceConfig{}
	}
	t := &SourceTracer{
		TracerNoOp: &am.TracerNoOp{Id: id},
		Config:     config,
	}
	t.DataLatest.Store(&TracerData{
		QueueTick: 1,
		Checksum:  Checksum(0, 1, 0),
	})

	return t
}

// tracing

func (t *SourceTracer) TransitionEnd(tx *am.Transition) {
	if !t.Active.Load() {
		return
	}

	srcMach := tx.MachApi

	// init cache
	allStates := srcMach.StateNames()
	if t.TrackedStates == nil {
		t.calcTrackedStates(allStates)
	}

	qTick := srcMach.QueueTick()
	machTick := srcMach.MachineTick()
	mTime := srcMach.Time(nil)
	trackedTSum := mTime.Sum(t.TrackedStateIdxs)

	// filter the time slice
	if !t.Config.SyncSchema.Load() {
		mTime = mTime.Filter(t.TrackedStateIdxs)
	}
	if t.Config.SyncShallowClocks.Load() {
		mTime = am.NewTime(mTime, mTime.ActiveStates(nil))
		trackedTSum = mTime.Sum(t.TrackedStateIdxs)
	}

	// update
	d := &TracerData{
		MTime:           mTime,
		MTrackedTimeSum: trackedTSum,
		// mTimeSumClient: mTimeClient.Sum(nil),
		QueueTick:   qTick,
		MachTick:    machTick,
		Checksum:    Checksum(trackedTSum, qTick, machTick),
		Tracked:     t.TrackedStates,
		TrackedIdxs: t.TrackedStateIdxs,
	}
	t.DataLatest.Store(d)

	// mutations
	if t.Config.SyncMutations.Load() {
		mut := tx.Mutation
		// skip non-tracked called states
		called := slices.DeleteFunc(mut.Called, func(idx int) bool {
			return !slices.Contains(t.TrackedStateIdxs, idx)
		})
		appendMutation(t, TracerMutation{
			MutType:    mut.Type,
			CalledIdxs: called,
			Data:       *d,
		})
	}
}

// appendMutation adds a mutation to the queue without locks.
func appendMutation(t *SourceTracer, mut TracerMutation) {
	for {
		old := t.DataQueue.Load()
		var oldQueue []TracerMutation
		if old != nil {
			oldQueue = *old
		}

		queue := make([]TracerMutation, len(oldQueue)+1)
		copy(queue, oldQueue)
		queue[len(oldQueue)] = mut

		if t.DataQueue.CompareAndSwap(old, &queue) {
			return
		}
	}
}

// internal

func (t *SourceTracer) calcTrackedStates(states am.S) {
	t.TrackedStates = states
	if allowed := t.Config.SyncAllowedStates.Load(); allowed != nil &&
		*allowed != nil {
		t.TrackedStates = am.StatesShared(t.TrackedStates, *allowed)
	}
	if skipped := t.Config.SyncSkippedStates.Load(); skipped != nil &&
		*skipped != nil {
		t.TrackedStates = am.StatesDiff(t.TrackedStates, *skipped)
	}
	t.TrackedStateIdxs = make([]int, len(t.TrackedStates))
	for i, name := range t.TrackedStates {
		t.TrackedStateIdxs[i] = slices.Index(states, name)
	}
}

// ///// ///// /////

// ///// MISC

// ///// ///// /////

func EnableDebuggingRpc(verbose bool) {
	_ = os.Setenv(EnvAmRpcLogClient, "1")
	_ = os.Setenv(EnvAmRpcLogServer, "1")
	_ = os.Setenv(EnvAmRpcLogMux, "1")
	_ = os.Setenv(EnvAmRpcDbg, "1")
	_ = os.Setenv(amhelp.EnvAmHealthcheck, "1")
	if verbose {
		_ = os.Setenv(EnvAmRpcLogClientVerbose, "1")
	}
}

// MachReplEnv sets up a machine for a REPL connection in case AM_REPL_ADDR env
// var is set. See MachRepl.
func MachReplEnv(mach am.Api, opts *ReplOpts) (error, <-chan error) {
	if opts == nil {
		opts = &ReplOpts{}
	}
	addr := os.Getenv(EnvAmReplAddr)
	dir := os.Getenv(EnvAmReplDir)

	switch addr {
	case "":
		return nil, nil
	case "1":
		// expand 1 to default in [MachRepl]
		addr = ""
	}

	// MachRepl closes errCh
	errCh := make(chan error, 1)
	opts2 := &ReplOpts{
		AddrDir:          dir,
		ErrCh:            errCh,
		Args:             opts.Args,
		ArgsUnmarshaller: opts.ArgsUnmarshaller,
	}
	var err error
	if runtime.GOOS == "wasm" {
		var s *Server
		s, err = MachReplWs(mach, addr, opts2)
		s.Start(nil)
	} else {
		err = MachRepl(mach, addr, opts2)
	}

	return err, errCh
}

// MachRepl sets up a machine for a REPL connection, which allows for
// mutations, like any other RPC connection. See [/tools/cmd/arpc] for usage.
//
// addr: address to listen on, defaults to 127.0.0.1:0
// addrDir: optional dir path to save the address file as addrDir/mach-id.addr
// addrCh: optional channel to send the address to, once ready
// errCh: optional channel for errors
func MachRepl(mach am.Api, addr string, opts *ReplOpts) error {
	if opts == nil {
		opts = &ReplOpts{}
	}
	addrDir := opts.AddrDir
	addrCh := opts.AddrCh
	errCh := opts.ErrCh

	if amhelp.IsTestRunner() && !opts.InternalForceTest {
		return nil
	}

	if addr == "" {
		addr = "127.0.0.1:0"
	}

	if len(mach.Handlers()) > 0 && !mach.Has(ssSs.Names()) {
		err := nofmt.Errorf(
			"%w: REPL source has to implement pkg/rpc/states/StateSourceStatesDef",
			am.ErrSchema,
		)

		return err
	}

	mux, err := NewMux(mach.Context(), addr, "repl-"+mach.Id(), mach, &MuxOpts{
		Parent:           mach,
		Args:             opts.Args,
		ArgsUnmarshaller: opts.ArgsUnmarshaller,
	})
	if err != nil {
		return err
	}
	mux.Start(nil)

	if addrCh == nil && addrDir == "" {
		if errCh != nil {
			close(errCh)
		}

		return nil
	}

	go func() {
		// dispose ret channels
		defer func() {
			if errCh != nil {
				close(errCh)
			}
			if addrCh != nil {
				close(addrCh)
			}
		}()

		// prep the dir
		dirOk := false
		if addrDir != "" {
			if _, err := os.Stat(addrDir); os.IsNotExist(err) {
				err := os.MkdirAll(addrDir, 0o755)
				if err == nil {
					dirOk = true
				} else if errCh != nil {
					errCh <- err
				}
			} else {
				dirOk = true
			}
		}

		// wait for an addr
		<-mux.Mach.When1(ssM.Ready, nil)
		if addrCh != nil {
			addrCh <- mux.Addr
		}

		// save to dir
		if dirOk && addrDir != "" {
			err = os.WriteFile(
				// -repl suffix coz args unmarshallers break aRPC
				filepath.Join(addrDir, mach.Id()+"-repl.addr"),
				[]byte(mux.Addr), 0o644,
			)
			if errCh != nil {
				errCh <- err
			}
		}
	}()

	return nil
}

// MachReplWs is a non-muxed REPL over WebSocket, See [MachRepl]. The returned
// server has to be started manually (and can be configured beforehand).
func MachReplWs(mach am.Api, addr string, opts *ReplOpts) (*Server, error) {
	if opts == nil {
		opts = &ReplOpts{}
	}
	addrDir := opts.AddrDir
	addrCh := opts.AddrCh
	errCh := opts.ErrCh

	if amhelp.IsTestRunner() {
		return nil, nil
	}

	if IsUnixAddr(addr) {
		return nil, nofmt.Errorf("WebSocket REPL not supported for Unix sockets")
	}

	if addr == "" {
		addr = "127.0.0.1:0"
	}

	if len(mach.Handlers()) > 0 && !mach.Has(ssSs.Names()) {
		err := nofmt.Errorf(
			"%w: REPL source has to implement pkg/rpc/states/StateSourceStatesDef",
			am.ErrSchema,
		)

		return nil, err
	}

	s, err := NewServer(mach.Context(), addr, "repl-"+mach.Id(), mach,
		&ServerOpts{
			Parent:           mach,
			Args:             opts.Args,
			ArgsUnmarshaller: opts.ArgsUnmarshaller,
			WebSocket:        opts.WebSocket,
			WebSocketTunnel:  opts.WebSocketTunnel,
		})
	if err != nil {
		return nil, err
	}
	s.Addr = addr
	s.Source = mach

	if addrCh == nil && addrDir == "" {
		if errCh != nil {
			close(errCh)
		}

		return s, nil
	}

	go func() {
		// dispose ret channels
		defer func() {
			if errCh != nil {
				close(errCh)
			}
			if addrCh != nil {
				close(addrCh)
			}
		}()

		// prep the dir
		dirOk := false
		if addrDir != "" {
			if _, err := os.Stat(addrDir); os.IsNotExist(err) {
				err := os.MkdirAll(addrDir, 0o755)
				if err == nil {
					dirOk = true
				} else if errCh != nil {
					errCh <- err
				}
			} else {
				dirOk = true
			}
		}

		// wait for an addr
		<-s.Mach.When1(ssS.Ready, nil)
		if addrCh != nil {
			addrCh <- s.Addr
		}

		// save to dir
		if dirOk && addrDir != "" {
			err = os.WriteFile(
				filepath.Join(addrDir, mach.Id()+".addr"),
				// add / HTTP path suffix (mark as WS)
				[]byte(s.Addr+"/"), 0o644,
			)
			if errCh != nil {
				errCh <- err
			}
		}
	}()

	return s, nil
}

// // DEBUG for perf testing
// func NewClockMsg(before, after am.Time) MsgSrvUpdate {
//	return MsgSrvUpdate(after)
// }
//
// // DEBUG for perf testing
// func clockFromUpdate(before am.Time, msg MsgSrvUpdate) am.Time {
//	return am.Time(msg)
// }

// Checksum calculates a short checksum of current machine time and ticks.
func Checksum(mTime uint64, qTick uint64, machTick uint32) uint16 {
	// TODO add index of active states to the checksum
	return uint16(mTime + qTick + uint64(machTick)%math.MaxUint16)
}

// WsListenPath creates a WebSocket remote listen URL path.
// Eg /listen/MyMach/localhost:1234
func WsListenPath(machId, addr string) string {
	return WsPathListen + machId + "/" + addr
}

// WsDialPath creates a WebSocket dial listen URL path.
// Eg /dial/MyMach/localhost:1234
func WsDialPath(machId, addr string) string {
	return WsPathDial + machId + "/" + addr
}

// isNetTimeout reports whether err is a network or context timeout.
func isNetTimeout(err error) bool {
	if errors.Is(err, context.DeadlineExceeded) {
		return true
	}

	var netErr net.Error
	return errors.As(err, &netErr) && netErr.Timeout()
}
