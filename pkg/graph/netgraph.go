package graph

// TODO NetworkGraph as state machine

import (
	"context"
	"crypto/cipher"
	crand "crypto/rand"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"math/rand/v2"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"
	"github.com/vmihailenco/msgpack/v5"
	"golang.org/x/crypto/chacha20poly1305"

	gtypes "github.com/pancsta/asyncmachine-go/pkg/graph/types"
	amhelp "github.com/pancsta/asyncmachine-go/pkg/helpers"
	am "github.com/pancsta/asyncmachine-go/pkg/machine"
	"github.com/pancsta/asyncmachine-go/pkg/rpc"
)

// ErrGraphDrop indicates a test-injected dropped graph update.
var ErrGraphDrop = errors.New("graph update dropped")

// errNoDb is returned when a GQL DB operation is requested without a Db.
var errNoDb = errors.New("graph: Db is nil")

// errNoHistory is returned when a history operation is requested without a
// [HistoryGraph].
var errNoHistory = errors.New("graph: history is nil")

// SchemaInfo describes a source schema for remote graph mirroring.
type SchemaInfo struct {
	Schema      am.Schema
	StatesIndex am.S
}

// NetTracer is a graph source backed by a [rpc.SourceTracer].
type NetTracer struct {
	*rpc.SourceTracer

	// Mach is the source machine.
	Mach am.Api
	// MachId is the source machine ID.
	MachId string
	// SchemaHash identifies the source machine schema.
	SchemaHash string
	// DataLatestSent is the latest graph data sent for this source.
	DataLatestSent *NetTracerData
	// Tags is the last successfully sent tag list.
	Tags []string
	// TagsTime is the machine time of the latest change in tags.
	TagsTime uint64
}

func (t *NetTracer) SchemaChange(mach am.Api, oldSchema am.Schema) {
	t.SchemaHash = amhelp.SchemaHash(mach.Schema())
}

// NetTracerData is a tracer snapshot decorated with source metadata.
type NetTracerData struct {
	*rpc.TracerData

	// MachId is the source machine ID.
	MachId string
	// SchemaHash identifies the source machine schema.
	SchemaHash string
}

// MsgGraphReqSerialized is when the sender requests a resend of full data
// for mach ID
type MsgGraphReqSerialized struct {
	// MachId is the ID of the machine to resend in full serialized form.
	MachId string `json:"m" msgpack:"m"`
}

// MsgGraphUpdate is a diff update pushed to sinks.
type MsgGraphUpdate struct {
	*rpc.MsgSrvUpdate `json:"u,omitempty" msgpack:"u"`

	// MachId is the machine's ID.
	MachId string `json:"i" msgpack:"i"`
	// MTimeSum is the machine's time, used as a history ID.
	MTimeSum uint64 `json:"m"`
	// SchemaHash identifies the machine's schema.
	SchemaHash string `json:"s" msgpack:"s"`
	// TagsTime is the machine time of the latest change in tags.
	TagsTime uint64 `json:"tt" msgpack:"tt"`

	// Parent is the machine's parent ID. TODO cache
	Parent string `json:"p,omitempty" msgpack:"p"`
	// Tags are the source machine tags. nil means unchanged.
	Tags []string `json:"t" msgpack:"t"`
}

const (
	// sink dial backoff bounds for reconnects.
	sinkDialBackoffMin = 50 * time.Millisecond
	sinkDialBackoffMax = 5 * time.Second
	// dbSyncChunk is the max number of machines synced to the DB per tick, so a
	// burst doesn't block readers for its whole duration.
	dbSyncChunk = 8
)

// ///// ///// /////

// ///// NET GRAPH

// ///// ///// /////

// NetworkGraph transports directional graph updates over UDP using the standard
// library and [GraphUpdate] as the wire message.
type NetworkGraph struct {
	// Addr is the local UDP listen address.
	Addr string
	// Graph is the graph being mirrored.
	Graph *Graph
	// Db optionally mirrors all graph changes into a graph database.
	// See [DbGraph] and pkg/graph/frogql ("frogql" build tag).
	// TODO expose via HTTP+JSON, open way for more transports later
	Db gtypes.DbGraph
	// PushInterval is the interval for emitting clock updates. 0 disables
	// periodic updates.
	PushInterval time.Duration
	// Json uses Json instead of msgpack for the wire format.
	Json bool
	// Logger is used for diagnostics. Defaults to [slog.Default].
	Logger *slog.Logger
	// SchemaStore maps schema hashes to source schemas.
	// TODO migrate to am.Serialized
	SchemaStore map[string]SchemaInfo
	// MissingSchemas contains schema hashes seen in updates but not yet
	// registered in SchemaStore.
	MissingSchemas map[string]struct{}

	// tests injections

	// Enable random drops of broadcast messages.
	TestBroadcastRandomDrops atomic.Bool
	// TODO MetricsEnabled atomic.Bool
	// MetricResendRequests counts sent MsgGraphReqSerialized messages.
	MetricResendRequests atomic.Int32
	MetricUpdateTooOld   atomic.Int32
	// MetricResendsHandled counts handled MsgGraphReqSerialized messages.
	MetricResendsHandled atomic.Int32
	// MetricReconnects counts successful sink dials, incl. reconnects.
	MetricReconnects atomic.Int32

	schemaStoreMx sync.Mutex

	relayPendingMx sync.Mutex
	relayPending   map[string]struct{}
	relaySentMx    sync.Mutex
	relaySent      map[string]*am.Serialized

	listener    net.PacketConn
	readBufSize int
	sinkLocal   string
	// cipher optionally encrypts all datagrams of this graph.
	cipher *Cipher
	// dial creates a datagram conn to a sink address. Overridable for tests.
	dial func(addr string) (net.Conn, error)
	ctx  context.Context

	tracedMx sync.Mutex
	traced   []*NetTracer

	sinksMx      sync.Mutex
	sinks        map[string]net.Conn
	sinkRetry    map[string]chan struct{}
	sinkStop     chan struct{}
	sinkStopOnce sync.Once

	dbSrvMx   sync.Mutex
	dbSrv     *Server
	dbHandler *Server

	// coalesced clock syncs to the DB
	dbPendingMx sync.Mutex
	dbPending   map[string]struct{}
	dbDone      chan struct{}
	dbDoneOnce  sync.Once
	dbLoopOnce  sync.Once
}

// NetworkGraphOpts configures a new [NetworkGraph].
type NetworkGraphOpts struct {
	// Db optionally mirrors all graph changes into a graph database.
	Db gtypes.DbGraph
	// PushInterval overrides the default clock emit interval.
	PushInterval time.Duration
	// ReadBufSize overrides the UDP read buffer size. Defaults to 64KB.
	ReadBufSize int
	// SinkLocalAddr optionally binds sinks to a specific local address, eg
	// "127.1.2.3:0". Useful when many sinks share the default local address.
	SinkLocalAddr string
	// Listener optionally creates the datagram listener. Useful for tests and
	// custom transports, nil uses UDP.
	Listener func(addr string) (net.PacketConn, error)
	// Dial optionally creates a datagram sink conn. Useful for tests and custom
	// transports, nil uses UDP.
	Dial func(addr string) (net.Conn, error)
	// Cipher optionally encrypts all graph datagrams with a PSK. The same keys
	// must be configured on peers. See [NewCipher].
	Cipher *Cipher
}

// NewNetworkGraph creates a NetworkGraph listening on addr and mirroring g.
func NewNetworkGraph(
	ctx context.Context, addr string, g *Graph, opts ...NetworkGraphOpts,
) (*NetworkGraph, error) {
	if g == nil {
		return nil, errors.New("graph is nil")
	}

	listen := listenUDP
	var dial func(addr string) (net.Conn, error)
	var cr *Cipher
	if len(opts) > 0 {
		if opts[0].Listener != nil {
			listen = opts[0].Listener
		}
		if opts[0].Dial != nil {
			dial = opts[0].Dial
		}
		cr = opts[0].Cipher
	}
	conn, err := listen(addr)
	if err != nil {
		return nil, err
	}
	if cr != nil {
		conn = cr.WrapPacketConn(conn)
	}

	n := &NetworkGraph{
		Addr:           conn.LocalAddr().String(),
		Graph:          g,
		PushInterval:   250 * time.Millisecond,
		Logger:         slog.Default(),
		SchemaStore:    make(map[string]SchemaInfo),
		MissingSchemas: make(map[string]struct{}),

		relayPending: make(map[string]struct{}),
		relaySent:    make(map[string]*am.Serialized),
		dbPending:    make(map[string]struct{}),
		dbDone:       make(chan struct{}),
		listener:     conn,
		readBufSize:  64 * 1024,
		cipher:       cr,
		ctx:          ctx,
		sinks:        make(map[string]net.Conn),
		sinkRetry:    make(map[string]chan struct{}),
		sinkStop:     make(chan struct{}),
	}

	if len(opts) > 0 {
		if opts[0].Db != nil {
			n.Db = opts[0].Db
		}
		if opts[0].PushInterval > 0 {
			n.PushInterval = opts[0].PushInterval
		}
		if opts[0].ReadBufSize > 0 {
			n.readBufSize = opts[0].ReadBufSize
		}
		n.sinkLocal = opts[0].SinkLocalAddr
	}

	// use the default dialer unless overridden
	if dial == nil {
		n.dial = n.dialUDP
	} else {
		n.dial = dial
	}
	if n.cipher != nil {
		dialFn := n.dial
		n.dial = func(addr string) (net.Conn, error) {
			c, err := dialFn(addr)
			if err != nil {
				return nil, err
			}
			return n.cipher.WrapConn(c), nil
		}
	}

	// fork loops
	go n.receiveFromUpstream()
	if n.PushInterval > 0 {
		go n.broadcastLoop(n.PushInterval)
	}

	return n, nil
}

// TraceMach adds a machine to the mirrored graph and starts emitting its clock
// updates. It returns the tracer ID used by the source machine.
func (n *NetworkGraph) TraceMach(mach am.Api) (string, error) {
	id := mach.Id()
	schema := mach.Schema()
	states := mach.StateNames()
	schemaHash := amhelp.SchemaHash(schema)
	n.schemaStoreMx.Lock()
	n.SchemaStore[schemaHash] = SchemaInfo{
		Schema:      schema,
		StatesIndex: states,
	}
	delete(n.MissingSchemas, schemaHash)
	n.schemaStoreMx.Unlock()

	graphMach := &Machine{
		Serialized: &am.Serialized{
			ID:          id,
			StateNames:  slices.Clone(states),
			Time:        make(am.Time, len(states)),
			QueueTick:   1,
			MachineTick: 0,
			Tags:        slices.Clone(mach.Tags()),
		},
		SchemaHash: schemaHash,
		Schema:     schema.Clone(),
		Parent:     mach.ParentId(),
	}
	// AddMachine isn't locked internally (it's called under the lock by the
	// receive loop), while TraceMach can run at runtime, eg on discovery.
	n.Graph.loop.Lock()
	err := n.Graph.AddMachine(graphMach)
	n.Graph.loop.Unlock()
	if err != nil {
		return "", err
	}

	// push the new machine to the DB
	if n.Db != nil {
		if err := n.Db.UpsertMachine(graphMach); err != nil {
			n.Logger.Error("DbGraph upsert failed", "mach", id, "err", err)
		}
	}

	tracerSrc := rpc.NewSourceTracer(id, nil)
	tracerSrc.Active.Store(true)
	tracer := &NetTracer{
		SourceTracer: tracerSrc,
		Mach:         mach,
		MachId:       id,
		SchemaHash:   schemaHash,
		DataLatestSent: &NetTracerData{
			TracerData: tracerSrc.DataLatest.Load(),
			MachId:     id,
			SchemaHash: schemaHash,
		},
	}
	traceId, err := mach.TracerBind(tracer)
	if err != nil {
		return traceId, err
	}
	n.tracedMx.Lock()
	n.traced = append(n.traced, tracer)
	n.tracedMx.Unlock()

	return traceId, nil
}

// EmitToAddr registers a directional UDP destination for graph updates.
// Cancel the returned context to stop emitting to the address.
//
// The first dial happens synchronously (so an immediate broadcast lands), then
// the sink is maintained in the background: failed dials are retried with
// exponential backoff, and broken sinks (write errors) are dropped and
// re-dialed. Use [NetworkGraph.Sinks] to check the live set and
// [NetworkGraph.MetricReconnects] for dial counts. Only one sink per address is
// supported; a duplicate call returns an already-cancelled context.
func (n *NetworkGraph) EmitToAddr(
	addr string,
) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancel(n.ctx)
	retry := make(chan struct{}, 1)

	n.sinksMx.Lock()
	if _, ok := n.sinkRetry[addr]; ok {
		n.sinksMx.Unlock()
		n.Logger.Warn("sink already emitting", "addr", addr)
		cancel()
		return ctx, cancel
	}
	n.sinkRetry[addr] = retry
	n.sinksMx.Unlock()

	// try the first dial synchronously, so an immediate broadcast lands
	conn, err := n.dial(addr)
	if err != nil {
		n.Logger.Warn("sink dial failed, retrying", "addr", addr, "err", err)
	} else {
		n.MetricReconnects.Add(1)
		n.sinksMx.Lock()
		n.sinks[addr] = conn
		n.sinksMx.Unlock()
		go n.receiveFromDownstream(conn)
	}

	go n.sinkLoop(ctx, addr, retry, conn)

	return ctx, cancel
}

// Sinks returns the addresses of the currently connected sinks.
func (n *NetworkGraph) Sinks() []string {
	n.sinksMx.Lock()
	defer n.sinksMx.Unlock()

	addrs := make([]string, 0, len(n.sinks))
	for addr := range n.sinks {
		addrs = append(addrs, addr)
	}
	slices.Sort(addrs)

	return addrs
}

// Broadcast sends an update to every registered UDP destination.
func (n *NetworkGraph) Broadcast(update *MsgGraphUpdate) error {
	if n.TestBroadcastRandomDrops.Load() && rand.IntN(2) == 0 {
		return ErrGraphDrop
	}

	data, err := n.marshal(update)
	if err != nil {
		return err
	}

	wireLen := len(data)
	if n.cipher != nil {
		wireLen += n.cipher.Overhead()
	}
	if wireLen > 1472 {
		n.Logger.Warn("data exceeds 1,472 bytes", "len", wireLen)
	}

	type peer struct {
		addr string
		conn net.Conn
	}
	n.sinksMx.Lock()
	peers := make([]peer, 0, len(n.sinks))
	for addr, conn := range n.sinks {
		peers = append(peers, peer{addr: addr, conn: conn})
	}
	n.sinksMx.Unlock()

	var errs []error
	for _, p := range peers {
		if _, err := p.conn.Write(data); err != nil {
			errs = append(errs, err)
			n.dropSink(p.addr, p.conn)
		}
	}

	return errors.Join(errs...)
}

// Close stops the receiver and all emitters.
func (n *NetworkGraph) Close() error {
	// stop the DB sync loop and flush the pending clock updates
	n.dbDoneOnce.Do(func() { close(n.dbDone) })
	n.flushDbSyncAll()

	// stop sink reconnects, then close the sinks
	n.sinkStopOnce.Do(func() { close(n.sinkStop) })

	// close the DB server first, it reads from the graph
	n.dbSrvMx.Lock()
	dbSrv := n.dbSrv
	dbHandler := n.dbHandler
	n.dbSrv = nil
	n.dbHandler = nil
	n.dbSrvMx.Unlock()
	if dbSrv != nil {
		_ = dbSrv.Close()
	}
	if dbHandler != nil {
		_ = dbHandler.Close()
	}

	n.sinksMx.Lock()
	for _, conn := range n.sinks {
		_ = conn.Close()
	}
	clear(n.sinks)
	clear(n.sinkRetry)
	n.sinksMx.Unlock()

	err := n.listener.Close()

	return err
}

// StartDbHttpServer starts a [Server] on addr exposing [NetworkGraph.Db] and
// the optional [HistoryGraph]. It returns the actual listen address.
// [NetworkGraph.Close] shuts it down.
func (n *NetworkGraph) StartDbHttpServer(
	addr string, opts ...DbServerOpts,
) (string, error) {
	n.dbSrvMx.Lock()
	defer n.dbSrvMx.Unlock()

	if n.dbSrv != nil {
		return "", errors.New("graph: DB server already started")
	}

	s, err := n.newDbServer(opts...)
	if err != nil {
		return "", err
	}

	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return "", err
	}

	s.Addr = ln.Addr().String()
	s.srv = &http.Server{Handler: s.Handler()}

	go func() {
		if err := s.srv.Serve(ln); err != nil &&
			!errors.Is(err, http.ErrServerClosed) {
			n.Logger.Error("DbServer", "err", err)
		}
	}()

	n.dbSrv = s

	return s.Addr, nil
}

// NewHandler returns an auth-wrapped [http.Handler] exposing [NetworkGraph.Db]
// and the optional [HistoryGraph], for mounting on an existing HTTP server
// (eg with [http.StripPrefix]). Call [NetworkGraph.CloseHandler] or
// [NetworkGraph.Close] to stop the active WebSocket connections.
func (n *NetworkGraph) NewHandler(opts ...DbServerOpts) (http.Handler, error) {
	n.dbSrvMx.Lock()
	defer n.dbSrvMx.Unlock()

	if n.dbHandler != nil {
		return nil, errors.New("graph: DB handler already created")
	}

	s, err := n.newDbServer(opts...)
	if err != nil {
		return nil, err
	}
	n.dbHandler = s

	return s.Handler(), nil
}

// CloseHandler stops the mounted DB handler and its WebSocket connections.
// The NetworkGraph itself stays open.
func (n *NetworkGraph) CloseHandler() error {
	n.dbSrvMx.Lock()
	s := n.dbHandler
	n.dbHandler = nil
	n.dbSrvMx.Unlock()

	if s == nil {
		return nil
	}

	return s.Close()
}

// PRIVATE

// sinkLoop maintains one sink connection, re-dialing on write errors and
// failed dials.
func (n *NetworkGraph) sinkLoop(
	ctx context.Context, addr string, retry chan struct{}, conn net.Conn,
) {
	defer func() {
		n.sinksMx.Lock()
		delete(n.sinkRetry, addr)
		n.sinksMx.Unlock()
	}()

	backoff := sinkDialBackoffMin
	for {
		if conn == nil {
			var err error
			conn, err = n.dial(addr)
			if err != nil {
				n.Logger.Warn("sink dial failed, retrying", "addr", addr,
					"err", err, "backoff", backoff)
				select {
				case <-ctx.Done():
					return
				case <-n.sinkStop:
					return
				case <-time.After(backoff):
				}
				backoff = min(backoff*2, sinkDialBackoffMax)
				continue
			}
			backoff = sinkDialBackoffMin

			n.sinksMx.Lock()
			select {
			case <-n.sinkStop:
				// closed concurrently
				n.sinksMx.Unlock()
				_ = conn.Close()
				return
			default:
			}
			n.sinks[addr] = conn
			n.sinksMx.Unlock()

			n.MetricReconnects.Add(1)
			go n.receiveFromDownstream(conn)
		}

		select {
		case <-ctx.Done():
			n.removeSink(addr, conn)
			return
		case <-n.sinkStop:
			n.removeSink(addr, conn)
			return
		case <-retry:
			// dropped by Broadcast, re-dial
			conn = nil
		}
	}
}

// dialUDP resolves and dials a UDP sink.
func (n *NetworkGraph) dialUDP(addr string) (net.Conn, error) {
	udpAddr, err := net.ResolveUDPAddr("udp", addr)
	if err != nil {
		return nil, err
	}

	var local *net.UDPAddr
	if n.sinkLocal != "" {
		local, err = net.ResolveUDPAddr("udp", n.sinkLocal)
		if err != nil {
			return nil, err
		}
	}

	return net.DialUDP("udp", local, udpAddr)
}

// listenUDP creates the default UDP listener.
func listenUDP(addr string) (net.PacketConn, error) {
	udpAddr, err := net.ResolveUDPAddr("udp", addr)
	if err != nil {
		return nil, err
	}

	return net.ListenUDP("udp", udpAddr)
}

// removeSink closes and unregisters a sink, if it's still current.
func (n *NetworkGraph) removeSink(addr string, conn net.Conn) {
	n.sinksMx.Lock()
	defer n.sinksMx.Unlock()

	if cur, ok := n.sinks[addr]; ok && cur == conn {
		delete(n.sinks, addr)
	}
	_ = conn.Close()
}

// dropSink removes a broken sink and schedules a reconnect.
func (n *NetworkGraph) dropSink(addr string, conn net.Conn) {
	n.sinksMx.Lock()
	defer n.sinksMx.Unlock()

	if cur, ok := n.sinks[addr]; !ok || cur != conn {
		return
	}
	delete(n.sinks, addr)
	_ = conn.Close()

	if retry := n.sinkRetry[addr]; retry != nil {
		select {
		case retry <- struct{}{}:
		default:
		}
	}
}

func (n *NetworkGraph) pushLocalTracer(tracer *NetTracer) {
	data := tracer.DataLatest.Load()
	if data == nil {
		return
	}

	dataLatest := &NetTracerData{
		TracerData: data,
		MachId:     tracer.MachId,
		SchemaHash: tracer.SchemaHash,
	}
	tags := tracer.Mach.Tags()
	last := tracer.DataLatestSent

	tagsChanged := !slices.Equal(tags, tracer.Tags)
	machChanged := last.MachTick != data.MachTick
	dataChanged := last.MTrackedTimeSum != data.MTrackedTimeSum ||
		last.QueueTick != data.QueueTick
	if !dataChanged && !tagsChanged && !machChanged {
		return
	}

	update := rpc.CalcUpdate(false,
		dataLatest.TracerData, last.TracerData,
		false)
	if len(update.Indexes) == 0 && !tagsChanged && !machChanged {
		// TODO warn?
		return
	}

	msg := &MsgGraphUpdate{
		MsgSrvUpdate: update,
		MTimeSum:     data.MTrackedTimeSum,
		MachId:       tracer.MachId,
		SchemaHash:   tracer.SchemaHash,
		Parent:       tracer.Mach.ParentId(),
		TagsTime:     tracer.TagsTime,
	}
	if tagsChanged {
		if tags == nil {
			tags = []string{}
		}
		msg.Tags = tags
		tracer.Tags = tags
		tracer.TagsTime = data.MTrackedTimeSum
	}
	// TODO optimize: send parent 10 times, and never after a full serialized msg
	if err := n.Broadcast(msg); err != nil {
		n.Logger.Error("pushLocalTracer", "err", err)
		return
	}

	// memorize
	tracer.DataLatestSent = dataLatest
}

// broadcastLoop emits local tracers and relays relayPending mirrored machines.
func (n *NetworkGraph) broadcastLoop(interval time.Duration) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	for {
		select {
		case <-n.ctx.Done():
			return
		case <-ticker.C:
			// TODO optimize: collect updates into a slice and keep under UDP limit
			for _, tracer := range n.tracers() {
				n.pushLocalTracer(tracer)
			}
			n.pushPendingRelay()
		}
	}
}

func (n *NetworkGraph) tracers() []*NetTracer {
	n.tracedMx.Lock()
	defer n.tracedMx.Unlock()

	return n.traced
}

func (n *NetworkGraph) pushPendingRelay() {
	n.relayPendingMx.Lock()
	ids := slices.Collect(maps.Keys(n.relayPending))
	clear(n.relayPending)
	n.relayPendingMx.Unlock()

	for _, id := range ids {
		n.Graph.loop.Lock()
		c := n.Graph.Machines[id]
		ser := &am.Serialized{
			ID:          c.ID,
			StateNames:  slices.Clone(c.StateNames),
			Time:        slices.Clone(c.Time),
			QueueTick:   c.QueueTick,
			MachineTick: c.MachineTick,
			Tags:        slices.Clone(c.Tags),
		}
		schemaHash := c.SchemaHash
		parent := c.Parent
		tagTick := c.TagsMTimeSum
		n.Graph.loop.Unlock()

		n.relaySentMx.Lock()
		last := n.relaySent[id]
		n.relaySentMx.Unlock()

		tagsChanged := last == nil || !slices.Equal(last.Tags, ser.Tags)
		dataChanged := last == nil || !slices.Equal(last.Time, ser.Time) ||
			last.QueueTick != ser.QueueTick ||
			last.MachineTick != ser.MachineTick
		if !dataChanged && !tagsChanged {
			continue
		}

		lastData := &rpc.TracerData{QueueTick: 1}
		if last != nil {
			lastData = tracerDataFromSerialized(last)
		}
		data := tracerDataFromSerialized(ser)
		update := rpc.CalcUpdate(true, data, lastData, false)
		if len(update.Indexes) == 0 && !tagsChanged {
			continue
		}
		if err := n.Broadcast(&MsgGraphUpdate{
			MsgSrvUpdate: update,
			MTimeSum:     ser.Time.Sum(nil),
			MachId:       ser.ID,
			SchemaHash:   schemaHash,
			Parent:       parent,
			Tags:         ser.Tags,
			TagsTime:     tagTick,
		}); err != nil {
			n.Logger.Warn("relay broadcast failed", "mach", id, "err", err)
			// retry on the next tick, otherwise a transient send error would
			// drop the relayed machine forever
			n.relayPendingMx.Lock()
			n.relayPending[id] = struct{}{}
			n.relayPendingMx.Unlock()
			continue
		}

		n.relaySentMx.Lock()
		n.relaySent[id] = ser
		n.relaySentMx.Unlock()
	}
}

// queueDbSync schedules a coalesced clock sync of machId to the DB.
func (n *NetworkGraph) queueDbSync(machId string) {
	if n.Db == nil || machId == "" {
		return
	}

	n.dbPendingMx.Lock()
	n.dbPending[machId] = struct{}{}
	n.dbPendingMx.Unlock()

	n.dbLoopOnce.Do(func() { go n.dbSyncLoop(n.dbDone) })
}

// dbSyncLoop flushes coalesced clock syncs on the push interval.
func (n *NetworkGraph) dbSyncLoop(done chan struct{}) {
	interval := n.PushInterval
	if interval <= 0 {
		interval = 250 * time.Millisecond
	}

	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	for {
		select {
		case <-n.ctx.Done():
			return
		case <-done:
			return
		case <-ticker.C:
			n.flushDbSync()
		}
	}
}

// flushDbSync pushes up to [dbSyncChunk] pending clock syncs to the DB.
func (n *NetworkGraph) flushDbSync() {
	if n.Db == nil {
		return
	}

	n.dbPendingMx.Lock()
	ids := make([]string, 0, dbSyncChunk)
	for id := range n.dbPending {
		ids = append(ids, id)
		delete(n.dbPending, id)
		if len(ids) >= dbSyncChunk {
			break
		}
	}
	n.dbPendingMx.Unlock()

	for _, id := range ids {
		m, ok := n.Graph.Machine(id)
		if !ok {
			continue
		}
		if err := n.Db.SyncMachine(m); err != nil {
			n.Logger.Error("DbGraph sync failed", "mach", id, "err", err)
		}
	}
}

// flushDbSyncAll drains all pending clock syncs.
func (n *NetworkGraph) flushDbSyncAll() {
	for {
		n.dbPendingMx.Lock()
		pending := len(n.dbPending)
		n.dbPendingMx.Unlock()
		if pending == 0 {
			return
		}
		n.flushDbSync()
	}
}

func (n *NetworkGraph) marshal(v any) ([]byte, error) {
	if n.Json {
		return json.Marshal(v)
	}
	return msgpack.Marshal(v)
}

func (n *NetworkGraph) unmarshal(data []byte, v any) error {
	if n.Json {
		return json.Unmarshal(data, v)
	}
	return msgpack.Unmarshal(data, v)
}

func (n *NetworkGraph) schemaInfo(hash string) (SchemaInfo, bool) {
	n.schemaStoreMx.Lock()
	defer n.schemaStoreMx.Unlock()

	schema, ok := n.SchemaStore[hash]
	if ok {
		delete(n.MissingSchemas, hash)
	} else {
		n.MissingSchemas[hash] = struct{}{}
	}
	return schema, ok
}

// receiveFromDownstream receives messages from downstream peers added via
// [NetworkGraph.EmitToAddr]. It's usually due to data corruption.
func (n *NetworkGraph) receiveFromDownstream(conn net.Conn) {
	buf := make([]byte, n.readBufSize)
	for {
		read, err := conn.Read(buf)
		if err != nil {
			return
		}

		var msg MsgGraphReqSerialized
		if err := n.unmarshal(buf[:read], &msg); err != nil {
			continue
		}
		if msg.MachId != "" {
			n.sendSerializedToDownstream(msg.MachId, conn)
		}
	}
}

// receiveFromUpstream receives graph updates from upstream peers, i.e. peers
// which emit into this graph's listener.
func (n *NetworkGraph) receiveFromUpstream() {
	buf := make([]byte, n.readBufSize)
	for {
		read, addr, err := n.listener.ReadFrom(buf)
		if err != nil {
			return
		}

		var update MsgGraphUpdate
		err = n.unmarshal(buf[:read], &update)
		if err != nil || update.MachId == "" {
			// a full serialized machine resend (see sendSerializedToDownstream)
			var ser am.Serialized
			if serErr := n.unmarshal(buf[:read], &ser); serErr == nil &&
				ser.ID != "" {
				n.processSerializedMachine(&ser)
				continue
			}
			if err != nil {
				n.Logger.Warn("graph update decode failed", "err", err)
			}
			continue
		}

		n.processUpstreamUpdate(&update, addr)
	}
}

// processSerializedMachine applies a full machine resend to the local mirror.
func (n *NetworkGraph) processSerializedMachine(ser *am.Serialized) {
	n.Graph.loop.Lock()
	defer n.Graph.loop.Unlock()

	gm := n.Graph.Machines[ser.ID]
	if gm == nil || gm.Serialized == nil {
		return
	}
	if !slices.Equal(gm.StateNames, ser.StateNames) {
		return
	}

	gm.Time = slices.Clone(ser.Time)
	gm.QueueTick = ser.QueueTick
	gm.MachineTick = ser.MachineTick
	gm.MTimeSum = ser.Time.Sum(nil)
	gm.TagsMTimeSum = gm.MTimeSum
	n.Graph.setClientTags(gm, ser.Tags)
	n.Graph.histSync(gm, ser.QueueTick)

	// drop the relay baseline, so the next relay is a full update
	n.relaySentMx.Lock()
	delete(n.relaySent, ser.ID)
	n.relaySentMx.Unlock()

	// queue the DB clock sync, coalesced on the sync tick
	n.queueDbSync(ser.ID)

	// relay downstream
	n.relayPendingMx.Lock()
	n.relayPending[ser.ID] = struct{}{}
	n.relayPendingMx.Unlock()
}

func (n *NetworkGraph) processUpstreamUpdate(
	msg *MsgGraphUpdate, from net.Addr,
) {
	n.Graph.loop.Lock()
	defer n.Graph.loop.Unlock()

	dbUpsert := false

	// init if missing
	gm := n.Graph.Machines[msg.MachId]
	if gm == nil {
		schema, ok := n.schemaInfo(msg.SchemaHash)
		if !ok {
			return
		}
		graphMach := &Machine{
			Serialized: &am.Serialized{
				ID:          msg.MachId,
				StateNames:  slices.Clone(schema.StatesIndex),
				Time:        make(am.Time, len(schema.StatesIndex)),
				QueueTick:   1,
				MachineTick: 0,
			},
			SchemaHash: msg.SchemaHash,
			Schema:     schema.Schema.Clone(),
			Parent:     msg.Parent,
		}
		err := n.Graph.AddMachine(graphMach)
		if err != nil {
			return
		}
		dbUpsert = true
		gm = n.Graph.Machines[msg.MachId]
	}

	// replace the client when the source schema changes
	if gm != nil && gm.Serialized != nil && gm.SchemaHash != msg.SchemaHash {
		schema, ok := n.schemaInfo(msg.SchemaHash)
		if !ok {
			return
		}
		graphMach := &Machine{
			Serialized: &am.Serialized{
				ID:          msg.MachId,
				StateNames:  slices.Clone(schema.StatesIndex),
				Time:        make(am.Time, len(schema.StatesIndex)),
				QueueTick:   1,
				MachineTick: 0,
			},
			SchemaHash: msg.SchemaHash,
			Schema:     schema.Schema.Clone(),
			Parent:     msg.Parent,
		}
		err := n.Graph.AddMachine(graphMach)
		if err != nil {
			return
		}
		dbUpsert = true

		// clear relay cache
		n.relaySentMx.Lock()
		delete(n.relaySent, msg.MachId)
		n.relaySentMx.Unlock()
	}

	// push the new machine to the DB
	if n.Db != nil && dbUpsert {
		if fresh := n.Graph.Machines[msg.MachId]; fresh != nil {
			if err := n.Db.UpsertMachine(fresh); err != nil {
				n.Logger.Error("DbGraph upsert failed",
					"mach", msg.MachId, "err", err)
			}
		}
	}

	if msg.MTimeSum != 0 && msg.MTimeSum < gm.MTimeSum {
		n.MetricUpdateTooOld.Add(1)

		return
	}

	// process and fwd
	if n.Graph.ParseMsgRpc(msg) {
		// queue the DB clock sync, coalesced on the sync tick
		n.queueDbSync(msg.MachId)

		n.relayPendingMx.Lock()
		n.relayPending[msg.MachId] = struct{}{}
		n.relayPendingMx.Unlock()

		return
	}

	n.Logger.Warn("graph apply failed, requesting resend", "mach", msg.MachId)
	n.MetricResendRequests.Add(1)
	_ = n.reqSerializedFromUpstream(from, msg.MachId)
}

func (n *NetworkGraph) reqSerializedFromUpstream(
	addr net.Addr, machID string,
) error {
	data, err := n.marshal(&MsgGraphReqSerialized{MachId: machID})
	if err != nil {
		return err
	}
	_, err = n.listener.WriteTo(data, addr)

	return err
}

func (n *NetworkGraph) sendSerializedToDownstream(
	machId string, conn net.Conn,
) {
	if machId == "" {
		return
	}
	n.MetricResendsHandled.Add(1)

	// locally traced machines are re-sent from the live machine, the local
	// graph mirror holds the zero baseline
	ser := n.serializedLocal(machId)

	// mirrored machines are re-sent from the mirrored graph
	if ser == nil {
		gm, ok := n.Graph.Machine(machId)
		if !ok || gm.Serialized == nil {
			return
		}
		ser = &am.Serialized{
			ID:          gm.ID,
			StateNames:  gm.StateNames,
			Time:        gm.Time,
			QueueTick:   gm.QueueTick,
			MachineTick: gm.MachineTick,
			Tags:        gm.Tags,
		}
	}

	data, err := n.marshal(ser)
	if err != nil {
		n.Logger.Error("sendSerializedToDownstream", "err", err)
		return
	}
	if _, err := conn.Write(data); err != nil {
		n.Logger.Error("sendSerializedToDownstream", "err", err)
	}
}

// serializedLocal returns a full serialized snapshot of a locally traced
// machine, or nil if the machine is not traced.
func (n *NetworkGraph) serializedLocal(machId string) *am.Serialized {
	n.tracedMx.Lock()
	defer n.tracedMx.Unlock()

	for _, tracer := range n.traced {
		if tracer.MachId != machId {
			continue
		}
		mach := tracer.Mach

		return &am.Serialized{
			ID:          machId,
			StateNames:  slices.Clone(mach.StateNames()),
			Time:        slices.Clone(mach.Time(nil)),
			QueueTick:   mach.QueueTick(),
			MachineTick: mach.MachineTick(),
			Tags:        slices.Clone(mach.Tags()),
		}
	}

	return nil
}

// newDbServer creates an unstarted DB server. The caller must hold dbSrvMx or
// own n exclusively.
func (n *NetworkGraph) newDbServer(opts ...DbServerOpts) (*Server, error) {
	if n.Db == nil && n.Graph.Hist() == nil {
		return nil, errors.New("graph: Db and history are nil")
	}

	s := &Server{
		graph: n,
		ws:    make(map[*websocket.Conn]struct{}),
	}
	for _, opt := range opts {
		s.apiKeys = slices.Clone(opt.ApiKeys)
	}

	return s, nil
}

// ///// ///// /////

// ///// SERVER

// ///// ///// /////

// DbServerOpts configures the Db HTTP server.
type DbServerOpts struct {
	// ApiKeys authorizes every request when non-empty. Clients pass a key in
	// the X-API-Key header, or as a Sec-WebSocket-Protocol token for
	// browser/WASM WebSocket clients (like tools/relay).
	ApiKeys []string
}

// Server exposes a types.DbGraph and an optional [HistoryGraph] over
// HTTP+JSON and WebSocket on a single listener. Raw GQL is executed against
// [NetworkGraph.Db].
//
//	POST /query          raw GQL body, JSON reply (msgpack via Accept)
//	GET  /machine?id=X   one machine as [am.Serialized], lowercase JSON
//	POST /history        history API of one machine as [HistResp], with
//	                     action=&state=&states=&start=&end=&limit= and
//	                     chain=&tail=&timeouts= (form body or query params)
//	GET  /ws             WebSocket, one frame per request:
//	                     GQL / {"machine": "X"} / {"history": "X", ...}
//	                     -> JSON or msgpack reply, matching the frame type
type Server struct {
	// Addr is the actual listen address.
	Addr string

	graph   *NetworkGraph
	srv     *http.Server
	apiKeys []string

	wsMx sync.Mutex
	// TODO option to send JSON over WS
	ws map[*websocket.Conn]struct{}
}

// Handler returns the auth-wrapped HTTP handler of this server.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST "+gtypes.EndpointQuery.Value, s.handleQuery)
	mux.HandleFunc("GET "+gtypes.EndpointMachine.Value, s.handleMachine)
	mux.HandleFunc("POST "+gtypes.EndpointHistory.Value, s.handleHistory)
	mux.HandleFunc("GET "+gtypes.EndpointWS.Value, s.handleWS)

	return s.authMiddleware(mux)
}

// authMiddleware authorizes every request when API keys are configured. Keys
// ride in the X-API-Key header, or in Sec-WebSocket-Protocol for
// browser/WASM WebSocket clients. Mirrors tools/relay.
func (s *Server) authMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if len(s.apiKeys) == 0 {
			next.ServeHTTP(w, r)
			return
		}

		key := r.Header.Get("X-API-Key")
		if key == "" {
			// browser/WASM clients can't set headers on the WS handshake
			for _, proto := range strings.Split(
				r.Header.Get("Sec-WebSocket-Protocol"), ",") {
				proto = strings.TrimSpace(proto)
				if proto != "" && !strings.EqualFold(proto, "X-API-Key") {
					key = proto
					break
				}
			}
		}

		if !slices.Contains(s.apiKeys, key) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":"Unauthorized"}`))
			return
		}

		next.ServeHTTP(w, r)
	})
}

// Close stops the server and its WebSocket connections.
func (s *Server) Close() error {
	if s == nil {
		return nil
	}

	s.wsMx.Lock()
	for conn := range s.ws {
		_ = conn.CloseNow()
	}
	s.ws = nil
	s.wsMx.Unlock()

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	if s.srv != nil {
		if err := s.srv.Shutdown(ctx); err != nil &&
			!errors.Is(err, http.ErrServerClosed) {
			return err
		}
	}

	return nil
}

// PRIVATE

// handleQuery serves POST /query with a raw GQL statement.
func (s *Server) handleQuery(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		s.writeErr(w, r, http.StatusBadRequest, err)
		return
	}

	q := strings.TrimSpace(string(body))
	if q == "" {
		s.writeErr(w, r, http.StatusBadRequest, errors.New("empty query"))
		return
	}

	// no GQL database attached
	if s.graph.Db == nil {
		s.writeErr(w, r, http.StatusBadRequest, errNoDb)
		return
	}

	res, err := s.graph.Db.Exec(q)
	if err != nil {
		s.writeErr(w, r, http.StatusBadRequest, err)
		return
	}

	s.write(w, r, http.StatusOK, res)
}

// handleMachine serves GET /machine?id=X with an [am.Serialized].
func (s *Server) handleMachine(w http.ResponseWriter, r *http.Request) {
	id := r.URL.Query().Get("id")
	if id == "" {
		s.writeErr(w, r, http.StatusBadRequest, errors.New("missing id"))
		return
	}
	if s.graph.Db == nil {
		s.writeErr(w, r, http.StatusBadRequest, errNoDb)
		return
	}

	ser, err := s.machineSerialized(id)
	if err != nil {
		s.writeErr(w, r, http.StatusInternalServerError, err)
		return
	}
	if ser == nil {
		s.writeErr(w, r, http.StatusNotFound, errors.New("machine not found"))
		return
	}

	s.write(w, r, http.StatusOK, ser)
}

// handleHistory serves POST /history as the history API of a machine. Params
// may be sent as an application/x-www-form-urlencoded body or query values.
// See [amtypes.HistoryAction] for the available actions and their params.
func (s *Server) handleHistory(w http.ResponseWriter, r *http.Request) {
	hg := s.graph.Graph.Hist()
	if hg == nil {
		s.writeErr(w, r, http.StatusBadRequest, errNoHistory)
		return
	}

	if err := r.ParseForm(); err != nil {
		s.writeErr(w, r, http.StatusBadRequest, err)
		return
	}
	q := r.Form
	id := q.Get("id")
	if id == "" {
		s.writeErr(w, r, http.StatusBadRequest, errors.New("missing id"))
		return
	}

	action, params, err := parseHistReq(q)
	if err != nil {
		s.writeErr(w, r, http.StatusBadRequest, err)
		return
	}

	res, err := hg.History(r.Context(), id, action, params)
	switch {
	case errors.Is(err, ErrMachineNotTracked):
		s.writeErr(w, r, http.StatusNotFound, err)
		return
	case errors.Is(err, ErrHistoryParams), errors.Is(err, ErrHistoryAction):
		s.writeErr(w, r, http.StatusBadRequest, err)
		return
	case err != nil:
		s.writeErr(w, r, http.StatusInternalServerError, err)
		return
	}

	s.write(w, r, http.StatusOK, res)
}

// handleWS serves GET /ws, one frame per request:
//
//	GQL text frame                -> JSON rows
//	{"machine": "<id>"} text      -> JSON [am.Serialized]
//	{"history": "<id>"} text      -> JSON [HistResp]
//	msgpack GQL string (binary)   -> msgpack rows
//	msgpack {"machine": "<id>"}   -> msgpack [am.Serialized]
//	msgpack {"history": "<id>"}   -> msgpack [HistResp]
//
// History frames accepts any [amtypes.HistoryAction], e.g.:
//
//	{"history": "X", "action": "latest-activated", "states": "A,B"}
func (s *Server) handleWS(w http.ResponseWriter, r *http.Request) {
	conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{
		InsecureSkipVerify: true,
	})
	if err != nil {
		return
	}
	defer func() { _ = conn.CloseNow() }()

	s.wsMx.Lock()
	if s.ws == nil {
		// closed concurrently
		s.wsMx.Unlock()
		return
	}
	s.ws[conn] = struct{}{}
	s.wsMx.Unlock()

	ctx := s.graph.ctx
	for {
		typ, data, err := conn.Read(ctx)
		if err != nil {
			break
		}

		q, machID, hist := wsFrameRequest(typ, data)

		var res any
		switch {
		case hist != nil:
			hg := s.graph.Graph.Hist()
			if hg == nil {
				res = map[string]string{"error": errNoHistory.Error()}
				break
			}
			action, params, err := parseHistReq(hist)
			if err != nil {
				res = map[string]string{"error": err.Error()}
				break
			}
			if out, err := hg.History(
				ctx, hist.Get("history"), action, params,
			); err != nil {
				res = map[string]string{"error": err.Error()}
			} else {
				res = out
			}
		case machID != "":
			if s.graph.Db == nil {
				res = map[string]string{"error": errNoDb.Error()}
				break
			}
			ser, err := s.machineSerialized(machID)
			switch {
			case err != nil:
				res = map[string]string{"error": err.Error()}
			case ser == nil:
				res = map[string]string{"error": "machine not found"}
			default:
				res = ser
			}
		case q == "":
			res = map[string]string{"error": "empty query"}
		case s.graph.Db == nil:
			res = map[string]string{"error": errNoDb.Error()}
		default:
			if rows, err := s.graph.Db.Exec(q); err != nil {
				res = map[string]string{"error": err.Error()}
			} else {
				res = rows
			}
		}

		out, err := encodeWS(typ, res)
		if err != nil {
			break
		}
		if err := conn.Write(ctx, typ, out); err != nil {
			break
		}
	}

	s.wsMx.Lock()
	delete(s.ws, conn)
	s.wsMx.Unlock()
}

// machineSerialized rebuilds an [am.Serialized] from the mirrored DB, with
// states ordered by the schema's state index.
func (s *Server) machineSerialized(id string) (*am.Serialized, error) {
	g := s.graph
	lit := gqlStr(id)

	// machine props, states, and tags in one statement
	res, err := g.Db.Exec(fmt.Sprintf(
		"MATCH (m:Machine {id: %s})"+
			" OPTIONAL MATCH (m)-[:HAS]->(s:State)"+
			" OPTIONAL MATCH (m)-[:HAS_TAG]->(t:Tag)"+
			" RETURN m.schema_hash AS schema_hash,"+
			" m.queue_tick AS queue_tick, m.mach_tick AS mach_tick,"+
			" s.name AS state_name, s.tick AS tick, t.name AS tag", lit))
	if err != nil {
		return nil, err
	}
	rows, ok := res.([]any)
	if !ok || len(rows) == 0 {
		return nil, nil
	}

	ticks := make(map[string]uint64)
	tagSet := make(map[string]struct{})
	var props map[string]any
	for _, row := range rows {
		m, ok := row.(map[string]any)
		if !ok {
			continue
		}
		if props == nil {
			props = m
		}
		if name, ok := m["state_name"].(string); ok {
			ticks[name] = toUint64(m["tick"])
		}
		if tag, ok := m["tag"].(string); ok {
			tagSet[tag] = struct{}{}
		}
	}
	if props == nil {
		return nil, errors.New("unexpected machine row")
	}

	var tags []string
	for tag := range tagSet {
		tags = append(tags, tag)
	}
	slices.Sort(tags)

	ser := &am.Serialized{
		ID:          id,
		QueueTick:   toUint64(props["queue_tick"]),
		MachineTick: uint32(toUint64(props["mach_tick"])),
		Tags:        tags,
	}

	// states ordered by the schema index
	if hash, ok := props["schema_hash"].(string); ok {
		g.schemaStoreMx.Lock()
		schema, ok := g.SchemaStore[hash]
		g.schemaStoreMx.Unlock()
		if ok {
			ser.StateNames = slices.Clone(schema.StatesIndex)
			ser.Time = make(am.Time, len(schema.StatesIndex))
			for i, name := range schema.StatesIndex {
				ser.Time[i] = ticks[name]
			}
		}
	}

	return ser, nil
}

// write encodes v according to the request's Accept header.
func (s *Server) write(
	w http.ResponseWriter, r *http.Request, code int, v any,
) {
	if wantsMsgpack(r) {
		out, err := msgpack.Marshal(v)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/msgpack")
		w.WriteHeader(code)
		_, _ = w.Write(out)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

// writeErr writes a lowercase error envelope.
func (s *Server) writeErr(
	w http.ResponseWriter, r *http.Request, code int, err error,
) {
	s.write(w, r, code, map[string]string{"error": err.Error()})
}

// ///// ///// /////

// ///// UTILS

// ///// ///// /////

// parseHistReq parses a history action and its params from request values.
func parseHistReq(values url.Values) (gtypes.HistoryAction, HistParams, error) {
	var p HistParams
	action := gtypes.HistFindLatest

	if a := values.Get("action"); a != "" {
		parsed := gtypes.HistActions.Parse(a)
		if parsed == nil {
			return action, p, fmt.Errorf("%w: %s", ErrHistoryAction, a)
		}
		action = *parsed
	}

	p.State = values.Get("state")
	p.States = splitCsv(values.Get("states"))
	p.Chain = splitCsv(values.Get("chain"))
	p.StepTimeouts = values.Get("timeouts")
	p.Query.Active = splitCsv(values.Get("active"))
	p.Query.Activated = splitCsv(values.Get("activated"))
	p.Query.Inactive = splitCsv(values.Get("inactive"))
	p.Query.Deactivated = splitCsv(values.Get("deactivated"))

	if tail := values.Get("tail"); tail != "" {
		v, err := strconv.ParseBool(tail)
		if err != nil {
			return action, p, fmt.Errorf("%w: tail", ErrHistoryParams)
		}
		p.TailIsActiveNow = v
	}

	for key, dst := range map[string]*time.Time{
		"start": &p.Start,
		"end":   &p.End,
	} {
		raw := values.Get(key)
		if raw == "" {
			continue
		}
		t, err := time.Parse(time.RFC3339, raw)
		if err != nil {
			return action, p, fmt.Errorf(
				"%w: %s: %w", ErrHistoryParams, key, err)
		}
		*dst = t
	}
	p.Query.Start.HTime = p.Start
	p.Query.End.HTime = p.End

	if l := values.Get("limit"); l != "" {
		n, err := strconv.Atoi(l)
		if err != nil || n <= 0 {
			return action, p, fmt.Errorf("%w: limit", ErrHistoryParams)
		}
		p.Limit = n
	}

	return action, p, nil
}

// splitCsv splits a comma-separated list into a state list.
func splitCsv(s string) am.S {
	if s == "" {
		return nil
	}

	var ret am.S
	for _, name := range strings.Split(s, ",") {
		if name = strings.TrimSpace(name); name != "" {
			ret = append(ret, name)
		}
	}

	return ret
}

func tracerDataFromSerialized(ser *am.Serialized) *rpc.TracerData {
	trackedIdxs := make([]int, len(ser.StateNames))
	for i := range trackedIdxs {
		trackedIdxs[i] = i
	}
	sum := ser.Time.Sum(nil)

	return &rpc.TracerData{
		MTime:           append(am.Time(nil), ser.Time...),
		MTrackedTimeSum: sum,
		QueueTick:       ser.QueueTick,
		MachTick:        ser.MachineTick,
		Checksum:        rpc.Checksum(sum, ser.QueueTick, ser.MachineTick),
		Tracked:         ser.StateNames,
		TrackedIdxs:     trackedIdxs,
	}
}

// wsFrameRequest parses a WS frame into a GQL query, a serialized machine
// request, or a history request, matching the frame encoding.
func wsFrameRequest(
	typ websocket.MessageType, data []byte,
) (gqlQuery string, machID string, hist url.Values) {
	unmarshal := json.Unmarshal
	if typ == websocket.MessageBinary {
		unmarshal = msgpack.Unmarshal
	}

	// a JSON/msgpack envelope, eg {"machine": "id"}
	var env map[string]string
	if err := unmarshal(data, &env); err == nil {
		if id := env["machine"]; id != "" {
			return "", id, nil
		}
		if id := env["history"]; id != "" {
			hist = make(url.Values, len(env))
			for key, val := range env {
				hist.Set(key, val)
			}
			return "", "", hist
		}
	}

	q := string(data)
	if typ == websocket.MessageBinary {
		// a msgpack-encoded GQL string
		var str string
		if err := msgpack.Unmarshal(data, &str); err == nil {
			q = str
		}
	}

	return strings.TrimSpace(q), "", nil
}

// encodeWS encodes v in the frame type's format.
func encodeWS(typ websocket.MessageType, v any) ([]byte, error) {
	if typ == websocket.MessageBinary {
		return msgpack.Marshal(v)
	}

	return json.Marshal(v)
}

// wantsMsgpack reports whether the request asks for a msgpack reply.
func wantsMsgpack(r *http.Request) bool {
	return strings.Contains(r.Header.Get("Accept"), "application/msgpack") ||
		strings.Contains(r.Header.Get("Content-Type"), "application/msgpack")
}

// toUint64 converts a decoded GQL number to uint64.
func toUint64(v any) uint64 {
	switch n := v.(type) {
	case float64:
		return uint64(n)
	case float32:
		return uint64(n)
	case int:
		return uint64(n)
	case int64:
		return uint64(n)
	case uint64:
		return n
	default:
		return 0
	}
}

// gqlStr formats a GQL string literal. The frogql lexer has no escape syntax,
// values containing a single quote are unsupported.
func gqlStr(s string) string {
	return "'" + s + "'"
}

// ///// ///// /////

// ///// CRYPTO

// ///// ///// /////

const (
	// CipherKeySize is the required PSK size in bytes.
	CipherKeySize = chacha20poly1305.KeySize
	// cipherVersion is the wire format version.
	cipherVersion = 1
	// cipherHeaderSize is version + key ID + nonce.
	cipherHeaderSize = 2 + chacha20poly1305.NonceSize
	// cipherOverhead is the wire overhead of a plaintext datagram.
	cipherOverhead = cipherHeaderSize + chacha20poly1305.Overhead
)

// ErrCipher is returned for invalid cipher packets.
var ErrCipher = errors.New("graph: cipher")

// Cipher encrypts NetworkGraph datagrams with pre-shared ChaCha20-Poly1305
// keys. The same keys must be configured on all peers.
//
// The wire format is version|keyID|nonce|ciphertext|tag, where nonce is a
// random session prefix followed by a monotonic counter. Datagrams with an
// unknown key, a bad tag, or a replayed counter are dropped.
//
// A Cipher is safe for concurrent use, but keys should be added before the
// cipher is passed to [NetworkGraphOpts].
type Cipher struct {
	mx     sync.RWMutex
	keys   map[uint8]cipher.AEAD
	sendID uint8

	// MetricDropped counts datagrams dropped due to decryption, unknown key,
	// or replay errors.
	MetricDropped atomic.Int64
}

// NewCipher returns a cipher sending with sendID and the given key, which has
// to be [CipherKeySize] bytes long.
func NewCipher(sendID uint8, key []byte) (*Cipher, error) {
	c := &Cipher{
		keys:   make(map[uint8]cipher.AEAD),
		sendID: sendID,
	}
	if err := c.AddKey(sendID, key); err != nil {
		return nil, err
	}

	return c, nil
}

// AddKey registers a receive key, e.g. an old key during rotation.
func (c *Cipher) AddKey(id uint8, key []byte) error {
	if len(key) != CipherKeySize {
		return fmt.Errorf("%w: key %d must be %d bytes, got %d", ErrCipher,
			id, CipherKeySize, len(key))
	}
	aead, err := chacha20poly1305.New(key)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrCipher, err)
	}

	c.mx.Lock()
	defer c.mx.Unlock()

	c.keys[id] = aead

	return nil
}

// Overhead returns the number of bytes added to each datagram.
func (c *Cipher) Overhead() int {
	return cipherOverhead
}

// WrapPacketConn returns an encrypted view of pc.
func (c *Cipher) WrapPacketConn(pc net.PacketConn) net.PacketConn {
	return &cipherPacketConn{
		pc:     pc,
		c:      c,
		nonces: newNonceSource(),
		peers:  make(map[string]*replayWindow),
	}
}

// WrapConn returns an encrypted view of conn, with one replay window for the
// peer.
func (c *Cipher) WrapConn(conn net.Conn) net.Conn {
	return &cipherConn{
		conn:   conn,
		c:      c,
		nonces: newNonceSource(),
	}
}

// seal encrypts plain with the next nonce of the given source.
func (c *Cipher) seal(n *nonceSource, plain []byte) []byte {
	return c.sealNonce(n.next(), plain)
}

// sealNonce encrypts plain with a specific nonce, used by tests.
func (c *Cipher) sealNonce(nonce [chacha20poly1305.NonceSize]byte,
	plain []byte,
) []byte {
	c.mx.RLock()
	aead := c.keys[c.sendID]
	id := c.sendID
	c.mx.RUnlock()

	hdr := make([]byte, cipherHeaderSize)
	hdr[0] = cipherVersion
	hdr[1] = id
	copy(hdr[2:], nonce[:])

	out := make([]byte, 0, cipherHeaderSize+len(plain)+
		chacha20poly1305.Overhead)
	out = append(out, hdr...)

	return aead.Seal(out, nonce[:], plain, hdr)
}

// open decrypts pkt and returns the plaintext and its replay counter.
func (c *Cipher) open(pkt []byte) ([]byte, uint64, error) {
	return c.openTo(nil, pkt)
}

// openTo decrypts pkt into dst (when it has enough capacity) and returns the
// plaintext and its replay counter.
func (c *Cipher) openTo(dst, pkt []byte) ([]byte, uint64, error) {
	if len(pkt) < cipherOverhead {
		return nil, 0, fmt.Errorf("%w: short packet", ErrCipher)
	}
	if pkt[0] != cipherVersion {
		return nil, 0, fmt.Errorf("%w: version %d", ErrCipher, pkt[0])
	}

	id := pkt[1]
	nonce := pkt[2:cipherHeaderSize]
	c.mx.RLock()
	aead := c.keys[id]
	c.mx.RUnlock()
	if aead == nil {
		return nil, 0, fmt.Errorf("%w: unknown key %d", ErrCipher, id)
	}

	var plain []byte
	var err error
	if cap(dst) >= len(pkt)-cipherOverhead {
		plain, err = aead.Open(dst[:0], nonce, pkt[cipherHeaderSize:],
			pkt[:cipherHeaderSize])
	} else {
		plain, err = aead.Open(nil, nonce, pkt[cipherHeaderSize:],
			pkt[:cipherHeaderSize])
	}
	if err != nil {
		return nil, 0, fmt.Errorf("%w: %w", ErrCipher, err)
	}

	return plain, binary.BigEndian.Uint64(nonce[4:]), nil
}

// nonceSeq is a process-wide counter, so wrappers sharing a key never reuse a
// nonce. It starts at the process start time to stay above counters of a
// previous process.
var nonceSeq atomic.Uint64

func init() {
	nonceSeq.Store(uint64(time.Now().UnixNano()))
}

// nonceSource generates unique nonces: a random session prefix and the global
// monotonic counter.
type nonceSource struct {
	prefix [4]byte
}

func newNonceSource() *nonceSource {
	n := &nonceSource{}
	if _, err := crand.Read(n.prefix[:]); err != nil {
		panic(fmt.Sprintf("%s: crypto/rand: %s", ErrCipher, err))
	}

	return n
}

func (n *nonceSource) next() [chacha20poly1305.NonceSize]byte {
	c := nonceSeq.Add(1)

	var nonce [chacha20poly1305.NonceSize]byte
	copy(nonce[:4], n.prefix[:])
	binary.BigEndian.PutUint64(nonce[4:], c)

	return nonce
}

// replayWindow is a 64-bit sliding replay window.
type replayWindow struct {
	mx     sync.Mutex
	max    uint64
	bits   uint64
	inited bool
}

// accept returns true if counter is new.
func (w *replayWindow) accept(counter uint64) bool {
	if counter == 0 {
		return false
	}

	w.mx.Lock()
	defer w.mx.Unlock()

	if !w.inited {
		w.inited = true
		w.max = counter
		w.bits = 1
		return true
	}

	if counter > w.max {
		shift := counter - w.max
		if shift >= 64 {
			w.bits = 1
		} else {
			w.bits = (w.bits << shift) | 1
		}
		w.max = counter
		return true
	}

	diff := w.max - counter
	if diff >= 64 {
		return false
	}
	mask := uint64(1) << diff
	if w.bits&mask != 0 {
		return false
	}
	w.bits |= mask

	return true
}

// cipherPacketConn encrypts a shared [net.PacketConn].
type cipherPacketConn struct {
	pc     net.PacketConn
	c      *Cipher
	nonces *nonceSource

	mx    sync.Mutex
	peers map[string]*replayWindow

	readMx sync.Mutex
	enc    []byte
}

func (c *cipherPacketConn) ReadFrom(p []byte) (int, net.Addr, error) {
	c.readMx.Lock()
	defer c.readMx.Unlock()

	need := len(p) + c.c.Overhead()
	if cap(c.enc) < need {
		c.enc = make([]byte, need)
	}
	buf := c.enc[:need]

	for {
		n, addr, err := c.pc.ReadFrom(buf)
		if err != nil {
			return 0, nil, err
		}

		plain, counter, err := c.c.openTo(p, buf[:n])
		if err != nil {
			c.c.MetricDropped.Add(1)
			continue
		}
		if !c.window(addr).accept(counter) {
			c.c.MetricDropped.Add(1)
			continue
		}

		return len(plain), addr, nil
	}
}

// window returns the replay window of a peer.
func (c *cipherPacketConn) window(addr net.Addr) *replayWindow {
	key := addr.String()

	c.mx.Lock()
	defer c.mx.Unlock()

	w := c.peers[key]
	if w == nil {
		w = &replayWindow{}
		c.peers[key] = w
	}

	return w
}

func (c *cipherPacketConn) WriteTo(p []byte, addr net.Addr) (int, error) {
	if _, err := c.pc.WriteTo(c.c.seal(c.nonces, p), addr); err != nil {
		return 0, err
	}

	return len(p), nil
}

func (c *cipherPacketConn) Close() error {
	return c.pc.Close()
}

func (c *cipherPacketConn) LocalAddr() net.Addr {
	return c.pc.LocalAddr()
}

func (c *cipherPacketConn) SetDeadline(t time.Time) error {
	return c.pc.SetDeadline(t)
}

func (c *cipherPacketConn) SetReadDeadline(t time.Time) error {
	return c.pc.SetReadDeadline(t)
}

func (c *cipherPacketConn) SetWriteDeadline(t time.Time) error {
	return c.pc.SetWriteDeadline(t)
}

// cipherConn encrypts a connected [net.Conn].
type cipherConn struct {
	conn   net.Conn
	c      *Cipher
	nonces *nonceSource
	win    replayWindow

	readMx sync.Mutex
	enc    []byte
}

func (c *cipherConn) Read(p []byte) (int, error) {
	c.readMx.Lock()
	defer c.readMx.Unlock()

	need := len(p) + c.c.Overhead()
	if cap(c.enc) < need {
		c.enc = make([]byte, need)
	}
	buf := c.enc[:need]

	for {
		n, err := c.conn.Read(buf)
		if err != nil {
			return 0, err
		}

		plain, counter, err := c.c.openTo(p, buf[:n])
		if err != nil {
			c.c.MetricDropped.Add(1)
			continue
		}
		if !c.win.accept(counter) {
			c.c.MetricDropped.Add(1)
			continue
		}

		return len(plain), nil
	}
}

func (c *cipherConn) Write(p []byte) (int, error) {
	if _, err := c.conn.Write(c.c.seal(c.nonces, p)); err != nil {
		return 0, err
	}

	return len(p), nil
}

func (c *cipherConn) Close() error {
	return c.conn.Close()
}

func (c *cipherConn) LocalAddr() net.Addr {
	return c.conn.LocalAddr()
}

func (c *cipherConn) RemoteAddr() net.Addr {
	return c.conn.RemoteAddr()
}

func (c *cipherConn) SetDeadline(t time.Time) error {
	return c.conn.SetDeadline(t)
}

func (c *cipherConn) SetReadDeadline(t time.Time) error {
	return c.conn.SetReadDeadline(t)
}

func (c *cipherConn) SetWriteDeadline(t time.Time) error {
	return c.conn.SetWriteDeadline(t)
}
