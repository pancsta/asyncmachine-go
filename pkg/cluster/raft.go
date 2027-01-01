package cluster

import (
	"sort"
	"strings"
	"time"

	am "github.com/pancsta/asyncmachine-go/pkg/machine"
)

type logEntry struct {
	Index  uint64
	Term   uint64
	Type   am.MutationType
	States am.S
	Args   am.A
}

type clusterTracer struct {
	*am.TracerNoOp
	m *Machine
}

func (t *clusterTracer) TracerId() string {
	return "cluster-tracer"
}

func (t *clusterTracer) TransitionEnd(tx *am.Transition) {
	m := t.m
	if tx.Mutation != nil {
		for _, state := range tx.CalledStates() {
			if state != ss.Cluster.Healthcheck {
				continue
			}
			msg := am.ParseArgs[AClusterMsg](tx.Args())
			if msg != nil && msg.Type != "" {
				go m.handleMsg(msg)
			}
		}
	}
	if m.applying.Load() || tx.Mutation == nil {
		return
	}
	if m.Mach.Load().Not1(ss.Cluster.Leader) {
		return
	}
	called := tx.CalledStates()
	filtered := am.S{}
	for _, state := range called {
		if state == am.StateException || strings.HasPrefix(state, "Cluster") {
			continue
		}
		filtered = append(filtered, state)
	}
	if len(filtered) == 0 {
		return
	}

	m.mu.Lock()
	entry := logEntry{
		Index:  uint64(len(m.log)) + 1,
		Term:   m.term,
		Type:   tx.Type(),
		States: filtered,
		Args:   tx.Args(),
	}
	m.log = append(m.log, entry)
	m.mu.Unlock()

	if m.Mach.Load().Not1(ss.Cluster.Commiting) {
		m.Mach.Load().Add1(ss.Cluster.Commiting, nil)
	}
	select {
	case m.wake <- struct{}{}:
	default:
	}
}

func (m *Machine) resetElectionLocked() {
	spread := m.opts.ElectionTimeoutMax - m.opts.ElectionTimeoutMin
	var h uint64 = 1469598103934665603
	for i := 0; i < len(m.id); i++ {
		h ^= uint64(m.id[i])
		h *= 1099511628211
	}
	h ^= m.term * 0x9e3779b97f4a7c15
	ms := spread.Milliseconds()
	var extra time.Duration
	if ms > 0 {
		extra = time.Duration(h%uint64(ms+1)) * time.Millisecond
	}
	m.nextElection = time.Now().Add(m.opts.ElectionTimeoutMin + extra)
}

func (m *Machine) raftLoop() {
	interval := m.opts.HeartbeatInterval / 2
	if interval < 10*time.Millisecond {
		interval = 10 * time.Millisecond
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-m.Context().Done():
			return
		case <-ticker.C:
			if m.paused.Load() {
				continue
			}
			m.raftStep()
		case <-m.wake:
			if m.Mach.Load().Is1(ss.Cluster.Leader) {
				m.replicate()
			}
		}
	}
}

func (m *Machine) raftStep() {
	if m.Mach.Load().Is1(ss.Cluster.Leader) {
		m.replicate()
		return
	}
	m.mu.Lock()
	ready := m.bootstrapped && !m.electing && time.Now().After(m.nextElection)
	m.mu.Unlock()
	if ready {
		m.startElection()
	}
}

func (m *Machine) startElection() {
	m.mu.Lock()
	if m.electing || m.Mach.Load().Is1(ss.Cluster.Leader) {
		m.mu.Unlock()
		return
	}
	m.electing = true
	m.term++
	term := m.term
	m.VoteFor = m.id
	m.resetElectionLocked()
	lastIndex := uint64(len(m.log))
	var lastTerm uint64
	if lastIndex > 0 {
		lastTerm = m.log[lastIndex-1].Term
	}
	var peerIDs []string
	for pid := range m.Mirrors {
		peerIDs = append(peerIDs, pid)
	}
	m.mu.Unlock()

	defer func() {
		m.mu.Lock()
		m.electing = false
		m.resetElectionLocked()
		m.mu.Unlock()
	}()

	m.Mach.Load().Remove1(ss.Cluster.Leader, nil)
	m.Mach.Load().Add1(ss.Cluster.Voting, nil)

	majority := (len(peerIDs)+1)/2 + 1
	votes := 1
	if votes >= majority {
		m.becomeLeader(term)
		return
	}

	respCh := make(chan *AClusterResp, len(peerIDs))
	for _, pid := range peerIDs {
		pid := pid
		go func() {
			resp, ok := m.callPeer(pid, &AClusterMsg{
				Type:         "vote",
				From:         m.id,
				Candidate:    m.id,
				Term:         term,
				LastLogIndex: lastIndex,
				LastLogTerm:  lastTerm,
			})
			if !ok {
				resp = nil
			}
			respCh <- resp
		}()
	}

	deadline := time.NewTimer(m.opts.RPCTimeout)
	defer deadline.Stop()
	for i := 0; i < len(peerIDs); i++ {
		select {
		case resp := <-respCh:
			if resp == nil {
				continue
			}
			if resp.Term > term {
				m.stepDown(resp.Term)
				return
			}
			if resp.Granted {
				votes++
				if votes >= majority {
					m.mu.Lock()
					current := m.term
					m.mu.Unlock()
					if current == term {
						m.becomeLeader(term)
					}
					return
				}
			}
		case <-deadline.C:
			return
		case <-m.Context().Done():
			return
		}
	}
}

func (m *Machine) becomeLeader(term uint64) {
	m.mu.Lock()
	if m.term != term {
		m.mu.Unlock()
		return
	}
	m.leaderID = m.id
	last := uint64(len(m.log))
	for pid := range m.Mirrors {
		m.nextIndex[pid] = last + 1
		m.matchIndex[pid] = 0
	}
	m.mu.Unlock()

	m.Mach.Load().Remove1(ss.Cluster.Voting, nil)
	m.Mach.Load().Add1(ss.Cluster.Leader, nil)
	select {
	case m.wake <- struct{}{}:
	default:
	}
}

func (m *Machine) stepDown(term uint64) {
	m.mu.Lock()
	if term > m.term {
		m.term = term
	}
	m.VoteFor = ""
	m.VoteFor = ""
	m.leaderID = ""
	m.resetElectionLocked()
	m.mu.Unlock()

	m.Mach.Load().Remove1(ss.Cluster.Leader, nil)
	m.Mach.Load().Remove1(ss.Cluster.Voting, nil)
}

func (m *Machine) handleVote(msg *AClusterMsg) *AClusterResp {
	m.mu.Lock()
	higher := false
	if msg.Term > m.term {
		m.term = msg.Term
		m.VoteFor = ""
		higher = true
		m.resetElectionLocked()
	}
	granted := false
	if msg.Term == m.term {
		lastIndex := uint64(len(m.log))
		var lastTerm uint64
		if lastIndex > 0 {
			lastTerm = m.log[lastIndex-1].Term
		}
		upToDate := msg.LastLogTerm > lastTerm ||
			(msg.LastLogTerm == lastTerm && msg.LastLogIndex >= lastIndex)
		if (m.VoteFor == "" || m.VoteFor == msg.Candidate) && upToDate {
			m.VoteFor = msg.Candidate
			granted = true
			m.resetElectionLocked()
		}
	}
	term := m.term
	m.mu.Unlock()

	if higher {
		m.Mach.Load().Remove1(ss.Cluster.Leader, nil)
		m.Mach.Load().Remove1(ss.Cluster.Voting, nil)
	}
	return &AClusterResp{
		RequestID: msg.RequestID,
		Term:      term,
		Granted:   granted,
	}
}

func (m *Machine) handleAppend(msg *AClusterMsg) *AClusterResp {
	m.mu.Lock()
	if msg.Term < m.term {
		term := m.term
		m.mu.Unlock()
		return &AClusterResp{
			RequestID: msg.RequestID,
			Term:      term,
			Success:   false,
		}
	}
	m.mu.Unlock()

	// A rejoining follower with a divergent, higher local clock must discard
	// its local state and reconnect clients through a fresh server.
	if (m.rejoining.Load() || m.Mach.Load().Is1(ss.Cluster.Leader)) &&
		len(msg.LeaderTime) == len(m.names) &&
		m.localTimeHigher(msg.LeaderTime) {
		_ = m.recreateLocalAndServer()
	}
	m.rejoining.Store(false)

	m.mu.Lock()
	higher := msg.Term > m.term
	if higher {
		m.term = msg.Term
		m.VoteFor = ""
	}
	m.leaderID = msg.From
	m.lastHeart = time.Now()
	m.resetElectionLocked()

	if msg.PrevLogIndex > uint64(len(m.log)) ||
		(msg.PrevLogIndex > 0 &&
			m.log[msg.PrevLogIndex-1].Term != msg.PrevLogTerm) {

		term := m.term
		m.mu.Unlock()
		if higher {
			m.Mach.Load().Remove1(ss.Cluster.Leader, nil)
			m.Mach.Load().Remove1(ss.Cluster.Voting, nil)
		}
		return &AClusterResp{
			RequestID: msg.RequestID,
			Term:      term,
			Success:   false,
		}
	}

	for _, entry := range msg.Entries {
		if entry.Index == 0 {
			continue
		}
		if entry.Index <= uint64(len(m.log)) {
			if m.log[entry.Index-1].Term == entry.Term {
				continue
			}
			m.log = m.log[:entry.Index-1]
		}
		m.log = append(m.log, entry)
	}
	lastIndex := uint64(len(m.log))
	if msg.LeaderCommit > m.CommitIndex {
		commit := msg.LeaderCommit
		if commit > lastIndex {
			commit = lastIndex
		}
		m.CommitIndex = commit
	}
	var toApply []logEntry
	if m.CommitIndex > m.LastApplied {
		toApply = append(toApply, m.log[m.LastApplied:m.CommitIndex]...)
	}
	commit := m.CommitIndex
	term := m.term
	m.mu.Unlock()

	if higher {
		m.Mach.Load().Remove1(ss.Cluster.Leader, nil)
		m.Mach.Load().Remove1(ss.Cluster.Voting, nil)
	}
	if len(toApply) > 0 {
		m.Mach.Load().Add1(ss.Cluster.Syncing, nil)
		for _, entry := range toApply {
			m.applyEntry(entry)
		}
		m.Mach.Load().Remove1(ss.Cluster.Syncing, nil)
		m.Mach.Load().Add1(ss.Cluster.Synced, nil)
		m.mu.Lock()
		m.LastApplied = commit
		m.CommitIndex = commit
		m.mu.Unlock()
	} else if m.Mach.Load().Not1(ss.Cluster.Synced) {
		m.Mach.Load().Add1(ss.Cluster.Synced, nil)
	}

	return &AClusterResp{
		RequestID:  msg.RequestID,
		Term:       term,
		Success:    true,
		MatchIndex: lastIndex,
	}
}

func (m *Machine) applyEntry(entry logEntry) {
	local := m.Mach.Load()
	if local == nil {
		return
	}
	m.applying.Store(true)
	defer m.applying.Store(false)
	switch entry.Type {
	case am.MutationAdd:
		local.Add(entry.States, entry.Args)
	case am.MutationRemove:
		local.Remove(entry.States, entry.Args)
	case am.MutationSet:
		local.Set(entry.States, entry.Args)
	}
}

func (m *Machine) advanceCommit(idx uint64) {
	m.mu.Lock()
	if idx <= m.CommitIndex {
		m.mu.Unlock()
		return
	}
	m.CommitIndex = idx
	m.LastApplied = idx
	m.mu.Unlock()

	m.Mach.Load().Add1(ss.Cluster.Commited, nil)
	m.Mach.Load().Remove1(ss.Cluster.Commiting, nil)
}

func (m *Machine) replicate() {
	m.mu.Lock()
	term := m.term
	commit := m.CommitIndex
	peers := make([]string, 0, len(m.Mirrors))
	for pid := range m.Mirrors {
		peers = append(peers, pid)
	}
	lastIndex := uint64(len(m.log))
	m.mu.Unlock()

	if len(peers) == 0 {
		m.advanceCommit(lastIndex)
		return
	}

	type result struct {
		peer string
		resp *AClusterResp
		ok   bool
	}
	ch := make(chan result, len(peers))
	for _, pid := range peers {
		pid := pid
		go func() {
			m.mu.Lock()
			next := m.nextIndex[pid]
			if next == 0 {
				next = 1
			}
			prevIdx := next - 1
			var prevTerm uint64
			if prevIdx > 0 && prevIdx <= uint64(len(m.log)) {
				prevTerm = m.log[prevIdx-1].Term
			}
			var entries []logEntry
			if prevIdx < uint64(len(m.log)) {
				entries = append(entries, m.log[prevIdx:]...)
			}
			m.mu.Unlock()
			resp, ok := m.callPeer(pid, &AClusterMsg{
				Type:         "append",
				From:         m.id,
				Term:         term,
				PrevLogIndex: prevIdx,
				PrevLogTerm:  prevTerm,
				Entries:      entries,
				LeaderCommit: commit,
				LeaderTime:   m.Mach.Load().Time(nil),
			})
			ch <- result{peer: pid, resp: resp, ok: ok}
		}()
	}

	deadline := time.NewTimer(m.opts.HeartbeatInterval)
	defer deadline.Stop()
loop:
	for i := 0; i < len(peers); i++ {
		select {
		case res := <-ch:
			if !res.ok || res.resp == nil {
				continue
			}
			if res.resp.Term > term {
				m.stepDown(res.resp.Term)
				return
			}
			m.mu.Lock()
			if res.resp.Success {
				m.matchIndex[res.peer] = res.resp.MatchIndex
				m.nextIndex[res.peer] = res.resp.MatchIndex + 1
			} else if m.nextIndex[res.peer] > 1 {
				m.nextIndex[res.peer]--
			}
			m.mu.Unlock()
		case <-deadline.C:
			break loop
		case <-m.Context().Done():
			return
		}
	}

	m.mu.Lock()
	matches := make([]uint64, 0, len(peers)+1)
	matches = append(matches, uint64(len(m.log)))
	for _, pid := range peers {
		matches = append(matches, m.matchIndex[pid])
	}
	sort.Slice(matches, func(i, j int) bool { return matches[i] > matches[j] })
	q := len(matches)/2 + 1
	newCommit := uint64(0)
	if q <= len(matches) {
		newCommit = matches[q-1]
	}
	advanced := newCommit > m.CommitIndex && newCommit > 0
	m.mu.Unlock()

	if advanced {
		m.advanceCommit(newCommit)
	}
}
