package cluster

import (
	"context"
	"fmt"
	"net"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	amhelp "github.com/pancsta/asyncmachine-go/pkg/helpers"
	am "github.com/pancsta/asyncmachine-go/pkg/machine"
	arpc "github.com/pancsta/asyncmachine-go/pkg/rpc"
	ssrpc "github.com/pancsta/asyncmachine-go/pkg/rpc/states"

	"github.com/pancsta/asyncmachine-go/pkg/cluster/states"
)

// Machine (ClusterMachine) is a Raft-like follower or leader with a real
// local state machine, an aRPC server, and aRPC clients to its peers.
type Machine struct {
	// Mach is the local state machine.
	Mach atomic.Pointer[am.Machine]

	Mirrors     map[string]*arpc.Client
	LastApplied uint64
	CommitIndex uint64
	VoteFor     string

	// internal

	id           string
	ctx          context.Context
	Addr         string
	endpoints    []string
	opts         Opts
	schema       am.Schema
	names        am.S
	mux          *arpc.Mux
	consumer     *am.Machine
	servers      []*arpc.Server
	serversMu    sync.Mutex
	serverMu     sync.Mutex
	recreateMu   sync.Mutex
	stopOnce     sync.Once
	paused       atomic.Bool
	rejoining    atomic.Bool
	pending      map[string]chan *AClusterResp
	mu           sync.Mutex
	term         uint64
	log          []logEntry
	leaderID     string
	nextIndex    map[string]uint64
	matchIndex   map[string]uint64
	lastHeart    time.Time
	nextElection time.Time
	electing     bool
	bootstrapped bool
	applying     atomic.Bool
	wake         chan struct{}
	reqSeq       uint64
}

// Context returns the cluster machine lifecycle context.
func (m *Machine) Context() context.Context {
	return m.ctx
}

// NewClusterMachine creates a new cluster machine listening on [addr].
func NewClusterMachine(
	ctx context.Context, id string, schema am.Schema, stateNames am.S,
	addr string, endpoints []string, opts *Opts,
) (*Machine, error) {
	o := opts.withDefaults()
	if err := validateSchema(schema, stateNames); err != nil {
		return nil, err
	}

	m := &Machine{
		Mirrors:      map[string]*arpc.Client{},
		id:           id,
		ctx:          ctx,
		endpoints:    append([]string(nil), endpoints...),
		opts:         o,
		schema:       schema,
		names:        stateNames,
		pending:      map[string]chan *AClusterResp{},
		nextIndex:    map[string]uint64{},
		matchIndex:   map[string]uint64{},
		wake:         make(chan struct{}, 1),
		lastHeart:    time.Now(),
		nextElection: time.Now().Add(o.ElectionTimeoutMax),
	}
	m.resetElectionLocked()

	local, err := m.newLocalMachine()
	if err != nil {
		return nil, err
	}
	m.Mach.Store(local)
	m.startLocalStates(local)

	// consumer for responses sent via aRPC SendPayload
	consumer := am.New(ctx, ssrpc.ConsumerSchema, &am.Opts{Id: id + "-consumer"})
	if _, err := consumer.HandlersBind(&consumerHandlers{m: m}); err != nil {
		amhelp.DisposeEv(local, nil)
		return nil, err
	}
	m.consumer = consumer

	if err := m.startServer(addr); err != nil {
		amhelp.DisposeEv(consumer, nil)
		amhelp.DisposeEv(local, nil)
		return nil, err
	}
	m.bootstrapPeers(endpoints)

	go m.raftLoop()
	go func() {
		<-ctx.Done()
		m.stop()
	}()

	return m, nil
}

func (m *Machine) newLocalMachine() (*am.Machine, error) {
	local, err := am.NewCommon(m.ctx, m.id, m.schema, m.names, nil, nil, nil)
	if err != nil {
		return nil, err
	}
	local.SetGroups(states.ClusterGroups, ss)
	if _, err := local.BindTracer(&clusterTracer{m: m}); err != nil {
		amhelp.DisposeEv(local, nil)
		return nil, err
	}

	return local, nil
}

func (m *Machine) startLocalStates(local *am.Machine) {
	// start the cluster states TODO ???
	local.Add1(ss.Cluster.Start, nil)
	local.Add1(ss.Cluster.Ready, nil)
	local.Add1(ss.Cluster.Connected, nil)
	local.Add1(ss.Cluster.ConnectedFully, nil)
}

func (m *Machine) startServer(addr string) error {
	m.serverMu.Lock()
	defer m.serverMu.Unlock()

	local := m.Mach.Load()
	mux, err := arpc.NewMux(m.ctx, addr, "cluster-"+m.id, local,
		&arpc.MuxOpts{
			Parent: local,
			NewServerFn: func(
				mux *arpc.Mux, sid string, conn net.Conn,
			) (*arpc.Server, error) {
				srv, err := arpc.NewServer(mux.Mach.Context(), "",
					"cluster-srv-"+m.id+"-"+sid, local,
					&arpc.ServerOpts{Parent: mux.Mach})
				if err != nil {
					return nil, err
				}
				pi := m.opts.HeartbeatInterval / 2
				if pi < 10*time.Millisecond {
					pi = 10 * time.Millisecond
				}
				srv.PushInterval.Store(&pi)
				srv.Conn = conn
				m.serversMu.Lock()
				m.servers = append(m.servers, srv)
				m.serversMu.Unlock()
				return srv, nil
			},
		})
	if err != nil {
		return err
	}
	m.mux = mux
	mux.Start(nil)
	if err := amhelp.WaitForAll(m.ctx, 3*time.Second,
		mux.Mach.When1(ssrpc.MuxStates.Ready, m.ctx)); err != nil {
		mux.Stop(nil, true)
		m.mux = nil
		return err
	}
	m.Addr = mux.Addr
	return nil
}

func (m *Machine) stopServer() {
	m.serverMu.Lock()
	defer m.serverMu.Unlock()

	m.serversMu.Lock()
	servers := append([]*arpc.Server(nil), m.servers...)
	m.servers = nil
	m.serversMu.Unlock()
	for _, srv := range servers {
		if srv == nil {
			continue
		}
		if srv.Conn != nil {
			_ = srv.Conn.Close()
		}
		srv.Stop(nil, true)
	}
	if m.mux != nil {
		m.mux.Stop(nil, true)
		m.mux = nil
	}
}

func (m *Machine) Stop() {
	m.stop()
}

func (m *Machine) stop() {
	m.stopOnce.Do(m.stopInner)
}

func (m *Machine) stopInner() {
	m.paused.Store(true)
	m.mu.Lock()
	clients := make([]*arpc.Client, 0, len(m.Mirrors))
	for _, c := range m.Mirrors {
		clients = append(clients, c)
	}
	m.Mirrors = map[string]*arpc.Client{}
	m.mu.Unlock()
	for _, c := range clients {
		stopArpcClient(c)
	}
	m.stopServer()
	if m.consumer != nil {
		amhelp.DisposeEv(m.consumer, nil)
	}
	if local := m.Mach.Load(); local != nil {
		amhelp.DisposeEv(local, nil)
	}
}

func (m *Machine) disconnect() {
	m.paused.Store(true)
	m.stopServer()
	m.mu.Lock()
	clients := make([]*arpc.Client, 0, len(m.Mirrors))
	for _, c := range m.Mirrors {
		clients = append(clients, c)
	}
	m.Mirrors = map[string]*arpc.Client{}
	m.electing = false
	m.bootstrapped = false
	m.mu.Unlock()
	for _, c := range clients {
		stopArpcClient(c)
	}
}

func (m *Machine) rejoin() error {
	if err := m.startServer(m.Addr); err != nil {
		return err
	}
	m.rejoining.Store(true)
	m.paused.Store(false)
	m.bootstrapPeers(m.endpoints)
	return nil
}

// bootstrapPeers connects to the configured peer endpoints, retrying until
// they are reachable or the context is canceled.
func (m *Machine) bootstrapPeers(endpoints []string) {
	var peers []string
	for _, addr := range endpoints {
		if addr == "" || sameAddr(addr, m.Addr) || slices.Contains(peers, addr) {
			continue
		}
		peers = append(peers, addr)
	}
	if len(peers) == 0 {
		m.mu.Lock()
		m.bootstrapped = true
		m.mu.Unlock()
		return
	}

	needed := (len(peers) + 1) / 2
	go func() {
		connected := map[string]bool{}
		ticker := time.NewTicker(50 * time.Millisecond)
		defer ticker.Stop()
		for {
			if m.paused.Load() || m.ctx.Err() != nil {
				return
			}
			for _, addr := range peers {
				if connected[addr] {
					continue
				}
				if m.connectPeer(addr) {
					connected[addr] = true
				}
				m.mu.Lock()
				if len(m.Mirrors) >= needed {
					m.bootstrapped = true
				}
				m.mu.Unlock()
			}
			m.mu.Lock()
			bootstrapped := m.bootstrapped
			m.mu.Unlock()
			if len(connected) == len(peers) {
				if !bootstrapped {
					m.mu.Lock()
					m.bootstrapped = true
					m.mu.Unlock()
				}
				return
			}
			select {
			case <-m.ctx.Done():
				return
			case <-ticker.C:
			}
		}
	}()
}

func (m *Machine) connectPeer(addr string) bool {
	m.mu.Lock()
	self := m.Addr
	m.mu.Unlock()
	if self != "" && sameAddr(addr, self) {
		return false
	}
	var opts arpc.ClientOpts
	if m.opts.ClientOpts != nil {
		opts = *m.opts.ClientOpts
	}
	opts.Consumer = m.consumer
	c, err := arpc.NewClient(m.ctx, addr, m.id, m.schema, &opts)
	if err != nil {
		return false
	}
	c.CallTimeout = m.opts.RPCTimeout
	c.CallRetries = 0
	c.CallRetryTimeout = m.opts.RPCTimeout
	c.Start(nil)
	if err := amhelp.WaitForAll(m.ctx, 2*time.Second,
		c.Mach.When1(ssrpc.ClientStates.Ready, m.ctx)); err != nil {
		stopArpcClient(c)
		return false
	}
	if c.NetMach == nil || !schemaCompatible(c.NetMach.Schema(), m.schema) {
		stopArpcClient(c)
		return false
	}
	pid := c.NetMach.RemoteId()
	if pid == "" || pid == m.id {
		stopArpcClient(c)
		return false
	}
	m.mu.Lock()
	if _, ok := m.Mirrors[pid]; ok {
		m.mu.Unlock()
		stopArpcClient(c)
		return true
	}
	m.Mirrors[pid] = c
	m.nextIndex[pid] = uint64(len(m.log)) + 1
	m.matchIndex[pid] = 0
	m.mu.Unlock()
	return true
}

func (m *Machine) callPeer(
	peerID string, msg *AClusterMsg,
) (*AClusterResp, bool) {
	m.mu.Lock()
	c := m.Mirrors[peerID]
	if msg.RequestID == "" {
		m.reqSeq++
		msg.RequestID = fmt.Sprintf("%s-%d", m.id, m.reqSeq)
	}
	ch := make(chan *AClusterResp, 1)
	m.pending[msg.RequestID] = ch
	m.mu.Unlock()
	if c == nil || c.NetMach == nil {
		m.mu.Lock()
		delete(m.pending, msg.RequestID)
		m.mu.Unlock()
		return nil, false
	}
	defer func() {
		m.mu.Lock()
		delete(m.pending, msg.RequestID)
		m.mu.Unlock()
	}()

	// send request via aRPC mutation with typed args
	go func() {
		defer func() { _ = recover() }()
		if c.NetMach == nil || c.NetMach.IsDisposed() ||
			c.Mach == nil || c.Mach.IsDisposed() {
			return
		}
		c.NetMach.Add1(ss.Cluster.Healthcheck, am.Pass(msg))
	}()

	select {
	case resp := <-ch:
		return resp, true
	case <-time.After(m.opts.RPCTimeout):
		return nil, false
	case <-m.ctx.Done():
		return nil, false
	}
}

func (m *Machine) onResp(resp *AClusterResp) {
	if resp == nil {
		return
	}
	m.mu.Lock()
	ch := m.pending[resp.RequestID]
	m.mu.Unlock()
	if ch != nil {
		select {
		case ch <- resp:
		default:
		}
	}
}

func (m *Machine) findServer(clientID string) *arpc.Server {
	m.serversMu.Lock()
	defer m.serversMu.Unlock()
	for _, srv := range m.servers {
		if srv != nil && srv.ClientId() == clientID {
			return srv
		}
	}
	return nil
}

func (m *Machine) sendResp(to string, resp *AClusterResp) {
	clientID := arpc.GetClientId(to)
	deadline := time.Now().Add(m.opts.RPCTimeout)
	for time.Now().Before(deadline) {
		if m.ctx.Err() != nil {
			return
		}
		srv := m.findServer(clientID)
		if srv != nil && srv.Mach.Is1(ssrpc.ServerStates.HandshakeDone) {
			ctx, cancel := context.WithTimeout(m.ctx, m.opts.RPCTimeout)
			err := srv.SendPayload(ctx, nil, &arpc.MsgSrvPayload{
				Name: "cluster",
				Data: resp,
			})
			cancel()
			if err == nil {
				return
			}
		}
		select {
		case <-m.ctx.Done():
			return
		case <-time.After(10 * time.Millisecond):
		}
	}
}

func (m *Machine) handleMsg(msg *AClusterMsg) {
	switch msg.Type {
	case "vote":
		resp := m.handleVote(msg)
		if msg.RequestID != "" {
			m.sendResp(msg.From, resp)
		}
	case "append":
		resp := m.handleAppend(msg)
		if msg.RequestID != "" {
			m.sendResp(msg.From, resp)
		}
	}
}

// localTimeHigher reports whether any non-cluster local state tick is higher
// than the leader's clock.
func (m *Machine) localTimeHigher(leaderTime am.Time) bool {
	local := m.Mach.Load()
	if local == nil {
		return false
	}
	localTime := local.Time(nil)
	if len(leaderTime) != len(m.names) || len(localTime) != len(m.names) {
		return false
	}
	for i, name := range m.names {
		if name == am.StateException || strings.HasPrefix(name, "Cluster") {
			continue
		}
		if localTime[i] > leaderTime[i] {
			return true
		}
	}
	return false
}

// recreateLocalAndServer replaces the local machine and its aRPC server on
// the same address.
func (m *Machine) recreateLocalAndServer() error {
	m.recreateMu.Lock()
	defer m.recreateMu.Unlock()

	m.stopServer()
	local, err := m.newLocalMachine()
	if err != nil {
		return err
	}
	old := m.Mach.Swap(local)
	m.startLocalStates(local)

	m.mu.Lock()
	m.CommitIndex = 0
	m.LastApplied = 0
	m.VoteFor = ""
	m.leaderID = ""
	m.electing = false
	m.mu.Unlock()

	if err := m.startServer(m.Addr); err != nil {
		return err
	}
	if old != nil {
		go amhelp.DisposeEv(old, nil)
	}
	return nil
}
