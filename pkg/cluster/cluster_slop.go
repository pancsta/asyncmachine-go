// Package cluster implements a Raft-like state cluster over aRPC with a
// leader, followers, and automatic leader elections.
package cluster

import (
	"context"
	"encoding/gob"
	"errors"
	"fmt"
	"net"
	"slices"
	"strings"
	"sync"
	"time"

	amhelp "github.com/pancsta/asyncmachine-go/pkg/helpers"
	am "github.com/pancsta/asyncmachine-go/pkg/machine"
	arpc "github.com/pancsta/asyncmachine-go/pkg/rpc"
	ssrpc "github.com/pancsta/asyncmachine-go/pkg/rpc/states"

	"github.com/pancsta/asyncmachine-go/pkg/cluster/states"
)

var ss = states.ClusterStates

// ///// ///// /////

// ///// CLUSTER MACHINE

// ///// ///// /////

// Opts contains cluster thresholds and aRPC client options.
type Opts struct {
	// HeartbeatInterval is the leader heartbeat interval. Default: 100ms.
	HeartbeatInterval time.Duration
	// ElectionTimeoutMin and ElectionTimeoutMax bound the randomized follower
	// election timeout. Defaults: 300ms and 700ms.
	ElectionTimeoutMin time.Duration
	ElectionTimeoutMax time.Duration
	// RPCTimeout is the timeout for peer RPC calls. Default: 1s.
	RPCTimeout time.Duration
	// ClientOpts are passed to aRPC clients connecting to mirrors.
	ClientOpts *arpc.ClientOpts
}

func (o *Opts) withDefaults() Opts {
	var ret Opts
	if o != nil {
		ret = *o
	}
	if ret.HeartbeatInterval <= 0 {
		ret.HeartbeatInterval = 100 * time.Millisecond
	}
	if ret.ElectionTimeoutMin <= 0 {
		ret.ElectionTimeoutMin = 300 * time.Millisecond
	}
	if ret.ElectionTimeoutMax <= ret.ElectionTimeoutMin {
		ret.ElectionTimeoutMax = ret.ElectionTimeoutMin + 400*time.Millisecond
	}
	if ret.RPCTimeout <= 0 {
		ret.RPCTimeout = time.Second
	}
	return ret
}

// schemaCompatible verifies both schemas implement each other.
func schemaCompatible(a, b am.Schema) bool {
	return a.Implements(b) && b.Implements(a)
}

func validateSchema(schema am.Schema, stateNames am.S) error {
	if !schema.Implements(states.ClusterSchema) {
		return fmt.Errorf("%w: schema does not implement cluster schema",
			am.ErrSchema)
	}
	if len(stateNames) != len(schema) {
		return fmt.Errorf("%w: state names mismatch: %d != %d",
			am.ErrSchema, len(stateNames), len(schema))
	}
	for state := range schema {
		if !slices.Contains(stateNames, state) {
			return fmt.Errorf("%w: missing state %s", am.ErrSchema, state)
		}
	}
	return nil
}

// routingConn routes Client mutations to the current leader.
type routingConn struct {
	names  am.S
	leader func() *arpc.Client
	sync   func(*arpc.Client)
	opMx   *sync.Mutex
}

func (r *routingConn) Call(
	ctx context.Context, method arpc.ServerMethod, args any, resp any,
) bool {
	mut, ok := args.(*arpc.MsgCliMutation)
	if !ok {
		return false
	}
	r.opMx.Lock()
	defer r.opMx.Unlock()
	leader := r.leader()
	if leader == nil || leader.NetMach == nil {
		return false
	}
	states := amhelp.IndexesToStates(r.names, mut.States)
	var res am.Result
	switch method {
	case arpc.ServerAdd:
		res = leader.NetMach.Add(states, mut.Args)
	case arpc.ServerRemove:
		res = leader.NetMach.Remove(states, mut.Args)
	case arpc.ServerSet:
		res = leader.NetMach.Set(states, mut.Args)
	default:
		return false
	}
	if out, ok := resp.(*arpc.MsgSrvMutation); ok {
		out.Result = res
	}
	r.sync(leader)
	return true
}

func (r *routingConn) Notify(
	ctx context.Context, method arpc.ServerMethod, args any,
) bool {
	return false
}

var _ arpc.NetMachConn = &routingConn{}

func selectLeader(mirrors map[string]*arpc.Client) *arpc.Client {
	var ids []string
	for id := range mirrors {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	for _, id := range ids {
		c := mirrors[id]
		if c == nil || c.NetMach == nil {
			continue
		}
		if c.Mach.Not1(ssrpc.ClientStates.Ready) ||
			c.Mach.Not1(ssrpc.ClientStates.HandshakeDone) {
			continue
		}
		if c.NetMach.Is1(ss.Cluster.Leader) {
			return c
		}
	}
	return nil
}

func updateFromLeader(nmInt *arpc.NetMachInternal, leader *arpc.Client) {
	if leader == nil || leader.NetMach == nil || nmInt == nil {
		return
	}
	nmInt.Lock()
	nmInt.UpdateClock(leader.NetMach.Time(nil),
		leader.NetMach.QueueTick(), leader.NetMach.MachineTick())
}

type consumerHandlers struct {
	m *Machine
}

func (h *consumerHandlers) ServerPayloadState(e *am.Event) {
	args := am.ParseArgs[arpc.AServerPayload](e.Args)
	if args == nil || args.Payload == nil {
		return
	}
	switch resp := args.Payload.Data.(type) {
	case *AClusterResp:
		h.m.onResp(resp)
	case AClusterResp:
		h.m.onResp(&resp)
	}
}

func sameAddr(a, b string) bool {
	ah, ap, errA := net.SplitHostPort(a)
	bh, bp, errB := net.SplitHostPort(b)
	if errA != nil || errB != nil || ap != bp {
		return a == b
	}
	return normalizeHost(ah) == normalizeHost(bh)
}

func normalizeHost(host string) string {
	host = strings.ToLower(strings.Trim(host, "[]"))
	if host == "" || host == "localhost" {
		return "localhost"
	}
	if ip := net.ParseIP(host); ip != nil &&
		(ip.IsLoopback() || ip.IsUnspecified()) {
		return "localhost"
	}
	return host
}

// ///// ///// /////

// ///// CLIENT

// ///// ///// /////

// Client connects to a cluster of mirror machines without a local state
// machine.
type Client struct {
	*arpc.NetworkMachine

	Mirrors map[string]*arpc.Client

	id     string
	opts   Opts
	schema am.Schema
	names  am.S
	nmInt  *arpc.NetMachInternal
	mu     sync.Mutex
	opMx   sync.Mutex
}

// NewClient connects to an existing cluster at the given endpoints.
func NewClient(
	id string, schema am.Schema, stateNames am.S,
	endpoints []string, opts *Opts,
) (*Client, error) {
	o := opts.withDefaults()
	if len(endpoints) == 0 {
		return nil, errors.New("cluster: no endpoints")
	}
	if err := validateSchema(schema, stateNames); err != nil {
		return nil, err
	}
	names := stateNames

	ctx := context.Background()
	var (
		first *arpc.Client
		errs  []error
	)
	clients := map[string]*arpc.Client{}
	for i, addr := range endpoints {
		cl, err := connectClient(ctx, addr,
			fmt.Sprintf("%s-c%d", id, i), schema, o.RPCTimeout, o.ClientOpts)
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", addr, err))
			continue
		}
		if cl.NetMach == nil || cl.NetMach.Schema() == nil ||
			!schemaCompatible(cl.NetMach.Schema(), schema) {
			stopArpcClient(cl)
			errs = append(errs, fmt.Errorf("%s: schema mismatch", addr))
			continue
		}
		rid := cl.NetMach.RemoteId()
		if rid == "" {
			rid = cl.Id
		}
		if first == nil {
			first = cl
		}
		clients[rid] = cl
	}
	if first == nil {
		return nil, errors.Join(errs...)
	}

	c := &Client{
		Mirrors: clients,
		id:      id,
		opts:    o,
		schema:  schema,
		names:   names,
	}

	rc := &routingConn{
		names:  names,
		leader: c.leader,
		sync:   c.syncFromLeader,
		opMx:   &c.opMx,
	}
	nm, nmInt, err := arpc.NewNetworkMachine(
		first.Mach.Context(), id, rc, schema, names, first.NetMach, nil, false)
	if err != nil {
		for _, cl := range clients {
			stopArpcClient(cl)
		}
		return nil, err
	}
	c.NetworkMachine = nm
	c.nmInt = nmInt
	nm.OnDispose(func(id string, ctx context.Context) {
		c.stopMirrors()
	})

	go c.syncLoop()
	return c, nil
}

func stopArpcClient(c *arpc.Client) {
	if c == nil {
		return
	}
	if c.NetMach != nil {
		c.Stop(nil, nil, true)
		return
	}
	if c.Mach != nil {
		c.Mach.Dispose()
	}
}

func connectClient(
	ctx context.Context, addr, id string, schema am.Schema,
	timeout time.Duration, clientOpts *arpc.ClientOpts,
) (*arpc.Client, error) {
	var opts arpc.ClientOpts
	if clientOpts != nil {
		opts = *clientOpts
	}
	cl, err := arpc.NewClient(ctx, addr, id, schema, &opts)
	if err != nil {
		return nil, err
	}
	cl.CallTimeout = timeout
	cl.CallRetries = 0
	cl.CallRetryTimeout = timeout
	cl.Start(nil)
	if err := amhelp.WaitForAll(ctx, timeout,
		cl.Mach.When1(ssrpc.ClientStates.Ready, ctx)); err != nil {
		stopArpcClient(cl)
		return nil, err
	}
	return cl, nil
}

func (c *Client) leader() *arpc.Client {
	c.mu.Lock()
	defer c.mu.Unlock()
	return selectLeader(c.Mirrors)
}

func (c *Client) syncFromLeader(leader *arpc.Client) {
	updateFromLeader(c.nmInt, leader)
}

func (c *Client) syncLoop() {
	t := time.NewTicker(c.opts.HeartbeatInterval)
	defer t.Stop()
	for {
		select {
		case <-c.Context().Done():
			return
		case <-t.C:
			c.opMx.Lock()
			c.syncFromLeader(c.leader())
			c.opMx.Unlock()
		}
	}
}

func (c *Client) stopMirrors() {
	c.mu.Lock()
	clients := make([]*arpc.Client, 0, len(c.Mirrors))
	for _, cl := range c.Mirrors {
		clients = append(clients, cl)
	}
	c.Mirrors = map[string]*arpc.Client{}
	c.mu.Unlock()
	for _, cl := range clients {
		stopArpcClient(cl)
	}
}

// Stop disconnects the client from all mirrors.
func (c *Client) Stop() {
	if c.NetworkMachine != nil {
		c.NetworkMachine.Dispose()
	}
}

// ///// ///// /////

// ///// ARGS

// ///// ///// /////

const APrefix = "cluster"

// Args is shared pkg args for Any state.
type Args struct {
	am.ArgsBase
}

func (Args) ArgsPrefix() string {
	return APrefix
}

// AClusterMsg is an internal cluster RPC request transported over aRPC.
type AClusterMsg struct {
	Args

	Type         string
	From         string
	RequestID    string
	Term         uint64
	Candidate    string
	LastLogIndex uint64
	LastLogTerm  uint64
	PrevLogIndex uint64
	PrevLogTerm  uint64
	Entries      []logEntry
	LeaderCommit uint64
	LeaderTime   am.Time
}

func (a AClusterMsg) ArgsPrefix() string {
	return APrefix + "msg"
}

// AClusterResp is an internal cluster RPC response sent via Server.SendPayload.
type AClusterResp struct {
	RequestID  string
	Term       uint64
	Granted    bool
	Success    bool
	MatchIndex uint64
}

func init() {
	gob.Register(&AClusterMsg{})
	gob.Register(&AClusterResp{})
}
