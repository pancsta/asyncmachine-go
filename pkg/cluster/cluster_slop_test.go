package cluster

import (
	"context"
	"errors"
	"net"
	"slices"
	"testing"
	"time"

	am "github.com/pancsta/asyncmachine-go/pkg/machine"

	"github.com/pancsta/asyncmachine-go/pkg/cluster/states"
)

type testStatesDef struct {
	*am.StatesBase
	Foo string
	Bar string
	Op1 string
	Op2 string
	Op3 string
	Op4 string
	Op5 string
}

type testStatesDef2 struct {
	*am.StatesBase
	Foo string
	Bar string
	Baz string
}

var (
	testSS    = am.NewStates(testStatesDef{})
	testSS2   = am.NewStates(testStatesDef2{})
	testNames = am.SAdd(testSS.Names(), states.ClusterStates.Names(),
		am.S{"ClusterException"})
	testNames2 = am.SAdd(testSS2.Names(), states.ClusterStates.Names(),
		am.S{"ClusterException"})
	testSchema = am.Schema{
		am.StateException: {Multi: true},
		testSS.Foo:        {},
		testSS.Bar:        {},
		testSS.Op1:        {},
		testSS.Op2:        {},
		testSS.Op3:        {},
		testSS.Op4:        {},
		testSS.Op5:        {},
	}.Merge(states.ClusterSchema)
	testSchema2 = am.Schema{
		am.StateException: {Multi: true},
		testSS2.Foo:       {},
		testSS2.Bar:       {},
		testSS2.Baz:       {},
	}.Merge(states.ClusterSchema)
)

func testOpts() *Opts {
	return &Opts{
		HeartbeatInterval:  50 * time.Millisecond,
		ElectionTimeoutMin: 150 * time.Millisecond,
		ElectionTimeoutMax: 350 * time.Millisecond,
		RPCTimeout:         500 * time.Millisecond,
	}
}

func freeAddr(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().String()
	_ = l.Close()
	return addr
}

func TestClusterMachineDoesNotConnectToSelf(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	addr := freeAddr(t)
	_, port, err := net.SplitHostPort(addr)
	if err != nil {
		t.Fatal(err)
	}
	m, err := NewClusterMachine(ctx, "self", testSchema, testNames, addr,
		[]string{addr, "localhost:" + port}, testOpts())
	if err != nil {
		t.Fatal(err)
	}
	defer m.Stop()

	m.mu.Lock()
	mirrors := len(m.Mirrors)
	bootstrapped := m.bootstrapped
	m.mu.Unlock()
	if mirrors != 0 {
		t.Fatalf("mirror connected to itself: %d peers", mirrors)
	}
	if !bootstrapped {
		t.Fatal("mirror with only self endpoints should be bootstrapped")
	}
}

func TestClusterSchemaRequired(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	schema := am.Schema{
		am.StateException: {Multi: true},
		testSS.Foo:        {},
		testSS.Bar:        {},
	}
	if _, err := NewClusterMachine(ctx, "m1", schema, testSS.Names(),
		freeAddr(t), nil, testOpts()); !errors.Is(err, am.ErrSchema) {
		t.Fatalf("expected ErrSchema from mirror, got %v", err)
	}
	if _, err := NewClient("c1", schema, testSS.Names(),
		[]string{"127.0.0.1:1"}, testOpts()); !errors.Is(err, am.ErrSchema) {
		t.Fatalf("expected ErrSchema from client, got %v", err)
	}
}

func startMirrors(
	t *testing.T, ctx context.Context, ids ...string,
) ([]*Machine, []context.CancelFunc) {
	t.Helper()
	addrs := make([]string, len(ids))
	for i := range addrs {
		addrs[i] = freeAddr(t)
	}
	var mirrors []*Machine
	var cancels []context.CancelFunc
	for i, id := range ids {
		var endpoints []string
		for j, addr := range addrs {
			if i != j {
				endpoints = append(endpoints, addr)
			}
		}
		mctx, cancel := context.WithCancel(ctx)
		m, err := NewClusterMachine(mctx, id, testSchema, testNames,
			addrs[i], endpoints, testOpts())
		if err != nil {
			t.Fatal(err)
		}
		mirrors = append(mirrors, m)
		cancels = append(cancels, cancel)
	}
	return mirrors, cancels
}

func startCluster(
	t *testing.T, ctx context.Context, mirrors []*Machine,
) *Client {
	t.Helper()
	var endpoints []string
	for _, m := range mirrors {
		endpoints = append(endpoints, m.Addr)
	}
	cm, err := NewClient("cm", testSchema, testNames, endpoints, testOpts())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(cm.Stop)
	return cm
}

func waitLeader(
	t *testing.T, ctx context.Context, mirrors []*Machine, exclude string,
) *Machine {
	t.Helper()
	deadline := time.Now().Add(8 * time.Second)
	var stable *Machine
	stableCount := 0
	for time.Now().Before(deadline) && ctx.Err() == nil {
		var leader *Machine
		leaders := 0
		for _, m := range mirrors {
			if m.id == exclude {
				continue
			}
			if m.Mach.Load().Is1(ss.Cluster.Leader) {
				leaders++
				leader = m
			}
		}
		if leaders == 1 {
			if leader == stable {
				stableCount++
			} else {
				stable = leader
				stableCount = 0
			}
			if stableCount >= 4 {
				return leader
			}
		} else {
			stable = nil
			stableCount = 0
		}
		time.Sleep(20 * time.Millisecond)
	}
	for _, m := range mirrors {
		t.Logf("%s: %s", m.id, m.Mach.Load().String())
	}
	t.Fatal("no single leader elected")
	return nil
}

func waitState(
	t *testing.T, ctx context.Context, mirrors []*Machine,
	state string, active bool, skip string,
) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) && ctx.Err() == nil {
		ok := true
		for _, m := range mirrors {
			if m.id == skip {
				continue
			}
			has := m.Mach.Load().Is1(state)
			if has != active {
				ok = false
			}
		}
		if ok {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	for _, m := range mirrors {
		t.Logf("%s: %s", m.id, m.Mach.Load().StringAll())
	}
	t.Fatalf("state %s active=%v not replicated", state, active)
}

func TestClusterStates(t *testing.T) {
	names := states.ClusterStates.Names()
	for _, name := range []string{
		"ClusterVoting", "ClusterLeader",
		"ClusterCommiting", "ClusterCommited", "ClusterSyncing",
		"ClusterSynced", "ClusterStart", "ClusterReady",
		"ClusterConnecting", "ClusterConnected", "ClusterConnectedFully",
		"ClusterErrNetwork",
		"ClusterErrConnecting",
	} {
		if !slices.Contains(names, name) {
			t.Fatalf("missing state %s in %v", name, names)
		}
	}
	if !states.ClusterSchema.HasStates(am.S{"ClusterException"}) {
		t.Fatalf("missing ClusterException in schema")
	}
	if _, ok := states.ClusterSchema[am.StateException]; ok {
		t.Fatal("unexpected top-level Exception in schema")
	}
	if slices.Contains(names, "Start") || slices.Contains(names, "Ready") ||
		slices.Contains(names, "Voting") {
		t.Fatalf("unexpected unprefixed state in %v", names)
	}
}

func TestClusterElectionAndReplication(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	mirrors, cancels := startMirrors(t, ctx, "m1", "m2", "m3")
	for _, c := range cancels {
		defer c()
	}
	cm := startCluster(t, ctx, mirrors)

	leader := waitLeader(t, ctx, mirrors, "")
	t.Logf("leader: %s", leader.id)

	waitCmLeader(t, ctx, cm, "")

	if res := cm.Add1(testSS.Foo, nil); res == am.Canceled {
		t.Fatal("mutation canceled")
	}
	waitState(t, ctx, mirrors, testSS.Foo, true, "")
	if leader.Mach.Load().Not1(ss.Cluster.Commited) {
		t.Fatalf("leader not Commited: %s", leader.Mach.Load().StringAll())
	}
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		ok := true
		for _, m := range mirrors {
			if m.Mach.Load().Tick(testSS.Foo) != leader.Mach.Load().Tick(testSS.Foo) {
				ok = false
			}
		}
		if ok {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	for _, m := range mirrors {
		tick := m.Mach.Load().Tick(testSS.Foo)
		leaderTick := leader.Mach.Load().Tick(testSS.Foo)
		if tick != leaderTick {
			t.Fatalf("%s tick %d != leader tick %d", m.id, tick, leaderTick)
		}
	}
}

func TestClusterFailover(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	mirrors, cancels := startMirrors(t, ctx, "m1", "m2", "m3")
	for _, c := range cancels {
		defer c()
	}
	cm := startCluster(t, ctx, mirrors)

	leader := waitLeader(t, ctx, mirrors, "")
	waitCmLeader(t, ctx, cm, leader.id)
	if res := cm.Add1(testSS.Foo, nil); res == am.Canceled {
		t.Fatal("mutation canceled")
	}
	waitState(t, ctx, mirrors, testSS.Foo, true, "")

	// stop the leader
	old := leader.id
	leader.Stop()
	newLeader := waitLeader(t, ctx, mirrors, old)
	t.Logf("new leader: %s", newLeader.id)

	waitCmLeader(t, ctx, cm, newLeader.id)

	if res := cm.Add1(testSS.Bar, nil); res == am.Canceled {
		t.Fatal("mutation after failover canceled")
	}
	waitState(t, ctx, mirrors, testSS.Bar, true, old)
}

func TestClusterNoQuorum(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	mirrors, cancels := startMirrors(t, ctx, "m1", "m2", "m3")
	for _, c := range cancels {
		defer c()
	}
	cm := startCluster(t, ctx, mirrors)

	leader := waitLeader(t, ctx, mirrors, "")
	waitCmLeader(t, ctx, cm, leader.id)
	time.Sleep(300 * time.Millisecond)
	// stop followers
	stopped := 0
	for _, m := range mirrors {
		if m == leader {
			continue
		}
		if stopped < 2 {
			m.Stop()
			stopped++
		}
	}
	// wait for disconnects / election timeouts to settle
	time.Sleep(600 * time.Millisecond)

	cm.Add1(testSS.Foo, nil)
	time.Sleep(500 * time.Millisecond)
	if leader.Mach.Load().Not1(ss.Cluster.Commiting) {
		t.Fatalf("expected Commiting without quorum: %s",
			leader.Mach.Load().StringAll())
	}
	if leader.Mach.Load().Is1(ss.Cluster.Commited) {
		t.Fatalf("committed without quorum: %s", leader.Mach.Load().StringAll())
	}
}

func TestClusterSchemaMismatch(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	good, goodCancel := startMirrors(t, ctx, "m1")
	defer goodCancel[0]()
	badCtx, badCancel := context.WithCancel(ctx)
	defer badCancel()
	bad, err := NewClusterMachine(badCtx, "m2", testSchema2, testNames2,
		freeAddr(t), []string{good[0].Addr}, testOpts())
	if err != nil {
		t.Fatal(err)
	}

	cm, err := NewClient("cm", testSchema, testNames,
		[]string{good[0].Addr, bad.Addr}, testOpts())
	if err != nil {
		t.Fatal(err)
	}
	defer cm.Stop()
	if len(cm.Mirrors) != 1 {
		t.Fatalf("expected only good mirror, got %d: %s",
			len(cm.Mirrors), cm.StringAll())
	}
}

func waitCmLeader(t *testing.T, ctx context.Context, cm *Client, id string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) && ctx.Err() == nil {
		l := cm.leader()
		if l != nil && (id == "" || l.NetMach.RemoteId() == id) {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("cluster machine did not sync leader %q: %s", id, cm.String())
}

func TestClusterRemote(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	mirrors, cancels := startMirrors(t, ctx, "m1", "m2", "m3")
	for _, c := range cancels {
		defer c()
	}
	src := startCluster(t, ctx, mirrors)
	_ = src
	leader := waitLeader(t, ctx, mirrors, "")

	var endpoints []string
	for _, m := range mirrors {
		endpoints = append(endpoints, m.Addr)
	}
	remote, err := NewClient("remote", testSchema, testNames, endpoints,
		testOpts())
	if err != nil {
		t.Fatal(err)
	}
	defer remote.Stop()

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if l := remote.leader(); l != nil && l.NetMach.RemoteId() == leader.id {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if l := remote.leader(); l == nil || l.NetMach.RemoteId() != leader.id {
		t.Fatalf("remote cluster did not sync leader: %s", remote.String())
	}

	if res := remote.Add1(testSS.Foo, nil); res == am.Canceled {
		t.Fatal("remote mutation canceled")
	}
	waitState(t, ctx, mirrors, testSS.Foo, true, "")
	deadline = time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) && remote.Not1(testSS.Foo) {
		time.Sleep(20 * time.Millisecond)
	}
	if remote.Not1(testSS.Foo) {
		t.Fatalf("remote cluster did not sync Foo: %s", remote.String())
	}

	old := leader.id
	leader.Stop()
	newLeader := waitLeader(t, ctx, mirrors, old)
	deadline = time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if l := remote.leader(); l != nil && l.NetMach.RemoteId() == newLeader.id {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if l := remote.leader(); l == nil || l.NetMach.RemoteId() != newLeader.id {
		t.Fatalf("remote cluster did not follow failover: %s", remote.String())
	}
	if res := remote.Add1(testSS.Bar, nil); res == am.Canceled {
		t.Fatal("remote mutation after failover canceled")
	}
	waitState(t, ctx, mirrors, testSS.Bar, true, old)
}

func TestRaftAcceptanceScenario(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	nodes, cancels := startMirrors(t, ctx, "S1", "S2", "S3")
	for _, c := range cancels {
		defer c()
	}
	cm := startCluster(t, ctx, nodes)

	s1 := waitLeader(t, ctx, nodes, "")
	var s2, s3 *Machine
	for _, n := range nodes {
		if n.id == s1.id {
			continue
		}
		if s2 == nil {
			s2 = n
		} else {
			s3 = n
		}
	}
	waitCmLeader(t, ctx, cm, s1.id)

	// Put(x, 1) replicated and committed on all 3 nodes.
	if cm.Add1(testSS.Op1, nil) == am.Canceled {
		t.Fatal("Op1 canceled")
	}
	waitState(t, ctx, nodes, testSS.Op1, true, "")

	// S3 becomes unresponsive; Put(y, 2) and Put(x, 3) commit on S1 + S2.
	s3.disconnect()
	time.Sleep(100 * time.Millisecond)
	if cm.Add1(testSS.Op2, nil) == am.Canceled {
		t.Fatal("Op2 canceled")
	}
	waitState(t, ctx, nodes, testSS.Op2, true, s3.id)
	if cm.Add1(testSS.Op3, nil) == am.Canceled {
		t.Fatal("Op3 canceled")
	}
	waitState(t, ctx, nodes, testSS.Op3, true, s3.id)

	// S1 is isolated and appends Put(x, 4) (uncommitted, never replicated).
	s1.disconnect()
	if s1.Mach.Load().Add1(testSS.Op4, nil) == am.Canceled {
		t.Fatal("Op4 canceled")
	}
	if s1.Mach.Load().Not1(testSS.Op4) {
		t.Fatal("Op4 not applied locally on isolated S1")
	}

	// S3 returns; S2 must win the election because its log is more up-to-date.
	if err := s3.rejoin(); err != nil {
		t.Fatal(err)
	}
	newLeader := waitLeader(t, ctx, nodes, s1.id)
	if newLeader.id != s2.id {
		t.Fatalf("expected up-to-date S2 leader, got %s", newLeader.id)
	}

	// New leader S2 commits Put(x, 5) with S3.
	if s2.Mach.Load().Add1(testSS.Op5, nil) == am.Canceled {
		t.Fatal("Op5 canceled")
	}
	waitState(t, ctx, nodes, testSS.Op5, true, s1.id)
	waitState(t, ctx, nodes, testSS.Op2, true, s1.id)
	waitState(t, ctx, nodes, testSS.Op3, true, s1.id)

	// S1 rejoins with a higher divergent local clock (Op4) and stale log
	// suffix. It must recreate its local machine and aRPC server, reconcile the
	// log with S2, and replay committed entries.
	oldMach := s1.Mach.Load()
	if err := s1.rejoin(); err != nil {
		t.Fatal(err)
	}

	deadline := time.Now().Add(8 * time.Second)
	for time.Now().Before(deadline) && ctx.Err() == nil {
		if s1.Mach.Load() != oldMach &&
			s1.Mach.Load().Is1(testSS.Op1) && s1.Mach.Load().Is1(testSS.Op2) &&
			s1.Mach.Load().Is1(testSS.Op3) && s1.Mach.Load().Is1(testSS.Op5) &&
			s1.Mach.Load().Not1(testSS.Op4) &&
			s1.Mach.Load().Not1(ss.Cluster.Leader) {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if s1.Mach.Load() == oldMach {
		t.Fatal("S1 local machine was not recreated on rejoin")
	}
	if s1.Mach.Load().Is1(testSS.Op4) {
		t.Fatalf("S1 kept uncommitted Op4: %s", s1.Mach.Load().StringAll())
	}
	waitState(t, ctx, nodes, testSS.Op1, true, "")
	waitState(t, ctx, nodes, testSS.Op2, true, "")
	waitState(t, ctx, nodes, testSS.Op3, true, "")
	waitState(t, ctx, nodes, testSS.Op5, true, "")

	// Uncommitted Op4 must be absent from every node.
	for _, n := range nodes {
		if n.Mach.Load().Is1(testSS.Op4) {
			t.Fatalf("%s kept uncommitted Op4: %s", n.id, n.Mach.Load().StringAll())
		}
	}

	// The recreated aRPC server on S1 must accept new clients and serve the
	// reconciled local machine.
	probe, err := connectClient(ctx, s1.Addr, "rejoin-probe",
		testSchema, testOpts().RPCTimeout, nil)
	if err != nil {
		t.Fatalf("recreated S1 server not reachable: %v", err)
	}
	defer stopArpcClient(probe)
	deadline = time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) && probe.NetMach.Not1(testSS.Op5) {
		time.Sleep(20 * time.Millisecond)
	}
	if probe.NetMach.Not1(testSS.Op5) {
		t.Fatalf("recreated S1 server did not serve Op5: %s",
			probe.NetMach.StringAll())
	}
}
