package machine

import (
	"context"
	"errors"
	"maps"
	"os"
	"regexp"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func init() {
	// debug TODO debug
	if os.Getenv(EnvAmTestRunner) == "" {
		// os.Setenv(EnvAmDebug, "1")
	}
}

func ExampleNew() {
	ctx := context.TODO()
	mach := New(ctx, Schema{
		"Foo": {Require: S{"Bar"}},
		"Bar": {},
	}, nil)
	mach.Add1("Foo", nil)
	mach.Is1("Foo") // false
}

func ExampleNewCommon() {
	// define (tip: use am-gen instead)
	stateStruct := Schema{
		"Foo": {Require: S{"Bar"}},
		"Bar": {},
	}
	stateNames := []string{"Foo", "Bar"}
	type Handlers struct{}
	// func (h *Handlers) FooState(e *Event) {
	// 	args := e.ArgsBase
	// 	mach := e.Machine()
	// 	ctx := mach.NewStateCtx("Foo")
	// 	// unblock
	// 	go func() {
	// 		if ctx.Err() != nil {
	// 			return // expired
	// 		}
	// 		// blocking calls...
	// 		if ctx.Err() != nil {
	// 			return // expired
	// 		}
	// 		mach.Add1("Bar", nil)
	// 	}()
	// }

	// init
	ctx := context.TODO()
	mach, err := NewCommon(ctx, "mach-id",
		stateStruct, stateNames,
		&Handlers{}, nil, nil)
	if err != nil {
		panic(err)
	}
	mach.SemLogger().SetLevel(LogOps)
}

// NewNoRels creates a new machine with no relations between states.
func NewNoRels(t *testing.T, initialState S) *Machine {
	m := New(context.Background(), Schema{
		"A": {},
		"B": {},
		"C": {},
		"D": {},
	}, nil)

	m.SemLogger().SetLogger(func(i LogLevel, msg string, args ...any) {
		t.Logf(msg, args...)
	})
	if os.Getenv(EnvAmDebug) != "" && os.Getenv("AM_TEST_RUNNER") == "" {
		m.SemLogger().SetLevel(LogEverything)
		m.HandlerTimeout = 2 * time.Minute
	}
	if initialState != nil {
		m.Set(initialState, nil)
	}

	return m
}

// NewRels creates a new machine with basic relations between states.
func NewRels(t *testing.T, initialState S) *Machine {
	m := New(context.Background(), Schema{
		"A": {
			Auto:    true,
			Require: S{"C"},
		},
		"B": {
			Multi: true,
			Add:   S{"C"},
		},
		"C": {
			After: S{"D"},
		},
		"D": {
			Add: S{"C", "B"},
		},
	}, nil)

	m.SemLogger().SetLogger(func(i LogLevel, msg string, args ...any) {
		t.Logf(msg, args...)
	})
	if os.Getenv(EnvAmDebug) != "" && os.Getenv("AM_TEST_RUNNER") == "" {
		m.SemLogger().SetLevel(LogEverything)
		m.HandlerTimeout = 2 * time.Minute
	}
	if initialState != nil {
		m.Set(initialState, nil)
	}

	return m
}

// NewNoRels creates a new machine with no relations between states.
func NewCustomStates(t *testing.T, states Schema) *Machine {
	m := New(context.Background(), states, nil)
	m.SemLogger().SetLogger(func(i LogLevel, msg string, args ...any) {
		t.Logf(msg, args...)
	})
	if os.Getenv(EnvAmDebug) != "" && os.Getenv("AM_TEST_RUNNER") == "" {
		m.SemLogger().SetLevel(LogEverything)
		m.HandlerTimeout = 2 * time.Minute
	}

	return m
}

func TestSingleStateActive(t *testing.T) {
	if os.Getenv(EnvAmTestDbgAddr) == "" {
		t.Parallel()
	}
	m := NewNoRels(t, S{"A"})
	assertStates(t, m, S{"A"})

	// dispose
	m.Dispose()
	<-m.WhenDisposed()
}

func TestMultipleStatesActive(t *testing.T) {
	if os.Getenv(EnvAmTestDbgAddr) == "" {
		t.Parallel()
	}
	m := NewNoRels(t, S{"A"})
	m.Add(S{"B"}, nil)
	assertStates(t, m, S{"A", "B"})

	// dispose
	m.Dispose()
	<-m.WhenDisposed()
}

func TestExposeAllStateNames(t *testing.T) {
	if os.Getenv(EnvAmTestDbgAddr) == "" {
		t.Parallel()
	}
	m := NewNoRels(t, S{"A"})
	assert.ElementsMatch(t, S{"A", "B", "C", "D", "Exception"}, m.StateNames())

	// dispose
	m.Dispose()
	<-m.WhenDisposed()
}

func TestStateSet(t *testing.T) {
	if os.Getenv(EnvAmTestDbgAddr) == "" {
		t.Parallel()
	}
	m := NewNoRels(t, S{"A"})
	m.Set(S{"B"}, nil)
	assertStates(t, m, S{"B"})

	// dispose
	m.Dispose()
	<-m.WhenDisposed()
}

func TestStateAdd(t *testing.T) {
	if os.Getenv(EnvAmTestDbgAddr) == "" {
		t.Parallel()
	}
	m := NewNoRels(t, S{"A"})
	m.Add(S{"B"}, nil)
	assertStates(t, m, S{"A", "B"})

	// dispose
	m.Dispose()
	<-m.WhenDisposed()
}

func TestStateRemove(t *testing.T) {
	if os.Getenv(EnvAmTestDbgAddr) == "" {
		t.Parallel()
	}
	m := NewNoRels(t, S{"B", "C"})
	m.Remove(S{"C"}, nil)
	assertStates(t, m, S{"B"})

	// dispose
	m.Dispose()
	<-m.WhenDisposed()
}

func TestPanicWhenStateIsUnknown(t *testing.T) {
	if os.Getenv(EnvAmTestDbgAddr) == "" {
		t.Parallel()
	}
	m := NewNoRels(t, S{"A"})
	assert.Panics(t, func() {
		m.Set(S{"E"}, nil)
	})

	// dispose
	m.Dispose()
	<-m.WhenDisposed()
}

func TestGetStateRelations(t *testing.T) {
	if os.Getenv(EnvAmTestDbgAddr) == "" {
		t.Parallel()
	}
	m := New(context.Background(), Schema{
		"A": {
			Add:     S{"B"},
			Require: S{"B"},
			Auto:    true,
		},
		"B": {},
	}, nil)

	of, err := m.resolver.RelationsOf("A")

	assert.NoErrorf(t, err, "all states are known")
	assert.Nil(t, err)
	assert.Equal(t, []Relation{RelationAdd, RelationRequire},
		of)

	// dispose
	m.Dispose()
	<-m.WhenDisposed()
}

func TestGetRelationsBetweenStates(t *testing.T) {
	if os.Getenv(EnvAmTestDbgAddr) == "" {
		t.Parallel()
	}
	m := New(context.Background(), Schema{
		"A": {
			Add:     S{"B"},
			Require: S{"C"},
			Auto:    true,
		},
		"B": {},
		"C": {},
	}, nil)

	between, err := m.resolver.RelationsBetween("A", "B")

	assert.NoError(t, err)
	assert.Equal(t, []Relation{RelationAdd},
		between)

	// dispose
	m.Dispose()
	<-m.WhenDisposed()
}

func TestSingleToSingleStateTransition(t *testing.T) {
	if os.Getenv(EnvAmTestDbgAddr) == "" {
		t.Parallel()
	}
	m := NewNoRels(t, S{"A", "B"})
	// m.SemLogger().SetLevel(LogEverything)

	// expectations
	events := []string{
		"AExit", "BExit", "CEnter", "AC", "BC", "CState",
	}
	history := trackTransitions(m)

	// transition
	m.Set(S{"C"}, nil)

	// assert the final state
	assertStates(t, m, S{"C"})

	// wait for history to drain the channel
	time.Sleep(10 * time.Millisecond)

	// assert the order
	assertOrder(t, history, events)
	// assert event counts
	assertEventCounts(t, history, 1)

	// dispose
	m.Dispose()
	<-m.WhenDisposed()
}

func TestSingleToMultiStateTransition(t *testing.T) {
	if os.Getenv(EnvAmTestDbgAddr) == "" {
		t.Parallel()
	}
	m := NewNoRels(t, S{"A"})
	events := []string{
		"AExit", "BEnter", "CEnter", "AB", "AC", "BState", "CState",
	}
	history := trackTransitions(m)
	// transition
	m.Set(S{"B", "C"}, nil)
	// assert the final state
	assertStates(t, m, S{"B", "C"})

	// wait for history to drain the channel
	time.Sleep(10 * time.Millisecond)

	// assert the order
	assertOrder(t, history, events)
	// assert event counts
	assertEventCounts(t, history, 1)

	// dispose
	m.Dispose()
	<-m.WhenDisposed()
}

func TestMultiToMultiStateTransition(t *testing.T) {
	if os.Getenv(EnvAmTestDbgAddr) == "" {
		t.Parallel()
	}
	m := NewNoRels(t, S{"A", "B"})
	events := []string{
		"AExit", "BExit", "DEnter", "CEnter", "AD", "AC", "BD", "BC", "CState",
	}
	history := trackTransitions(m)
	// transition
	m.Set(S{"D", "C"}, nil)
	// assert the final state
	assert.ElementsMatch(t, S{"D", "C"}, m.activeStates)

	// wait for history to drain the channel
	time.Sleep(10 * time.Millisecond)

	// assert the order
	assertOrder(t, history, events)
	// assert event counts
	assertEventCounts(t, history, 1)

	// dispose
	m.Dispose()
	<-m.WhenDisposed()
}

func TestMultiToSingleStateTransition(t *testing.T) {
	if os.Getenv(EnvAmTestDbgAddr) == "" {
		t.Parallel()
	}
	m := NewNoRels(t, S{"A", "B"})
	events := []string{
		"AExit", "BExit", "CEnter", "AC", "BC", "AnyEnter", "AEnd", "BEnd",
		"CState", "AnyState",
	}
	history := trackTransitions(m)
	// transition
	m.Set(S{"C"}, nil)
	// assert the final state
	assertStates(t, m, S{"C"})

	// wait for history to drain the channel
	time.Sleep(10 * time.Millisecond)

	// assert the order
	assertOrder(t, history, events)
	// assert event counts
	assertEventCounts(t, history, 1)

	// dispose
	m.Dispose()
	<-m.WhenDisposed()
}

func TestTransitionToActiveState(t *testing.T) {
	if os.Getenv(EnvAmTestDbgAddr) == "" {
		t.Parallel()
	}
	m := NewNoRels(t, S{"A", "B"})

	// history
	history := trackTransitions(m)

	// test
	m.Set(S{"A"}, nil)

	// assert the final state
	assertStates(t, m, S{"A"})
	// assert event counts (none should happen)
	assert.Equal(t, 0, history.Counter["AExit"])
	assert.Equal(t, 0, history.Counter["AnyA"])
	assert.Equal(t, 0, history.Counter["AnyA"])

	// dispose
	m.Dispose()
	<-m.WhenDisposed()
}

func TestAfterRelationWhenEntering(t *testing.T) {
	if os.Getenv(EnvAmTestDbgAddr) == "" {
		t.Parallel()
	}
	m := NewNoRels(t, S{"A", "B"})

	// relations
	m.schema["C"] = State{After: S{"D"}}
	m.schema["A"] = State{After: S{"B"}}

	// history
	events := []string{"DEnter", "CEnter", "AD", "AC"}
	history := trackTransitions(m)

	// test
	m.Set(S{"C", "D"}, nil)

	// assert the final state
	assertStates(t, m, S{"C", "D"})
	assertOrder(t, history, events)
	// assert event counts
	for _, count := range history.Counter {
		assert.Equal(t, 1, count)
	}

	// dispose
	m.Dispose()
	<-m.WhenDisposed()
}

func TestAfterRelationWhenExiting(t *testing.T) {
	if os.Getenv(EnvAmTestDbgAddr) == "" {
		t.Parallel()
	}
	m := NewNoRels(t, S{"A", "B"})

	// relations
	m.schema["C"] = State{After: S{"D"}}
	m.schema["A"] = State{After: S{"B"}}

	// history
	events := []string{"BExit", "AExit", "AD", "AC", "BD", "BC"}
	history := trackTransitions(m)

	// test
	m.Set(S{"C", "D"}, nil)

	// assert the final state
	assertStates(t, m, S{"C", "D"})
	assertOrder(t, history, events)
	// assert event counts
	for _, count := range history.Counter {
		assert.Equal(t, 1, count)
	}

	// dispose
	m.Dispose()
	<-m.WhenDisposed()
}

func TestRequireOrder(t *testing.T) {
	if os.Getenv(EnvAmTestDbgAddr) == "" {
		t.Parallel()
	}
	m := NewCustomStates(t, Schema{
		"A": {
			Auto:    true,
			Require: S{"B", "C"},
		},
		"B": {
			Auto:    true,
			Require: S{"D"},
		},
		"C": {
			Auto: true,
			// After: S{"D", "B"},
		},
		"D":     {Auto: true},
		"Start": {},
	})

	// history
	history := trackTransitions(m)
	t.Logf("Order: %s", m.StateNames())

	// test
	m.Add1("Start", nil)

	// assert the final state
	assertOrder(t, history, []string{"DState", "BState", "AState"})
	assertOrder(t, history, []string{"CState", "AState"})
	assertStates(t, m, S{"A", "B", "C", "D", "Start"})
	// assert event counts
	for s, count := range history.Counter {
		if strings.HasPrefix(s, StateAny) {
			// global handlers run for auto transitions
			assert.Equal(t, 2, count)
		} else {
			assert.Equal(t, 1, count)
		}
	}

	// test the resolver directly
	res := m.Resolver().(*DefaultRelationsResolver)
	res.Transition = &Transition{}

	order := S{"A", "B", "C", "D"}
	res.SortStates(order)
	assert.Equal(t, S{"D", "B", "C", "A"}, order)

	order = S{"C", "D", "A", "B"}
	res.SortStates(order)
	assert.Equal(t, S{"D", "B", "C", "A"}, order)

	order = S{"D", "A", "C", "B"}
	res.SortStates(order)
	assert.Equal(t, S{"D", "B", "C", "A"}, order)

	// dispose
	m.Dispose()
	<-m.WhenDisposed()
}

func TestRemoveRelation(t *testing.T) {
	if os.Getenv(EnvAmTestDbgAddr) == "" {
		t.Parallel()
	}
	m := NewNoRels(t, S{"D"})

	// relations
	m.schema["C"] = State{Remove: S{"D"}}

	// C deactivates D
	m.Add(S{"C"}, nil)
	assertStates(t, m, S{"C"})

	// dispose
	m.Dispose()
	<-m.WhenDisposed()
}

func TestRemoveRelationSimultaneous(t *testing.T) {
	if os.Getenv(EnvAmTestDbgAddr) == "" {
		t.Parallel()
	}
	// init
	m := NewNoRels(t, S{"D"})

	// logger
	log := ""
	captureLog(t, m, &log)

	// relations
	m.schema["C"] = State{Remove: S{"D"}}

	// test
	r := m.Set(S{"C", "D"}, nil)

	// assert
	assert.Equal(t, Canceled, r)
	assert.Contains(t, log, "[rel:remove] D by C")
	assertStates(t, m, S{"D"})

	// dispose
	m.Dispose()
	<-m.WhenDisposed()
}

func TestRemoveRelationCrossBlocking(t *testing.T) {
	if os.Getenv(EnvAmTestDbgAddr) == "" {
		t.Parallel()
	}
	tests := []struct {
		name string
		fn   func(t *testing.T, m *Machine)
	}{
		{
			"using Set should de-activate the old one",
			func(t *testing.T, m *Machine) {
				// (D:1)[A:0 B:0 C:0]
				m.Set(S{"C"}, nil)
				assertStates(t, m, S{"C"})
			},
		},
		{
			"using Set should work both ways",
			func(t *testing.T, m *Machine) {
				// (D:1)[A:0 B:0 C:0]
				m.Set(S{"C"}, nil)
				assertStates(t, m, S{"C"})
				m.Set(S{"D"}, nil)
				assertStates(t, m, S{"D"})
			},
		},
		{
			"using Add should de-activate the old one",
			func(t *testing.T, m *Machine) {
				// (D:1)[A:0 B:0 C:0]
				m.Add(S{"C"}, nil)
				assertStates(t, m, S{"C"})
			},
		},
		{
			"using Add should work both ways",
			func(t *testing.T, m *Machine) {
				// (D:1)[A:0 B:0 C:0]
				m.Add(S{"C"}, nil)
				assertStates(t, m, S{"C"})
				m.Add(S{"D"}, nil)
				assertStates(t, m, S{"D"})
			},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if os.Getenv(EnvAmTestDbgAddr) == "" {
				t.Parallel()
			}
			m := NewNoRels(t, S{"D"})
			// C and D are cross blocking each other via Remove
			m.schema["C"] = State{Remove: S{"D"}}
			m.schema["D"] = State{Remove: S{"C"}}
			test.fn(t, m)
		})
	}
}

func TestAddRelation(t *testing.T) {
	if os.Getenv(EnvAmTestDbgAddr) == "" {
		t.Parallel()
	}
	m := NewNoRels(t, nil)

	// relations
	m.schema["A"] = State{Remove: S{"D"}}
	m.schema["C"] = State{Add: S{"D"}}

	// test
	m.Set(S{"C"}, nil)

	// assert
	assertStates(t, m, S{"C", "D"}, "state should be activated")
	m.Set(S{"A", "C"}, nil)
	assertStates(t, m, S{"A", "C"}, "state D should be skipped if "+
		"blocked at the same time")

	// dispose
	m.Dispose()
	<-m.WhenDisposed()
}

func TestRequireRelation(t *testing.T) {
	if os.Getenv(EnvAmTestDbgAddr) == "" {
		t.Parallel()
	}
	// init
	m := NewNoRels(t, S{"A"})

	// relations
	m.schema["C"] = State{Require: S{"D"}}

	// test
	m.Set(S{"C", "D"}, nil)

	// assert
	assertStates(t, m, S{"C", "D"})

	// dispose
	m.Dispose()
	<-m.WhenDisposed()
}

func TestRequireRelationWhenRequiredIsntActive(t *testing.T) {
	if os.Getenv(EnvAmTestDbgAddr) == "" {
		t.Parallel()
	}
	m := NewNoRels(t, S{"A"})

	// relations
	m.schema["C"] = State{Require: S{"D"}}

	// logger
	log := ""
	captureLog(t, m, &log)

	// test
	m.Set(S{"C", "A"}, nil)

	// assert
	assertStates(t, m, S{"A"}, "target state shouldnt be activated")
	assert.Contains(t, log, "[reject] C(-D)",
		"log should explain the reason of rejection")

	// dispose
	m.Dispose()
	<-m.WhenDisposed()
}

func TestRemoveMultiImplied(t *testing.T) {
	if os.Getenv(EnvAmTestDbgAddr) == "" {
		t.Parallel()
	}
	m := NewNoRels(t, S{"A", "B", "C"})

	// relations
	m.schema["A"] = State{
		Multi:   true,
		Add:     S{"B"},
		Require: S{"C"},
	}
	m.schema["B"] = State{Require: S{"C"}}

	// remove implied state
	m.Remove1("B", nil)
	assertStates(t, m, S{"A", "C"})

	// dispose
	m.Dispose()
	<-m.WhenDisposed()
}

// TestQueue
type TestQueueHandlers struct{}

func (h *TestQueueHandlers) BEnter(e *Event) bool {
	t := e.Args["t"].(*testing.T)
	res := e.Machine().Add(S{"C"}, nil)
	assert.Equal(t, uint64(4), uint64(res),
		"nested Add:C is the 3rd mutation (counting from 2)")

	return true
}

func TestQueue(t *testing.T) {
	if os.Getenv(EnvAmTestDbgAddr) == "" {
		t.Parallel()
	}
	// init
	m := NewNoRels(t, S{"A"})

	// history
	history := trackTransitions(m)

	// handlers
	_, err := bindHandlerMaps(m, &TestQueueHandlers{})
	assert.NoError(t, err)

	// triggers Add(C) from BEnter
	m.Set(S{"B"}, A{"t": t})

	// assert event counts
	for s, count := range history.Counter {
		if strings.HasPrefix(s, StateAny) {
			// global handlers run for auto transitions
			assert.Equal(t, 2, count)
		} else {
			assert.Equal(t, 1, count)
		}
	}
	assertStates(t, m, S{"C", "B"})

	// dispose
	m.Dispose()
	<-m.WhenDisposed()
}

// TestNegotiationCancel
type TestNegotiationCancelHandlers struct{}

func (h *TestNegotiationCancelHandlers) DEnter(_ *Event) bool {
	return false
}

func TestNegotiationCancel(t *testing.T) {
	if os.Getenv(EnvAmTestDbgAddr) == "" {
		t.Parallel()
	}
	tests := []struct {
		name string
		fn   func(t *testing.T, m *Machine) Result
		log  *regexp.Regexp
	}{
		{
			"using set",
			func(t *testing.T, m *Machine) Result {
				// m = (A)
				// DEnter will cancel the transition
				return m.Set(S{"D"}, nil)
			},
			regexp.MustCompile(`\[cancel] \(D\) by DEnter`),
		},
		{
			"using add",
			func(t *testing.T, m *Machine) Result {
				// m = (A)
				// DEnter will cancel the transition
				return m.Add(S{"D"}, nil)
			},
			regexp.MustCompile(`\[cancel] \(D A\) by DEnter`),
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if os.Getenv(EnvAmTestDbgAddr) == "" {
				t.Parallel()
			}
			// init
			m := NewNoRels(t, S{"A"})

			// bind handlers
			_, err := bindHandlerMaps(m, &TestNegotiationCancelHandlers{})
			assert.NoError(t, err)

			// bind logger
			log := ""
			captureLog(t, m, &log)

			// test
			result := test.fn(t, m)

			// assert
			assert.Equal(t, Canceled, result, "transition should be canceled")
			assertStates(t, m, S{"A"}, "state shouldnt be changed")
			assert.Regexp(t, test.log, log,
				"log should explain the reason of cancelation")

			// dispose
			m.Dispose()
			<-m.WhenDisposed()
		})
	}
}

type TestPartialNegHandlers struct{}

func (h *TestPartialNegHandlers) AEnter(e *Event) S {
	if !e.StateCalled() {
		return e.Accept()
	}

	return e.AcceptWithoutThis()
}

func TestPartialNeg(t *testing.T) {
	if os.Getenv(EnvAmTestDbgAddr) == "" {
		t.Parallel()
	}
	m := NewNoRels(t, nil)
	_, _ = bindHandlerMaps(m, &TestPartialNegHandlers{})
	m.Add(S{"A", "B"}, nil)
	assert.True(t, m.Is1("B"))
	assert.True(t, m.Not1("A"))

	// dispose
	m.Dispose()
	<-m.WhenDisposed()
}

type TestPartialAcceptHandlers struct{}

func (h *TestPartialAcceptHandlers) AEnter(e *Event) S {
	return e.Accept()
}

type TestPartialAcceptWithout1Handlers struct{}

func (h *TestPartialAcceptWithout1Handlers) AEnter(e *Event) S {
	return e.AcceptWithout1("A")
}

type TestPartialAcceptWithoutHandlers struct{}

func (h *TestPartialAcceptWithoutHandlers) AEnter(e *Event) S {
	return e.AcceptWithout(S{"A", "C"})
}

type TestPartialCancelHandlers struct{}

func (h *TestPartialCancelHandlers) AEnter(e *Event) S {
	return e.Cancel()
}

func TestPartialNegMethods(t *testing.T) {
	if os.Getenv(EnvAmTestDbgAddr) == "" {
		t.Parallel()
	}

	t.Run("Accept", func(t *testing.T) {
		t.Parallel()
		m := NewNoRels(t, nil)
		_, err := bindHandlerMaps(m, &TestPartialAcceptHandlers{})
		require.NoError(t, err)

		assert.Equal(t, Executed, m.Add(S{"A", "B"}, nil))
		assert.True(t, m.Is1("A"))
		assert.True(t, m.Is1("B"))

		m.Dispose()
		<-m.WhenDisposed()
	})

	t.Run("AcceptWithout1", func(t *testing.T) {
		t.Parallel()
		m := NewNoRels(t, nil)
		_, err := bindHandlerMaps(m, &TestPartialAcceptWithout1Handlers{})
		require.NoError(t, err)

		assert.Equal(t, Executed, m.Add(S{"A", "B"}, nil))
		assert.True(t, m.Is1("B"))
		assert.True(t, m.Not1("A"))

		m.Dispose()
		<-m.WhenDisposed()
	})

	t.Run("AcceptWithout", func(t *testing.T) {
		t.Parallel()
		m := NewNoRels(t, nil)
		_, err := bindHandlerMaps(m, &TestPartialAcceptWithoutHandlers{})
		require.NoError(t, err)

		assert.Equal(t, Executed, m.Add(S{"A", "B", "C"}, nil))
		assert.True(t, m.Is1("B"))
		assert.True(t, m.Not1("A"))
		assert.True(t, m.Not1("C"))

		m.Dispose()
		<-m.WhenDisposed()
	})

	t.Run("Cancel", func(t *testing.T) {
		t.Parallel()
		m := NewNoRels(t, nil)
		_, err := bindHandlerMaps(m, &TestPartialCancelHandlers{})
		require.NoError(t, err)

		assert.Equal(t, Canceled, m.Add1("A", nil))
		assert.True(t, m.Not1("A"))

		m.Dispose()
		<-m.WhenDisposed()
	})
}

func TestStateImplied(t *testing.T) {
	if os.Getenv(EnvAmTestDbgAddr) == "" {
		t.Parallel()
	}

	m := NewCustomStates(t, Schema{
		"A": {Add: S{"B"}},
		"B": {},
	})

	var calledA, impliedA, calledB, impliedB bool
	_, err := m.HandlersBindMapsPartial(nil,
		map[string]HandlerNegotiationPartial{
			"AEnter": func(e *Event) S {
				calledA, impliedA = e.StateCalled(), e.StateImplied()
				return e.Accept()
			},
			"BEnter": func(e *Event) S {
				calledB, impliedB = e.StateCalled(), e.StateImplied()
				return e.Accept()
			},
		}, nil)
	require.NoError(t, err)

	assert.Equal(t, Executed, m.Add1("A", nil))
	assertStates(t, m, S{"A", "B"})
	assert.True(t, calledA, "A should be called")
	assert.False(t, impliedA, "A should not be implied")
	assert.False(t, calledB, "B should not be called")
	assert.True(t, impliedB, "B should be implied")

	m.Dispose()
	<-m.WhenDisposed()
}

func TestPartialImplied(t *testing.T) {
	if os.Getenv(EnvAmTestDbgAddr) == "" {
		t.Parallel()
	}

	t.Run("Self", func(t *testing.T) {
		t.Parallel()
		m := NewCustomStates(t, Schema{
			"A": {Add: S{"B"}},
			"B": {},
		})
		_, err := m.HandlersBindMapsPartial(nil,
			map[string]HandlerNegotiationPartial{
				"BEnter": func(e *Event) S {
					if e.StateImplied() {
						return e.AcceptWithoutThis()
					}
					return e.Accept()
				},
			}, nil)
		require.NoError(t, err)

		assert.Equal(t, Executed, m.Add1("A", nil))
		assertStates(t, m, S{"A"})

		m.Dispose()
		<-m.WhenDisposed()
	})

	t.Run("CalledRejectsImplied", func(t *testing.T) {
		t.Parallel()
		m := NewCustomStates(t, Schema{
			"A": {Add: S{"B"}},
			"B": {},
		})
		_, err := m.HandlersBindMapsPartial(nil,
			map[string]HandlerNegotiationPartial{
				"AEnter": func(e *Event) S {
					if e.StateImplied() {
						return e.Accept()
					}
					return e.AcceptWithout1("B")
				},
			}, nil)
		require.NoError(t, err)

		assert.Equal(t, Executed, m.Add1("A", nil))
		assertStates(t, m, S{"A"})

		m.Dispose()
		<-m.WhenDisposed()
	})

	t.Run("Transitive", func(t *testing.T) {
		t.Parallel()
		m := NewCustomStates(t, Schema{
			"A": {Add: S{"B"}},
			"B": {Add: S{"C"}},
			"C": {},
		})
		_, err := m.HandlersBindMapsPartial(nil,
			map[string]HandlerNegotiationPartial{
				"BEnter": func(e *Event) S {
					if e.StateImplied() {
						return e.AcceptWithoutThis()
					}
					return e.Accept()
				},
			}, nil)
		require.NoError(t, err)

		assert.Equal(t, Executed, m.Add1("A", nil))
		assertStates(t, m, S{"A"})

		m.Dispose()
		<-m.WhenDisposed()
	})

	t.Run("ImpliedRejectsImplied", func(t *testing.T) {
		t.Parallel()
		m := NewCustomStates(t, Schema{
			"A": {Add: S{"B", "C"}},
			"B": {},
			"C": {},
		})
		_, err := m.HandlersBindMapsPartial(nil,
			map[string]HandlerNegotiationPartial{
				"BEnter": func(e *Event) S {
					if e.StateImplied() {
						return e.AcceptWithout1("C")
					}
					return e.Accept()
				},
			}, nil)
		require.NoError(t, err)

		assert.Equal(t, Executed, m.Add1("A", nil))
		assertStates(t, m, S{"A", "B"})

		m.Dispose()
		<-m.WhenDisposed()
	})

	t.Run("Combined", func(t *testing.T) {
		t.Parallel()
		m := NewCustomStates(t, Schema{
			"A": {Add: S{"B"}},
			"B": {},
			"C": {},
		})
		_, err := m.HandlersBindMapsPartial(nil,
			map[string]HandlerNegotiationPartial{
				"AEnter": func(e *Event) S {
					if e.StateImplied() {
						return e.Accept()
					}
					return e.AcceptWithout(S{"B", "C"})
				},
			}, nil)
		require.NoError(t, err)

		assert.Equal(t, Executed, m.Add(S{"A", "C"}, nil))
		assertStates(t, m, S{"A"})

		m.Dispose()
		<-m.WhenDisposed()
	})

	t.Run("Idempotent", func(t *testing.T) {
		t.Parallel()
		m := NewCustomStates(t, Schema{
			"A": {Add: S{"B"}},
			"B": {},
		})
		var calls atomic.Int32
		_, err := m.HandlersBindMapsPartial(nil,
			map[string]HandlerNegotiationPartial{
				"AEnter": func(e *Event) S {
					calls.Add(1)
					if e.StateImplied() {
						return e.Accept()
					}
					return e.AcceptWithout1("B")
				},
			}, nil)
		require.NoError(t, err)

		assert.Equal(t, Executed, m.Add1("A", nil))
		assertStates(t, m, S{"A"})
		assert.GreaterOrEqual(t, calls.Load(), int32(2))
		assert.Less(t, calls.Load(), int32(5), "should not loop until the limit")

		m.Dispose()
		<-m.WhenDisposed()
	})

	t.Run("BoolCancel", func(t *testing.T) {
		t.Parallel()
		m := NewCustomStates(t, Schema{
			"A": {Add: S{"B"}},
			"B": {},
		})
		_, err := m.HandlersBindMaps(
			map[string]HandlerNegotiation{
				"BEnter": func(e *Event) bool { return false },
			}, nil)
		require.NoError(t, err)

		assert.Equal(t, Canceled, m.Add1("A", nil))
		assert.True(t, m.Not1("A"))
		assert.True(t, m.Not1("B"))

		m.Dispose()
		<-m.WhenDisposed()
	})

	t.Run("ImpliedByActive", func(t *testing.T) {
		t.Parallel()
		m := NewCustomStates(t, Schema{
			"X": {Multi: true, Add: S{"B"}},
			"B": {},
			"C": {},
		})
		var reject atomic.Bool
		_, err := m.HandlersBindMapsPartial(nil,
			map[string]HandlerNegotiationPartial{
				"BEnter": func(e *Event) S {
					if e.StateImplied() && reject.Load() {
						return e.AcceptWithoutThis()
					}
					return e.Accept()
				},
			}, nil)
		require.NoError(t, err)

		// X implies B, but B gets rejected
		reject.Store(true)
		assert.Equal(t, Executed, m.Set(S{"X"}, nil))
		assertStates(t, m, S{"X"})

		// B is implied again by the now active X and accepts
		reject.Store(false)
		assert.Equal(t, Executed, m.Add1("C", nil))
		assertStates(t, m, S{"X", "B", "C"})

		m.Dispose()
		<-m.WhenDisposed()
	})
}

func TestAutoStates(t *testing.T) {
	if os.Getenv(EnvAmTestDbgAddr) == "" {
		t.Parallel()
	}

	// init
	m := NewNoRels(t, nil)

	// relations
	m.schema["B"] = State{
		Auto:    true,
		Require: S{"A"},
	}

	// bind logger
	log := ""
	captureLog(t, m, &log)

	// test
	result := m.Add(S{"A"}, nil)

	// assert
	assert.Equal(t, Executed, result, "transition should be executed")
	assertStates(t, m, S{"A", "B"}, "dependant auto state should be set")
	assert.Contains(t, log, "[auto] B", "log should mention the auto state")
}

func TestAutoStatesHeartbeat(t *testing.T) {
	// TODO assert no auto tx for Heartbeat, Healthcheck
	t.Skip("TODO")
}

func TestPartialAutoStates(t *testing.T) {
	if os.Getenv(EnvAmTestDbgAddr) == "" {
		t.Parallel()
	}

	// init
	m := NewNoRels(t, nil)

	// relations
	m.schema["A"] = State{
		Auto: true,
	}
	m.schema["B"] = State{
		Auto:    true,
		After:   S{"A"},
		Require: S{"C"},
	}

	// bind logger
	log := ""
	captureLog(t, m, &log)

	// test
	result := m.Add(S{"D"}, nil)

	// assert
	assert.Equal(t, Executed, result, "transition should be executed")
	assertStates(t, m, S{"A", "D"}, "dependant auto state should be set")
	assert.Contains(t, log, "[auto_] +A",
		"log should mention the auto state")
}

func TestPartialAutoStatesByStateState(t *testing.T) {
	if os.Getenv(EnvAmTestDbgAddr) == "" {
		t.Parallel()
	}
	timeout := 200 * time.Millisecond
	if os.Getenv(EnvAmDebug) != "" {
		timeout = 20 * time.Minute
	}

	// init
	m := NewCustomStates(t, Schema{
		"A": {Auto: true},
		"B": {Auto: true},
		"C": {},
	})

	// CB cancels
	_, _ = m.HandlersBindMaps(
		map[string]HandlerNegotiation{
			"CB": func(e *Event) bool { return false },
		},
		map[string]HandlerFinal{
			"BState": func(e *Event) { t.Log("BState should not be called") },
		},
	)

	// trigger mut
	go m.Add1("C", nil)
	select {
	case <-m.When(S{"C"}, nil):
	case <-time.After(timeout):
	}
	// wait for auto
	select {
	case <-m.WhenQueueEnds():
	case <-time.After(timeout):
	}

	assertStates(t, m, S{"C", "A"}, "only C and A auto state should be active")
}

func TestPartialAutoStatesByEnter(t *testing.T) {
	if os.Getenv(EnvAmTestDbgAddr) == "" {
		t.Parallel()
	}

	// init
	m := NewCustomStates(t, Schema{
		"A": {Auto: true},
		"B": {
			Auto: true,
			Add:  S{"D"},
		},
		"C": {},
		"D": {},
	})

	// BEnter cancels
	_, _ = m.HandlersBindMaps(
		map[string]HandlerNegotiation{
			"BEnter": func(e *Event) bool { return false },
		},
		map[string]HandlerFinal{
			"BState": func(e *Event) { t.Log("BState should not be called") },
		},
	)

	// trigger mut
	go m.Add1("C", nil)
	select {
	case <-m.When(S{"C"}, nil):
	case <-time.After(200 * time.Millisecond):
	}
	// wait for auto
	select {
	case <-m.WhenQueueEnds():
	case <-time.After(200 * time.Millisecond):
	}

	assertStates(t, m, S{"C", "A"}, "only A auto state should be active")
}

func TestPartialAutoStatesBySelfHandler(t *testing.T) {
	if os.Getenv(EnvAmTestDbgAddr) == "" {
		t.Parallel()
	}

	// enableDebugging()

	// init
	m := NewCustomStates(t, Schema{
		"A": {Auto: true},
		"B": {Auto: true},
		"C": {},
	})

	// CB cancels
	_, _ = m.HandlersBindMaps(
		map[string]HandlerNegotiation{
			// C rejects the 2nd auto tx
			"CC": func(e *Event) bool { return false },
		},
		map[string]HandlerFinal{
			"BState": func(e *Event) {
				t.Log("BState should not be called")
			},
		},
	)

	// trigger mut
	go m.Add1("C", nil)
	select {
	case <-m.When(S{"C"}, nil):
	case <-time.After(200 * time.Millisecond):
	}
	// wait for auto
	select {
	case <-m.WhenQueueEnds():
	case <-time.After(200 * time.Millisecond):
	}

	assertStates(t, m, S{"C"}, "only C, auto cancelled by CC")
}

// TestNegotiationRemove
type TestNegotiationRemoveHandlers struct{}

func (h *TestNegotiationRemoveHandlers) AExit(_ *Event) bool {
	return false
}

func TestNegotiationRemove(t *testing.T) {
	if os.Getenv(EnvAmTestDbgAddr) == "" {
		t.Parallel()
	}
	// init
	m := NewNoRels(t, S{"A"})

	// bind handlers
	_, err := bindHandlerMaps(m, &TestNegotiationRemoveHandlers{})
	assert.NoError(t, err)

	// bind logger
	log := ""
	captureLog(t, m, &log)

	// test
	// AExit will cancel the transition
	result := m.Remove(S{"A"}, nil)

	// assert
	assert.Equal(t, Canceled, result, "transition should be canceled")
	assertStates(t, m, S{"A"}, "state shouldnt be changed")
	assert.Regexp(t, `\[cancel] \(\) by AExit`, log,
		"log should explain the reason of cancelation")

	// dispose
	m.Dispose()
	<-m.WhenDisposed()
}

// TestHandlerStateInfo
type TestHandlerStateInfoHandlers struct {
	t *testing.T
}

func (h *TestHandlerStateInfoHandlers) DEnter(e *Event) bool {
	idxD := e.Machine().Index1("D")
	tx := e.Transition()
	t := h.t

	assert.ElementsMatch(t, S{"A"}, e.Machine().ActiveStates(nil),
		"provide the previous states of the transition")
	assert.ElementsMatch(t, S{"D"}, tx.TargetStates(),
		"provide the target states of the transition")
	assert.True(t, e.Mutation().IsCalled(idxD),
		"provide the called states of the transition")
	txStrExp := "tx#" + e.TransitionId + "\n[set] D\n- called **D**\n" +
		"- activate **D**\n- deactivate **A**\n- handler **AExit**"
	txStr := tx.String()
	assert.Equal(t, txStrExp, txStr,
		"provide a string version of the transition")

	return true
}

func (h *TestHandlerStateInfoHandlers) DState(e *Event) {
	tx := e.Transition()
	t := h.t
	added, removed := tx.TimeIndexDiff()
	called := tx.TimeIndexCalled()

	// assert time indexes
	assert.True(t, added.Is1("D"))
	assert.True(t, added.Not1("C"))
	assert.True(t, removed.Not1("C"))
	assert.True(t, called.Is1("D"))
	assert.True(t, called.Not1("C"))
}

func TestHandlerStateInfo(t *testing.T) {
	if os.Getenv("AM_TEST_RUNNER") != "" {
		t.Skip("debug only")
		return
	}

	if os.Getenv(EnvAmTestDbgAddr) == "" {
		t.Parallel()
	}
	// init
	m := NewNoRels(t, S{"A"})
	err := m.VerifyStates(S{"A", "B", "C", "D", "Exception"})
	if err != nil {
		assert.NoError(t, err)
	}
	m.SemLogger().EnableSteps(true)

	// bind history
	events := []string{"DEnter"}
	history := trackTransitions(m)

	// bind handlers
	_, err = bindHandlerMaps(m, &TestHandlerStateInfoHandlers{
		t: t,
	})
	assert.NoError(t, err)

	// test
	// DEnter will assert
	m.Set(S{"D"}, nil)

	// assert
	assertOrder(t, history, events)
	assert.Equal(t, 1, history.Counter["DEnter"])

	// dispose
	m.Dispose()
	<-m.WhenDisposed()
}

func TestGetters(t *testing.T) {
	if os.Getenv(EnvAmTestDbgAddr) == "" {
		t.Parallel()
	}
	// init
	m := NewNoRels(t, S{"A"})
	mapper := NewLogArgsMapper(5, []string{"arg", "arg2"})
	m.SemLogger().SetArgsMapper(mapper)
	m.SemLogger().SetLevel(LogEverything)

	// assert
	assert.Equal(t, LogEverything, m.SemLogger().Level())
	assert.Equal(t, 0, len(m.Queue()))

	// dispose
	m.Dispose()
	<-m.WhenDisposed()
}

func TestSwitch(t *testing.T) {
	if os.Getenv(EnvAmTestDbgAddr) == "" {
		t.Parallel()
	}
	// init
	m := NewNoRels(t, S{"A"})

	caseA := false
	switch m.Switch(S{"A", "B"}) {
	case "A":
		caseA = true
	case "B":
	}
	assert.Equal(t, true, caseA)

	caseDef := false
	switch m.Switch(S{"C", "B"}) {
	case "B":
	default:
		caseDef = true
	}
	assert.Equal(t, true, caseDef)

	// dispose
	m.Dispose()
	<-m.WhenDisposed()
}

func TestDispose(t *testing.T) {
	if os.Getenv(EnvAmTestDbgAddr) == "" {
		t.Parallel()
	}

	// init
	m := NewNoRels(t, S{"A"})
	ran := false
	m.OnDispose(func(id string, ctx context.Context) {
		ran = true
	})

	// test
	m.Dispose()
	<-m.WhenDisposed()
	time.Sleep(10 * time.Millisecond)
	assert.Equal(t, true, ran)
}

func TestDisposeForce(t *testing.T) {
	if os.Getenv(EnvAmTestDbgAddr) == "" {
		t.Parallel()
	}

	// init
	m := NewNoRels(t, S{"A"})
	ran := false
	m.OnDispose(func(id string, ctx context.Context) {
		ran = true
	})

	// test
	m.DisposeForce()
	assert.Equal(t, true, ran)

	// dispose
	m.Dispose()
	<-m.WhenDisposed()
}

func TestLogArgs(t *testing.T) {
	if os.Getenv(EnvAmTestDbgAddr) == "" {
		t.Parallel()
	}

	// init
	m := NewNoRels(t, S{"A"})
	mapper := NewLogArgsMapper(5, []string{"arg", "arg2"})
	m.SemLogger().SetArgsMapper(mapper)

	// bind logger
	log := ""
	captureLog(t, m, &log)

	// run test
	args := A{"arg": "foofoofoo"}
	m.Add1("D", args)

	// assert
	assert.Contains(t, log, "(arg=fo...)", "Arg should be in the log")

	// dispose
	m.Dispose()
	<-m.WhenDisposed()
}

// TestHandlerArgs
type TestHandlerArgsHandlers struct{}

func (h *TestHandlerArgsHandlers) BEnter(e *Event) {
	t := e.Args["t"].(*testing.T)
	foo := e.Args["foo"].(string)
	assert.Equal(t, "bar", foo)
}

func (h *TestHandlerArgsHandlers) AExit(e *Event) {
	t := e.Args["t"].(*testing.T)
	foo := e.Args["foo"].(string)
	assert.Equal(t, "bar", foo)
}

func (h *TestHandlerArgsHandlers) CState(e *Event) {
	t := e.Args["t"].(*testing.T)
	foo := e.Args["foo"].(string)
	assert.Equal(t, "bar", foo)
}

func TestHandlerArgs(t *testing.T) {
	if os.Getenv(EnvAmTestDbgAddr) == "" {
		t.Parallel()
	}
	// init
	m := NewNoRels(t, S{"A"})

	// bind history
	history := trackTransitions(m)

	// bind handlers
	_, err := bindHandlerMaps(m, &TestHandlerArgsHandlers{})
	assert.NoError(t, err)

	// test
	// handlers will assert
	m.Add(S{"B"}, A{"t": t, "foo": "bar"})
	m.Remove(S{"A"}, A{"t": t, "foo": "bar"})
	m.Set(S{"C"}, A{"t": t, "foo": "bar"})

	// assert
	assertEventCountsMin(t, history, 1)

	// dispose
	m.Dispose()
	<-m.WhenDisposed()
}

// TestEvMutations
type TestEvH struct{}

func (h *TestEvH) AState(e *Event) {
	e.Machine().EvAdd1(e, "B", e.Args)
	e.Machine().EvRemove1(e, "A", nil)
}

func (h *TestEvH) BState(e *Event) {
	t := e.Args["t"].(*testing.T)
	assert.Equal(t, e.MachineId, e.Mutation().Source.MachId)
}

func TestEvMutations(t *testing.T) {
	if os.Getenv(EnvAmTestDbgAddr) == "" {
		t.Parallel()
	}
	// init
	m := NewNoRels(t, nil)

	// bind history
	history := trackTransitions(m)

	// bind handlers
	_, err := bindHandlerMaps(m, &TestEvH{})
	assert.NoError(t, err)

	// test
	// handlers will assert
	m.Add1("A", A{"t": t})
	// m.When1("B", nil)

	// assert
	assertEventCountsMin(t, history, 1)

	// dispose
	m.Dispose()
	<-m.WhenDisposed()
}

func TestEval(t *testing.T) {
	// init

	m := NewNoRels(t, nil)
	m.detectEval = true

	// test
	a := 0
	m.Eval(t.Name(), func() {
		a = 1
	}, nil)

	// assert
	assert.Equal(t, 1, a)

	// TOOD test timeout, mach ctx, eval ctx

	// dispose
	m.Dispose()
	<-m.WhenDisposed()
}

func TestEvalNested(t *testing.T) {
	// init

	m := NewNoRels(t, nil)
	m.detectEval = true
	m.EvalTimeout = time.Millisecond

	// test
	a := 0
	nested := false
	ok := m.Eval(t.Name(), func() {
		a++
		nested = m.Eval(t.Name()+"Nested", func() {
			a++
		}, nil)
	}, nil)

	// assert
	assert.True(t, ok, "outer eval should be true")
	assert.False(t, nested, "nested eval should be false")
	assert.Equal(t, 1, a)
	// nested evals are OK to timeout
	assert.False(t, m.IsErr())

	// TOOD test timeout, mach ctx, eval ctx

	// dispose
	m.Dispose()
	<-m.WhenDisposed()
}

func TestEvalNestedHandlers(t *testing.T) {
	if isTinyGo {
		t.Skip("goroutine IDs are not available in tinygo")
	}
	// init

	a := 0
	direct := false
	forked := false
	done := make(chan struct{})
	m := NewNoRels(t, nil)
	m.detectEval = true
	m.EvalTimeout = time.Millisecond
	_, _ = m.HandlersBindMaps(
		nil,
		map[string]HandlerFinal{
			"AState": func(e *Event) {
				direct = m.Eval(t.Name(), func() {
					a++
				}, nil)
				m.Fork(context.Background(), e, func() {
					forked = m.Eval(t.Name(), func() {
						a++
					}, nil)
					close(done)
				})
			},
		},
	)

	m.Add1("A", nil)
	<-done

	// assert
	assert.False(t, direct, "direct eval should be false")
	assert.True(t, forked, "forked eval should be true")
	assert.Equal(t, 1, a)
	assert.True(t, m.IsErr())

	// TOOD test timeout, mach ctx, eval ctx

	// dispose
	m.Dispose()
	<-m.WhenDisposed()
}

func TestBreakpoints(t *testing.T) {
	if os.Getenv(EnvAmTestDbgAddr) == "" {
		t.Parallel()
	}
	// init
	m := NewNoRels(t, nil)

	// test
	m.LogStackTrace = true
	m.AddBreakpoint(S{"A"}, S{"B"}, false)
	m.Add1("A", nil)

	// dispose
	m.Dispose()
	<-m.WhenDisposed()
}

func TestHandlerStateState(t *testing.T) {
	if os.Getenv(EnvAmTestDbgAddr) == "" {
		t.Parallel()
	}

	// spies
	ab := false
	ba := false

	// init
	m := NewNoRels(t, S{"A"})
	_, _ = m.HandlersBindMaps(
		map[string]HandlerNegotiation{
			"AB": func(e *Event) bool {
				ab = true
				return true
			},
			"BA": func(e *Event) bool {
				ba = true
				return true
			},
		},
		nil,
	)

	// test
	m.Add1("B", nil)

	// assert
	assert.True(t, ab)
	assert.False(t, ba)

	// dispose
	m.Dispose()
	<-m.WhenDisposed()
}

func TestHandlerNegotiationStateState(t *testing.T) {
	if os.Getenv(EnvAmTestDbgAddr) == "" {
		t.Parallel()
	}

	// init
	m := NewNoRels(t, S{"A"})
	_, _ = m.HandlersBindMaps(
		map[string]HandlerNegotiation{
			"AB": func(e *Event) bool {
				return false
			},
			"BA": func(e *Event) bool {
				return true
			},
		},
		nil,
	)

	// test
	res := m.Add1("B", nil)

	// assert
	assert.Equal(t, Canceled, res)

	// dispose
	m.Dispose()
	<-m.WhenDisposed()
}

func TestAnonHandlers(t *testing.T) {
	if os.Getenv(EnvAmTestDbgAddr) == "" {
		t.Parallel()
	}
	// init
	m := NewNoRels(t, S{"A"})
	ok := false

	// bind handlers
	_, err := m.HandlersBindMaps(
		map[string]HandlerNegotiation{
			"AExit": func(e *Event) bool {
				return true
			},
		},
		map[string]HandlerFinal{
			"AEnd": func(e *Event) {
				ok = true
			},
		},
	)
	assert.NoError(t, err)

	// test
	m.Remove(S{"A"}, nil)

	// assert
	assert.True(t, m.Not1("A"))
	assert.True(t, ok)

	// dispose
	m.Dispose()
	<-m.WhenDisposed()
}

// TestSelfHandlersCancellable
type TestSelfHandlersCancellableHandlers struct{}

func (h *TestSelfHandlersCancellableHandlers) AA(e *Event) bool {
	AACounter := e.Args["AACounter"].(*int)
	*AACounter++
	return false
}

func TestSelfHandlersCancellable(t *testing.T) {
	if os.Getenv(EnvAmTestDbgAddr) == "" {
		t.Parallel()
	}
	// init
	m := NewNoRels(t, S{"A"})

	// bind history
	history := trackTransitions(m)

	// bind handlers
	_, err := bindHandlerMaps(m, &TestSelfHandlersCancellableHandlers{})
	assert.NoError(t, err)

	// test
	// handlers will assert
	AACounter := 0
	m.Set(S{"A", "B"}, A{"AACounter": &AACounter})

	// assert
	counter := history.Counter
	assert.Equal(t, 1, AACounter, "AA call count")
	assert.Equal(t, 1, counter["AA"], "History handler called")
	assert.Equal(t, 0, counter["AnyB"], "History handler NOT called")

	// dispose
	m.Dispose()
	<-m.WhenDisposed()
}

func TestSelfHandlersOrder(t *testing.T) {
	if os.Getenv(EnvAmTestDbgAddr) == "" {
		t.Parallel()
	}
	// init
	m := NewNoRels(t, S{"A"})

	// bind history
	events := []string{"BEnter", "AA", "AB", "AnyEnter", "BState", "AnyState"}
	history := trackTransitions(m)

	// test
	m.Set(S{"A", "B"}, nil)

	// wait for history to drain the channel
	time.Sleep(10 * time.Millisecond)

	// assert
	assertOrder(t, history, events)
	assert.Equal(t, events, history.Order)

	// dispose
	m.Dispose()
	<-m.WhenDisposed()
}

func TestDoubleHandlers(t *testing.T) {
	if os.Getenv(EnvAmTestDbgAddr) == "" {
		t.Parallel()
	}
	// TODO bind 2 handlers and check for dups
	t.Skip("TODO")
}

func TestSelfHandlersForAllNoChangeStates(t *testing.T) {
	if os.Getenv(EnvAmTestDbgAddr) == "" {
		t.Parallel()
	}
	// init
	m := NewNoRels(t, S{"A"})

	// bind history
	history := trackTransitions(m)

	// test
	m.Add(S{"B"}, nil)
	m.Add(S{"A"}, nil)

	// wait for history to drain the channel
	time.Sleep(10 * time.Millisecond)

	// assert
	counter := history.Counter
	assert.Equal(t, 2, counter["AA"], "AA call count")
	assert.Equal(t, 1, counter["BB"], "BB call count")

	// dispose
	m.Dispose()
	<-m.WhenDisposed()
}

func TestRegressionRemoveCrossBlockedByImplied(t *testing.T) {
	if os.Getenv(EnvAmTestDbgAddr) == "" {
		t.Parallel()
	}
	// init
	m := NewCustomStates(t, Schema{
		"A": {Remove: S{"B"}},
		"B": {Remove: S{"A"}},
		"Z": {Add: S{"B"}},
	})

	// test
	m.Set(S{"Z"}, nil)

	// assert
	assertStates(t, m, S{"Z", "B"})

	// dispose
	m.Dispose()
	<-m.WhenDisposed()
}

func TestRegressionImpliedBlockByBeingRemoved(t *testing.T) {
	if os.Getenv(EnvAmTestDbgAddr) == "" {
		t.Parallel()
	}
	// init
	m := NewCustomStates(t, Schema{
		"Wet":   {Require: S{"Water"}},
		"Dry":   {Remove: S{"Wet"}},
		"Water": {Add: S{"Wet"}, Remove: S{"Dry"}},
	})

	// test
	m.Set(S{"Dry"}, nil)
	m.Set(S{"Water"}, nil)

	// assert
	assertStates(t, m, S{"Water", "Wet"})

	// dispose
	m.Dispose()
	<-m.WhenDisposed()
}

// TestWhen
type TestWhenHandlers struct{}

func (h *TestWhenHandlers) AState(e *Event) {
	go func() {
		time.Sleep(10 * time.Millisecond)
		e.Machine().Add(S{"B"}, nil)
		time.Sleep(10 * time.Millisecond)
		e.Machine().Add(S{"C"}, nil)
	}()
}

func TestWhen(t *testing.T) {
	if os.Getenv(EnvAmTestDbgAddr) == "" {
		t.Parallel()
	}
	// init
	m := NewNoRels(t, nil)

	// bind handlers
	_, err := bindHandlerMaps(m, &TestWhenHandlers{})
	assert.NoError(t, err)

	// test
	m.Set(S{"A"}, nil)
	<-m.When(S{"B", "C"}, nil)

	// assert
	assertStates(t, m, S{"A", "B", "C"})

	// dispose
	m.Dispose()
	<-m.WhenDisposed()
}

func TestWhen2(t *testing.T) {
	if os.Getenv(EnvAmTestDbgAddr) == "" {
		t.Parallel()
	}
	// init
	m := NewNoRels(t, nil)

	// test

	ready1 := make(chan struct{})
	pass1 := make(chan struct{})
	go func() {
		close(ready1)
		<-m.When(S{"A", "B"}, nil)
		close(pass1)
	}()

	ready2 := make(chan struct{})
	pass2 := make(chan struct{})
	go func() {
		close(ready2)
		<-m.When(S{"A", "B"}, nil)
		close(pass2)
	}()

	<-ready1
	<-ready2

	m.Add(S{"A", "B"}, nil)

	<-pass1
	<-pass2

	m.Dispose()
	<-m.WhenDisposed()
}

func TestWhenActive(t *testing.T) {
	if os.Getenv(EnvAmTestDbgAddr) == "" {
		t.Parallel()
	}
	// init
	m := NewNoRels(t, S{"A"})

	// test
	<-m.When(S{"A"}, nil)

	// assert
	assertStates(t, m, S{"A"})

	// dispose
	m.Dispose()
	<-m.WhenDisposed()
}

func TestWhenDups(t *testing.T) {
	if os.Getenv(EnvAmTestDbgAddr) == "" {
		t.Parallel()
	}
	// init
	m := NewNoRels(t, nil)

	// test
	_ = m.When(S{"A"}, nil)
	_ = m.When(S{"A", "B"}, nil)
	_ = m.When(S{"A", "C"}, nil)

	m.Set(S{"A"}, nil)

	// dispose
	m.Dispose()
	<-m.WhenDisposed()
}

// TestWhenNot
type TestWhenNotHandlers struct{}

func (h *TestWhenNotHandlers) AState(e *Event) {
	go func() {
		time.Sleep(10 * time.Millisecond)
		e.Machine().Remove1("B", nil)
		time.Sleep(10 * time.Millisecond)
		e.Machine().Remove1("C", nil)
	}()
}

func TestWhenNot(t *testing.T) {
	if os.Getenv(EnvAmTestDbgAddr) == "" {
		t.Parallel()
	}
	// init
	m := NewNoRels(t, S{"B", "C"})

	// bind handlers
	_, err := bindHandlerMaps(m, &TestWhenNotHandlers{})
	assert.NoError(t, err)

	// test
	m.Add(S{"A"}, nil)
	<-m.WhenNot(S{"B", "C"}, nil)
	<-m.WhenNot1("B", nil)

	// assert
	assertStates(t, m, S{"A"})
	assertNoException(t, m)

	// dispose
	m.Dispose()
	<-m.WhenDisposed()
}

func TestWhenNot2(t *testing.T) {
	if os.Getenv(EnvAmTestDbgAddr) == "" {
		t.Parallel()
	}
	// init
	m := NewNoRels(t, S{"A", "B"})

	// test

	ready1 := make(chan struct{})
	pass1 := make(chan struct{})
	go func() {
		close(ready1)
		<-m.WhenNot(S{"A", "B"}, nil)
		close(pass1)
	}()

	ready2 := make(chan struct{})
	pass2 := make(chan struct{})
	go func() {
		close(ready2)
		<-m.WhenNot(S{"A", "B"}, nil)
		close(pass2)
	}()

	<-ready1
	<-ready2

	m.Remove(S{"A", "B"}, nil)

	<-pass1
	<-pass2

	// dispose
	m.Dispose()
	<-m.WhenDisposed()
}

func TestWhenNotActive(t *testing.T) {
	if os.Getenv(EnvAmTestDbgAddr) == "" {
		t.Parallel()
	}
	// init
	m := NewNoRels(t, S{"A"})

	// test
	<-m.WhenNot(S{"B"}, nil)

	// assert
	assertStates(t, m, S{"A"})

	// dispose
	m.Dispose()
	<-m.WhenDisposed()
}

// TestPartialNegotiationPanic
type TestPartialNegotiationPanicHandlers struct {
	*ExceptionHandler
}

func (h *TestPartialNegotiationPanicHandlers) BEnter(_ *Event) {
	panic("BEnter panic")
}

func TestPartialNegotiationPanic(t *testing.T) {
	if os.Getenv(EnvAmTestDbgAddr) == "" {
		t.Parallel()
	}
	// init
	m := NewNoRels(t, S{"A"})

	// logger
	log := ""
	captureLog(t, m, &log)

	// bind handlers
	_, err := bindHandlerMaps(m, &TestPartialNegotiationPanicHandlers{})
	assert.NoError(t, err)

	// test
	assert.Equal(t, Canceled, m.Add(S{"B"}, nil))
	// assert
	assertStates(t, m, S{"A", "Exception"})
	assert.Regexp(t, `\[cancel] \(B A\) by recover`, log,
		"log contains the target states and handler")

	// dispose
	m.Dispose()
	<-m.WhenDisposed()
}

// TestPartialFinalPanic
type TestPartialFinalPanicHandlers struct {
	*ExceptionHandler
}

func (h *TestPartialFinalPanicHandlers) BState(_ *Event) {
	panic("BState panic")
}

func TestPartialFinalPanic(t *testing.T) {
	if os.Getenv(EnvAmTestDbgAddr) == "" {
		t.Parallel()
	}
	// init
	m := NewNoRels(t, nil)

	// logger
	log := ""
	captureLog(t, m, &log)

	// bind handlers
	_, err := bindHandlerMaps(m, &TestPartialFinalPanicHandlers{})
	assert.NoError(t, err)

	// test
	m.Add(S{"A", "B", "C"}, nil)

	// assert
	assertStates(t, m, S{"A", "Exception"})
	assert.Contains(t, log, "[error:add] A B C (BState",
		"log contains the target states and handler")
	if !isTinyGo {
		assert.Contains(t, log,
			"pkg/machine.(*TestPartialFinalPanicHandlers)",
			"log contains the stack trace")
	}
	assert.Regexp(t, `\[cancel] \(A B C\) by recover`, log,
		"log contains the target states and handler")

	// dispose
	m.Dispose()
	<-m.WhenDisposed()
}

// TestStateCtx
type TestStateCtxHandlers struct {
	*ExceptionHandler
	callbackCh chan struct{}
}

func (h *TestStateCtxHandlers) AState(e *Event) {
	mach := e.Machine()
	t := e.Args["t"].(*testing.T)
	stepCh := e.Args["stepCh"].(chan bool)
	stateCtx := mach.NewStateCtx("A")

	h.callbackCh = make(chan struct{})
	go func() {
		<-stepCh
		assertStates(t, mach, S{})
		assert.Error(t, stateCtx.Err(), "state context should be canceled")
		close(h.callbackCh)
	}()

	assert.Equal(t, "A", e.Transition().latestHandlerToState)
}

func TestStateCtx(t *testing.T) {
	if os.Getenv(EnvAmTestDbgAddr) == "" {
		t.Parallel()
	}
	// init
	m := NewNoRels(t, nil)

	// bind handlers
	handlers := &TestStateCtxHandlers{}
	_, err := bindHandlerMaps(m, handlers)
	assert.NoError(t, err)

	// test
	// BState will assert
	stepCh := make(chan bool)
	m.Add(S{"A"}, A{
		"t":      t,
		"stepCh": stepCh,
	})
	m.Remove(S{"A"}, nil)
	stepCh <- true
	<-handlers.callbackCh

	// assert
	assertStates(t, m, S{})

	// dispose
	m.Dispose()
	<-m.WhenDisposed()
}

func TestStateCtxBasic(t *testing.T) {
	if os.Getenv(EnvAmTestDbgAddr) == "" {
		t.Parallel()
	}
	// init
	m := NewNoRels(t, nil)

	// test
	m.Add1("A", nil)
	ctx1 := m.NewStateCtx("A")
	assert.Nil(t, ctx1.Err())
	m.Remove1("A", nil)
	assert.Error(t, ctx1.Err())

	// test inactive ctx
	ctx2 := m.NewStateCtx("B")
	assert.Nil(t, ctx2.Err())
	m.Add1("B", nil)
	assert.Error(t, ctx2.Err())

	// dispose
	m.Dispose()
	<-m.WhenDisposed()
}

// TestQueueCheckable
type TestQueueCheckableHandlers struct {
	*ExceptionHandler
	assertsCount int16
}

func (h *TestQueueCheckableHandlers) AState(e *Event) {
	t := e.Args["t"].(*testing.T)
	m := e.Machine()
	m.Add(S{"B"}, nil)
	m.Add(S{"C"}, nil)
	m.Add(S{"D"}, nil)
	assert.Len(t, m.queue, 3, "queue should have 3 mutations scheduled")
	h.assertsCount++

	found, idx, _ := m.IsQueued(MutationAdd, S{"C"}, false, false, 0, false,
		PositionAny)
	assert.Equal(t, uint16(1), idx, "C should be queued")
	assert.True(t, found, "C should be queued")
	assert.True(t, m.WillBe1("C"), "A should NOT be queued")
	h.assertsCount++

	found, _, _ = m.IsQueued(MutationAdd, S{"A"}, false, false, 0, false,
		PositionAny)
	assert.False(t, found, "A should NOT be queued")
	assert.False(t, m.WillBe1("A"), "A should NOT be queued")
	h.assertsCount++

	// coverage
	assert.False(t, m.WillBeRemoved1("A"), "No removal should be queued")
	assert.False(t, m.WillBeRemoved1("A"), "No removal should be queued")
}

func TestQueueCheckable(t *testing.T) {
	if os.Getenv(EnvAmTestDbgAddr) == "" {
		t.Parallel()
	}
	// init
	m := NewNoRels(t, nil)

	// bind handlers
	handlers := &TestQueueCheckableHandlers{}
	_, err := bindHandlerMaps(m, handlers)
	require.NoError(t, err)

	// test
	m.Add(S{"A"}, A{"t": t})

	// assert
	assert.Equal(t, int16(3), handlers.assertsCount, "asserts executed")
	assertNoException(t, m)

	// dispose
	m.Dispose()
	<-m.WhenDisposed()
}

func TestPartialAuto(t *testing.T) {
	if os.Getenv(EnvAmTestDbgAddr) == "" {
		t.Parallel()
	}
	// init
	m := NewNoRels(t, nil)

	// relations
	m.schema["C"] = State{
		Auto:    true,
		Require: S{"B"},
	}
	m.schema["D"] = State{
		Auto:    true,
		Require: S{"B"},
	}

	// logger
	log := ""
	captureLog(t, m, &log)

	// test
	m.Add(S{"A"}, nil)

	// assert
	assertStates(t, m, S{"A"})
	assert.Regexp(t, `\[cancel:reject\] [C D]{3}`, log)

	// dispose
	m.Dispose()
	<-m.WhenDisposed()
}

func TestTime(t *testing.T) {
	if os.Getenv(EnvAmTestDbgAddr) == "" {
		t.Parallel()
	}
	// init
	m := NewNoRels(t, nil)

	// relations
	m.schema["B"] = State{Multi: true}

	// test 1
	// ()[]
	m.Add(S{"A", "B"}, nil)
	assertStates(t, m, S{"A", "B"})
	assertTime(t, m, S{"A", "B", "C", "D"}, Time{1, 1, 0, 0})

	m.Add(S{"A", "B"}, nil)
	assertStates(t, m, S{"A", "B"})
	assertTime(t, m, S{"A", "B", "C", "D"}, Time{1, 3, 0, 0})

	m.Add(S{"A", "B", "C"}, nil)
	assertStates(t, m, S{"A", "B", "C"})
	assertTime(t, m, S{"A", "B", "C", "D"}, Time{1, 5, 1, 0})

	m.Set(S{"D"}, nil)
	assertStates(t, m, S{"D"})
	assertTime(t, m, S{"A", "B", "C", "D"}, Time{2, 6, 2, 1})

	m.Add(S{"D", "C"}, nil)
	assertStates(t, m, S{"D", "C"})
	assertTime(t, m, S{"A", "B", "C", "D"}, Time{2, 6, 3, 1})

	m.Remove(S{"B", "C"}, nil)
	assertStates(t, m, S{"D"})
	assertTime(t, m, S{"A", "B", "C", "D"}, Time{2, 6, 4, 1})

	m.Add(S{"A", "B"}, nil)
	assertStates(t, m, S{"D", "A", "B"})
	assertTime(t, m, S{"A", "B", "C", "D"}, Time{3, 7, 4, 1})

	// test 2
	order := S{"A", "B", "C", "D"}
	before := m.Time(order)
	m.Add(S{"C"}, nil)
	now := m.Time(order)

	// assert
	assertStates(t, m, S{"A", "B", "D", "C"})
	assertTime(t, m, S{"A", "B", "C", "D"}, Time{3, 7, 5, 1})
	assert.True(t, now.After(true, before))
	assert.False(t, before.After(true, now))
	assert.Equal(t, 16, int(m.Time(nil).Sum(nil)))

	// dispose
	m.Dispose()
	<-m.WhenDisposed()
}

func TestWhenCtx(t *testing.T) {
	if os.Getenv(EnvAmTestDbgAddr) == "" {
		t.Parallel()
	}
	// init
	m := NewCustomStates(t, Schema{
		"A": {},
		"B": {},
		"C": {},
		"D": {Multi: true},
	})
	m.Set(S{"A", "B"}, nil)

	// wait on "when" methods with a "step" context
	ctx, cancel := testSignalContext()
	whenTimeCh := m.WhenTime(S{"A", "B"}, Time{3, 3}, ctx)
	whenTimeSumCh := m.WhenTimeSum(6, ctx)
	whenTicks1Ch := m.WhenTicks("A", 2, ctx)
	whenTicks2Ch := m.WhenTime1("B", 3, ctx)
	whenArgsCh := m.WhenArgs("B", A{"foo": "bar"}, ctx)
	whenCh := m.When1("C", ctx)

	// assert
	assert.Greater(t, len(m.subs.whenTime), 0)
	assert.Greater(t, len(m.subs.whenTimeSum), 0)
	assert.Greater(t, len(m.subs.when), 0)
	assert.Greater(t, len(m.subs.whenArgs), 0)

	go func() {
		cancel()
		// tick the mach to trigger ctx rechecks
		for range 3 {
			m.Add1("D", nil)
			time.Sleep(100 * time.Millisecond)
		}
	}()

	<-whenCh
	<-whenArgsCh
	<-whenTimeCh
	<-whenTimeSumCh
	<-whenTicks1Ch
	<-whenTicks2Ch

	// GC contexts via another mutation
	m.Add(S{"D"}, nil)

	// assert
	assert.Equal(t, 0, len(m.subs.whenTime))
	assert.Equal(t, 0, len(m.subs.whenTimeSum))
	assert.Equal(t, 0, len(m.subs.when))
	assert.Equal(t, 0, len(m.subs.whenArgs))

	// test validation
	whenTimeCh = m.WhenTime(S{"A", "B"}, Time{1}, nil)
	assert.True(t, m.IsErr())
	<-whenTimeCh // TODO timeout

	// test passed
	whenTimeCh = m.WhenTime(S{"A"}, Time{1}, nil)
	assert.True(t, m.IsErr())
	<-whenTimeCh // TODO timeout

	// dispose
	m.Dispose()
	<-m.WhenDisposed()
}

func TestWhenArgs(t *testing.T) {
	if os.Getenv(EnvAmTestDbgAddr) == "" {
		t.Parallel()
	}
	// init
	m := NewRels(t, nil)

	// bind
	whenCh := m.WhenArgs("B", A{"foo": "bar"}, nil)

	// incorrect args
	m.Add1("B", A{"foo": "foo"})
	select {
	case <-whenCh:
		t.Fatal("when shouldnt be resolved")
	default:
		// pass
	}

	// correct args
	m.Add1("B", A{"foo": "bar"})
	select {
	case <-whenCh:
		// pass
	default:
		t.Fatal("when should be resolved")
	}

	// dispose
	m.Dispose()
	<-m.WhenDisposed()
}

func TestWhenTime(t *testing.T) {
	if os.Getenv(EnvAmTestDbgAddr) == "" {
		t.Parallel()
	}
	// init
	m := NewNoRels(t, S{"A", "B"})

	// bind
	// (A:1 B:1)
	whenCh1 := m.WhenTime(S{"A", "B"}, Time{5, 2}, nil)
	_ = m.WhenTime(S{"A", "B"}, Time{7, 2}, nil)
	whenCh3 := m.WhenTime(S{"A", "B"}, Time{9, 2}, nil)

	// tick some, but not enough
	m.Remove(S{"A", "B"}, nil)
	m.Add(S{"A", "B"}, nil)
	// (A:3 B:3) not yet
	select {
	case <-whenCh1:
		t.Fatal("when shouldnt be resolved")
	default:
		// pass
	}

	m.Remove1("A", nil)
	m.Add1("A", nil)
	// (A:5 B:3) OK

	select {
	default:
		t.Fatal("when should be resolved")
	case <-whenCh1:
		// pass
	}

	m.Remove1("A", nil)
	m.Add1("A", nil)
	m.Remove1("A", nil)
	m.Add1("A", nil)

	<-whenCh3

	// dispose
	m.Dispose()
	<-m.WhenDisposed()
}

func TestChanReuse(t *testing.T) {
	if os.Getenv(EnvAmTestDbgAddr) == "" {
		t.Parallel()
	}
	// init
	m := NewNoRels(t, S{"A", "B"})
	whenCh1 := m.WhenTime(S{"A", "B"}, Time{5, 2}, nil)
	whenCh2 := m.WhenTime(S{"A", "B"}, Time{5, 2}, nil)
	assert.Equal(t, whenCh1, whenCh2, "WhenTime chans not reused")

	whenCh1 = m.WhenArgs("B", A{"foo": "bar"}, nil)
	whenCh2 = m.WhenArgs("B", A{"foo": "bar"}, nil)
	assert.Equal(t, whenCh1, whenCh2, "WhenArgs chans not reused")

	whenCh1 = m.When1("C", nil)
	whenCh2 = m.When1("C", nil)
	assert.Equal(t, whenCh1, whenCh2, "When chans not reused")

	whenCh1 = m.WhenNot1("A", nil)
	whenCh2 = m.WhenNot1("A", nil)
	assert.Equal(t, whenCh1, whenCh2, "WhenNot chans not reused")

	// same mtime should return same channel
	whenCh1 = m.WhenTimeSum(10, nil)
	whenCh2 = m.WhenTimeSum(10, nil)
	assert.Equal(t, whenCh1, whenCh2, "WhenTimeSum chans not reused")

	// TODO WhenQueue, WhenQueueEnds, WhenQuery

	// dispose
	m.Dispose()
	<-m.WhenDisposed()
}

// TestNewCommon
type TestNewCommonHandlers struct {
	*ExceptionHandler
}

func (h *TestNewCommonHandlers) AState(e *Event) {}

func TestNewCommon(t *testing.T) {
	if os.Getenv(EnvAmTestDbgAddr) == "" {
		t.Parallel()
	}

	// init
	s := Schema{"A": {}, StateException: {}}
	m, err := NewCommon(context.TODO(), "foo", s, slices.Collect(maps.Keys(s)),
		nil, nil, nil)
	assert.NoError(t, err)
	_, err = bindHandlerMaps(m, &TestNewCommonHandlers{})

	// assert
	assert.NoError(t, err)
	assert.Equal(t, 1, len(m.handlers))
}

func TestNewCommonLessCommon(t *testing.T) {
	t.Setenv("AM_TEST_RUNNER", "1")

	m := NewNoRels(t, S{"A", "C"})

	// init
	s := Schema{"A": {}, StateException: {}}
	m2, err := NewCommon(context.TODO(), "foo", s, slices.Collect(maps.Keys(s)),
		nil, m, &Opts{LogLevel: LogChanges})
	assert.NoError(t, err)
	_, err = bindHandlerMaps(m2, &TestNewCommonHandlers{})

	// assert
	assert.NoError(t, err)
	assert.Equal(t, 1, len(m2.handlers))
	assert.Greater(t, m2.HandlerTimeout, m.HandlerTimeout)

	_, err = NewCommon(context.TODO(), "foo", s, S{"A", "B"},
		nil, m, &Opts{LogLevel: LogChanges})
	assert.Error(t, err)
}

// TestTracers
type TestTracersHandlers struct {
	*ExceptionHandler
}

func (h *TestTracersHandlers) AState(e *Event) {}

type TestTracersTracer struct {
	*TracerNoOp
}

func (t *TestTracersTracer) MachineInit(m Api) context.Context {
	// unittest only, this should always inherit
	return context.Background()
}

func TestTracers(t *testing.T) {
	if os.Getenv(EnvAmTestDbgAddr) == "" {
		t.Parallel()
	}

	// init
	tNoop := &TestTracersTracer{}
	m := NewNoRels(t, nil)
	m2 := New(context.TODO(), Schema{"A": {}}, &Opts{
		Tracers: []Tracer{tNoop},
		Parent:  m,
	})
	_, _ = bindHandlerMaps(m2, &TestTracersHandlers{})
	assert.Equal(t, 1, len(m2.tracers))
	assert.False(t, m2.tracers[0].Inheritable())
	m2.Add1("A", nil)

	// assert
	assert.Len(t, m2.Tracers(), 1)

	// dispose
	m2.Dispose()
	<-m2.WhenDisposed()
}

func TestQueueLimit(t *testing.T) {
	if os.Getenv(EnvAmTestDbgAddr) == "" {
		t.Parallel()
	}
	// TODO TestQueueLimit
	t.Skip()
}

func TestSubmachines(t *testing.T) {
	if os.Getenv(EnvAmTestDbgAddr) == "" {
		t.Parallel()
	}
	// TODO TestSubmachines
	t.Skip()
}

func TestSetStates(t *testing.T) {
	if os.Getenv(EnvAmTestDbgAddr) == "" {
		t.Parallel()
	}

	// init
	m := NewNoRels(t, S{"A", "C"})

	// add relations and states
	s := m.Schema()
	index := m.StateNames()
	s["A"] = State{Multi: true}
	s["B"] = State{Remove: S{"C"}}
	s["D"] = State{Add: S{"E"}}
	s["E"] = State{}
	index = append(index, "E")

	// update states
	rev := m.SchemaVer()
	err := m.SetSchema(s, index)
	if err != nil {
		t.Fatal(err)
	}
	assert.NotEqual(t, rev, m.SchemaVer())

	// test
	m.Set(S{"A", "B", "D"}, nil)

	// assert
	assert.ElementsMatch(t, S{"A", "B", "D", "E"}, m.activeStates)

	// dispose
	m.Dispose()
	<-m.WhenDisposed()
}

func TestIs(t *testing.T) {
	if os.Getenv(EnvAmTestDbgAddr) == "" {
		t.Parallel()
	}
	// init
	m := NewNoRels(t, S{"A", "B"})

	// test
	assert.True(t, m.Is(S{"A", "B"}), "A B should be active")
	assert.False(t, m.Is(S{"A", "B", "C"}), "A B C shouldnt be active")

	// dispose
	m.Dispose()
	<-m.WhenDisposed()
}

func TestNot(t *testing.T) {
	if os.Getenv(EnvAmTestDbgAddr) == "" {
		t.Parallel()
	}
	// init
	m := NewNoRels(t, S{"A", "B"})

	// test
	assert.False(t, m.Not(S{"A", "B"}), "A B should be active")
	assert.False(t, m.Not(S{"A", "B", "C"}), "A B C is partially active")
	assert.True(t, m.Not1("D"), "D is inactive")

	// dispose
	m.Dispose()
	<-m.WhenDisposed()
}

func TestAny(t *testing.T) {
	if os.Getenv(EnvAmTestDbgAddr) == "" {
		t.Parallel()
	}
	// init
	m := NewNoRels(t, S{"A", "B"})

	// test
	assert.True(t, m.Any(S{"A", "B"}, S{"C"}), "A B should be active")
	assert.True(t, m.Any(S{"A", "B", "C"}, S{"A"}), "A B C is partially active")
	assert.True(t, m.Any1("A", "B"), "A B is fully active")
	assert.False(t, m.Any(S{"C"}), "C should not be active")
	assert.False(t, m.Any1("C"), "C should not be active")

	// dispose
	m.Dispose()
	<-m.WhenDisposed()
}

func TestClock(t *testing.T) {
	if os.Getenv(EnvAmTestDbgAddr) == "" {
		t.Parallel()
	}
	// init
	m := NewNoRels(t, nil)
	_ = m.VerifyStates(S{"A", "B", "C", "D", "Exception"})
	// relations
	m.schema["B"] = State{Multi: true}

	// test 1
	// ()[]
	m.Add(S{"A", "B"}, nil)
	assertStates(t, m, S{"A", "B"})
	assertTime(t, m, S{"A", "B", "C", "D"}, Time{1, 1, 0, 0})

	m.Add(S{"A", "B"}, nil)
	assertStates(t, m, S{"A", "B"})
	assertTime(t, m, S{"A", "B", "C", "D"}, Time{1, 3, 0, 0})

	m.Add(S{"A", "B", "C"}, nil)
	assertStates(t, m, S{"A", "B", "C"})
	assertTime(t, m, S{"A", "B", "C", "D"}, Time{1, 5, 1, 0})

	m.Set(S{"D"}, nil)
	assertStates(t, m, S{"D"})
	assertTime(t, m, S{"A", "B", "C", "D"}, Time{2, 6, 2, 1})

	m.Add(S{"D", "C"}, nil)
	assertStates(t, m, S{"D", "C"})
	assertTime(t, m, S{"A", "B", "C", "D"}, Time{2, 6, 3, 1})

	m.Remove(S{"B", "C"}, nil)
	assertStates(t, m, S{"D"})
	assertTime(t, m, S{"A", "B", "C", "D"}, Time{2, 6, 4, 1})

	m.Add(S{"A", "B"}, nil)
	assertStates(t, m, S{"D", "A", "B"})
	assertTime(t, m, S{"A", "B", "C", "D"}, Time{3, 7, 4, 1})

	assert.Equal(t, Clock{
		"A": 3, "B": 7, "C": 4, "D": 1, "Exception": 0,
	}, m.Clock(nil))

	assert.Equal(t, Clock{
		"A": 3, "B": 7,
	}, m.Clock(S{"A", "B"}))

	assert.Equal(t, uint64(3), m.Tick("A"))

	// dispose
	m.Dispose()
	<-m.WhenDisposed()
}

func TestInspect(t *testing.T) {
	if os.Getenv(EnvAmTestDbgAddr) == "" {
		t.Parallel()
	}
	m := NewRels(t, S{"A", "C"})
	// (A:1 C:1)[B:0 D:0 Exception:0]
	names := S{"A", "B", "C", "D", "Exception"}
	expected := `
		1 A
		    |Tick     1
		    |Auto     true
		    |Require  C
		0 B
		    |Tick     0
		    |Multi    true
		    |Add      C
		1 C
		    |Tick     1
		    |After    D
		0 D
		    |Tick     0
		    |Add      C B
		0 Exception
		    |Tick     0
		    |Multi    true
    `
	assertString(t, m, expected, names)
	// (A:1 C:1)[B:0 D:0 Exception:0]
	m.Remove(S{"C"}, nil)
	// ()[A:2 B:0 C:2 D:0 Exception:0]
	m.Add(S{"B"}, nil)
	// (A:3 B:1 C:3)[D:0 Exception:0]
	m.Add(S{"D"}, nil)
	// (A:3 B:1 C:3 D:1)[Exception:0]
	expected = `
		0 Exception
		    |Tick     0
		    |Multi    true
		1 A
		    |Tick     3
		    |Auto     true
		    |Require  C
		1 B
		    |Tick     1
		    |Multi    true
		    |Add      C
		1 C
		    |Tick     3
		    |After    D
		1 D
		    |Tick     1
		    |Add      C B
    `
	err := m.VerifyStates(S{"Exception", "A", "B", "C", "D"})
	assert.NoError(t, err)
	assertString(t, m, expected, nil)

	// dispose
	m.Dispose()
	<-m.WhenDisposed()
}

func TestNilCtx(t *testing.T) {
	if os.Getenv(EnvAmTestDbgAddr) == "" {
		t.Parallel()
	}
	m := New(nil, Schema{"A": {}}, nil) //nolint:all
	assert.Greater(t, len(m.id), 5)

	// dispose
	m.Dispose()
	<-m.WhenDisposed()
}

// TestWhenQueueEnds
type TestWhenQueueEndsHandlers struct {
	*ExceptionHandler
}

func (h *TestWhenQueueEndsHandlers) AState(e *Event) {
	close(e.Args["readyMut"].(chan struct{}))
	readyGo, ok := e.Args["readyGo"].(chan struct{})
	if ok {
		<-readyGo
	}
	e.Machine().Add1("B", nil)
}

func TestWhenQueueEnds(t *testing.T) {
	if os.Getenv(EnvAmTestDbgAddr) == "" {
		t.Parallel()
	}
	// init
	m := NewNoRels(t, nil)

	// order
	err := m.VerifyStates(S{"A", "B", "C", "D", "Exception"})
	if err != nil {
		t.Fatal(err)
	}

	// bind handlers
	_, err = bindHandlerMaps(m, &TestWhenQueueEndsHandlers{})
	assert.NoError(t, err)

	// test
	readyGo := make(chan struct{})
	readyMut := make(chan struct{})
	var queueEnds <-chan struct{}
	go func() {
		<-readyMut
		assert.NotNil(t, m.Transition(),
			"Machine should be during a transition")
		queueEnds = m.WhenQueueEnds()
		close(readyGo)
	}()
	m.Add1("A", A{"readyMut": readyMut, "readyGo": readyGo})
	// confirm the queue wait is closed
	<-queueEnds
	m.Remove1("A", nil)

	// dispose
	m.Dispose()
	<-m.WhenDisposed()
}

// TestQueueFork
type TestForkQueueGrowthHandlers struct {
	*ExceptionHandler
	counter      atomic.Int32
	total        int32
	blockAt      int32
	blockReached chan struct{}
	release      chan struct{}
	done         chan struct{}
}

func (h *TestForkQueueGrowthHandlers) AState(e *Event) {
	n := h.counter.Add(1)
	if n == h.blockAt {
		close(h.blockReached)
		<-h.release
	}
	if n == h.total {
		close(h.done)
		return
	}
	e.Machine().Add1("A", nil)
}

func TestQueueFork(t *testing.T) {
	if os.Getenv(EnvAmTestDbgAddr) == "" {
		t.Parallel()
	}
	// init
	m := New(context.Background(), Schema{
		"A": {Multi: true},
	}, nil)
	m.HandlerTimeout = 2 * time.Second
	m.QueueFork = 2

	h := &TestForkQueueGrowthHandlers{
		total:        10,
		blockAt:      3,
		blockReached: make(chan struct{}),
		release:      make(chan struct{}),
		done:         make(chan struct{}),
	}
	_, err := m.HandlersBindMaps(nil, map[string]HandlerFinal{
		"AState": h.AState,
	})
	assert.NoError(t, err)

	// Add A, which keeps re-adding itself. The call has to return after
	// QueueFork items, even though the queue keeps > 0.
	addDone := make(chan Result, 1)
	go func() {
		addDone <- m.Add1("A", nil)
	}()
	select {
	case res := <-addDone:
		assert.Equal(t, Executed, res)
	case <-time.After(500 * time.Millisecond):
		t.Fatal("Add1 blocked on a growing queue")
	}

	// the 3rd item blocks in the background
	select {
	case <-h.blockReached:
	case <-time.After(time.Second):
		t.Fatal("the queue was not handed over")
	}
	close(h.release)

	select {
	case <-h.done:
	case <-time.After(2 * time.Second):
		t.Fatal("the queue did not drain")
	}
	assert.Equal(t, int32(10), h.counter.Load())
	assert.True(t, m.Is1(StateException))

	// dispose
	m.Dispose()
	<-m.WhenDisposed()
}

func TestQueueSkip(t *testing.T) {
	if os.Getenv(EnvAmTestDbgAddr) == "" {
		t.Parallel()
	}

	m := NewNoRels(t, nil)
	m.QueueSkip.Store(2)

	assert.Equal(t, Canceled, m.Add1("A", nil))
	assert.False(t, m.Is1("A"))
	assert.Equal(t, int32(1), m.QueueSkip.Load())

	assert.Equal(t, Canceled, m.Add1("B", nil))
	assert.False(t, m.Is1("B"))
	assert.Equal(t, int32(0), m.QueueSkip.Load())

	// the next mutation is not skipped
	assert.Equal(t, Executed, m.Add1("C", nil))
	assert.True(t, m.Is1("C"))

	m.Dispose()
	<-m.WhenDisposed()
}

// TestWhenQueue
type TestWhenQueueHandlers struct {
	*ExceptionHandler
	done chan struct{}
}

func (h *TestWhenQueueHandlers) AState(e *Event) {
	m := e.Machine()
	t := e.Args["t"].(*testing.T)

	m.Add1("B", nil)
	m.Add1("C", nil)
	res := m.Add1("D", nil)
	h.done = make(chan struct{})

	waiting := make(chan struct{})
	go func() {
		go close(waiting)
		<-m.WhenQueue(res)
		assertStates(t, m, S{"A", "B", "C", "D"})
		close(h.done)
	}()
	<-waiting
}

func TestWhenQueue(t *testing.T) {
	if os.Getenv(EnvAmTestDbgAddr) == "" {
		t.Parallel()
	}
	// init
	m := NewNoRels(t, nil)

	// bind handlers
	h := &TestWhenQueueHandlers{}
	_, err := bindHandlerMaps(m, h)
	require.NoError(t, err)

	m.Add1("A", A{"t": t})
	<-h.done

	// dispose
	m.Dispose()
	<-m.WhenDisposed()
}

func TestGetRelationsBetween(t *testing.T) {
	if os.Getenv(EnvAmTestDbgAddr) == "" {
		t.Parallel()
	}
	// init
	m := NewNoRels(t, nil)

	// relations
	m.schema["A"] = State{
		Add:   S{"B", "C"},
		After: S{"B"},
	}
	m.schema["B"] = State{
		Remove: S{"C"},
		Add:    S{"A"},
	}
	m.schema["C"] = State{After: S{"D"}}
	m.schema["D"] = State{Require: S{"A"}}

	getRels := func(from, to string) []Relation {
		relations, err := m.resolver.RelationsBetween(from, to)
		assert.NoError(t, err)
		return relations
	}

	// test and assert
	rels := getRels("A", "B")
	assert.Equal(t, RelationAdd, rels[0])
	assert.Equal(t, RelationAfter, rels[1])
	rels = getRels("B", "C")
	assert.Equal(t, RelationRemove, rels[0])
	rels = getRels("C", "D")
	assert.Equal(t, RelationAfter, rels[0])
	rels = getRels("D", "A")
	assert.Equal(t, RelationRequire, rels[0])

	_, err := m.resolver.RelationsBetween("Unknown1", "A")
	assert.Error(t, err)

	_, err = m.resolver.RelationsBetween("A", "Unknown1")
	assert.Error(t, err)

	// dispose
	m.Dispose()
	<-m.WhenDisposed()
}

func TestString(t *testing.T) {
	if os.Getenv(EnvAmTestDbgAddr) == "" {
		t.Parallel()
	}
	// init
	m := NewNoRels(t, S{"A", "B"})
	_ = m.VerifyStates(S{"A", "B", "C", "D", "Exception"})

	// test
	assert.Equal(t, "(A:1 B:1)", m.String())
	assert.Equal(t, "(A:1 B:1) [C:0 D:0 Exception:0]", m.StringAll())

	// dispose
	m.Dispose()
	<-m.WhenDisposed()
}

// TestNestedMutation
type TestNestedMutationHandlers struct {
	*ExceptionHandler
}

func (h *TestNestedMutationHandlers) AState(e *Event) {
	t := e.Args["t"].(*testing.T)

	e.Machine().Add1("B", nil)
	e.Machine().Add1("B", nil)
	e.Machine().Add1("B", nil)
	assert.Equal(t, 1, len(e.Machine().queue))

	e.Machine().Remove1("B", nil)
	assert.Equal(t, 2, len(e.Machine().queue))
	e.Machine().Remove1("B", nil)
	assert.Equal(t, 2, len(e.Machine().queue))
}

func TestNestedMutation(t *testing.T) {
	if os.Getenv(EnvAmTestDbgAddr) == "" {
		t.Parallel()
	}
	// init
	m := NewNoRels(t, S{"B"})

	// bind handlers
	_, err := bindHandlerMaps(m, &TestNestedMutationHandlers{})
	assert.NoError(t, err)

	// test
	m.Add1("A", A{"t": t})

	// assert
	assertStates(t, m, S{"A"})

	// dispose
	m.Dispose()
	<-m.WhenDisposed()
}

func TestVerifyStates(t *testing.T) {
	if os.Getenv(EnvAmTestDbgAddr) == "" {
		t.Parallel()
	}
	// init
	m := NewNoRels(t, S{"A", "B"})

	// test
	err := m.VerifyStates(S{"A", "A", "B", "Err"})
	assert.Error(t, err)
	err = m.VerifyStates(S{"A", "A"})
	assert.Error(t, err)
	err = m.VerifyStates(S{"A", "B"})
	assert.Error(t, err)

	// dispose
	m.Dispose()
	<-m.WhenDisposed()
}

func TestHas(t *testing.T) {
	if os.Getenv(EnvAmTestDbgAddr) == "" {
		t.Parallel()
	}
	// init
	m := NewNoRels(t, nil)

	// test err
	assert.False(t, m.Has(S{"A", "Err"}))

	// test ok
	assert.True(t, m.Has(S{"A", "A", "B"}))
	assert.True(t, m.Has(m.StateNames()))
	assert.True(t, m.Has(S{"A", "B"}))

	// dispose
	m.Dispose()
	<-m.WhenDisposed()
}

func TestLogger(t *testing.T) {
	if os.Getenv(EnvAmTestDbgAddr) == "" {
		t.Parallel()
	}
	// init
	m := NewNoRels(t, nil)

	// test
	m.SemLogger().SetSimple(t.Logf, LogEverything)
	assert.NotNil(t, m.SemLogger().Logger())
	assert.Panics(t, func() {
		m.SemLogger().SetSimple(nil, LogEverything)
	})
	// coverage
	m.Add1("A", nil)
	m.SemLogger().SetLogger(nil)
	m.Add1("A", nil)
	m.SemLogger().EnableId(!m.SemLogger().IsId())
	m.Log("foo")
	m.SemLogger().SetEmpty(LogChanges)

	// dispose
	m.Dispose()
	<-m.WhenDisposed()
}

func TestIsClock(t *testing.T) {
	if os.Getenv(EnvAmTestDbgAddr) == "" {
		t.Parallel()
	}
	// init
	m := NewNoRels(t, nil)
	cA := m.Clock(S{"A"})
	cAll := m.Clock(nil)

	m.Add(S{"A", "B"}, nil)

	// test
	assert.False(t, m.IsClock(cAll))
	assert.False(t, m.IsClock(cA))
	cA["A"]++
	assert.True(t, m.IsClock(cA))

	// dispose
	m.Dispose()
	<-m.WhenDisposed()
}

func TestIsTime(t *testing.T) {
	if os.Getenv(EnvAmTestDbgAddr) == "" {
		t.Parallel()
	}
	// init
	m := NewNoRels(t, nil)
	tA := m.Time(S{"A"})
	tAll := m.Time(nil)

	m.Add(S{"A", "B"}, nil)

	// test
	assert.False(t, m.IsTime(tA, S{"A"}))
	assert.False(t, m.IsTime(tAll, nil))

	// dispose
	m.Dispose()
	<-m.WhenDisposed()
}

// TODO TestAnyEnterHandler
func TestAnyEnterHandler(t *testing.T) {
	if os.Getenv(EnvAmTestDbgAddr) == "" {
		t.Parallel()
	}
	t.Skip()
}

func TestExportImport(t *testing.T) {
	if os.Getenv(EnvAmTestDbgAddr) == "" {
		t.Parallel()
	}
	// init
	m1 := NewNoRels(t, S{"A"})
	defer m1.Dispose()
	err := m1.VerifyStates(m1.StateNames())
	if err != nil {
		t.Fatal(err)
	}

	// change clocks
	m1.Remove1("B", nil)
	m1.Add1("A", nil)
	m1.Add1("B", nil)
	m1.Add1("C", nil)
	m1Str := m1.String()

	// export
	serial, _, _ := m1.Export()

	// import
	m2 := NewNoRels(t, nil)
	require.Error(t,
		m2.Import(serial))
	m2.id = m1.id
	require.NoError(t,
		m2.Import(serial))

	// assert
	assert.True(t, m2.StatesVerified(),
		"imported states have deterministic order")
	assert.Equal(t, m1.id, m2.id, "imported machine ID should be the same")
	assert.Equal(t, m1Str, m2.String(),
		"imported machine clock should be the same")
}

// TestNestedMutation
type TestHandlerTimeoutHandlers struct {
	*ExceptionHandler
}

func (h *TestHandlerTimeoutHandlers) AState(e *Event) {
	// wait longer then the timeout
	time.Sleep(500 * time.Millisecond)
}

func TestHandlerTimeout(t *testing.T) {
	if os.Getenv(EnvAmTestDbgAddr) == "" {
		t.Parallel()
	}

	// init
	m := NewNoRels(t, nil)
	m.HandlerTimeout = 450 * time.Millisecond
	m.HandlerDeadline = time.Second

	// bind handlers
	_, err := bindHandlerMaps(m, &TestHandlerTimeoutHandlers{})
	assert.NoError(t, err)

	// test
	res := m.Add1("A", nil)

	// assert TODO assert log
	assert.Equal(t, Canceled, res, "expecting Canceled")

	// dispose
	m.Dispose()
	<-m.WhenDisposed()
}

// TestNestedMutation
type TestHandlerAcceptTimeoutHandlers struct {
	*ExceptionHandler
}

func (h *TestHandlerAcceptTimeoutHandlers) AState(e *Event) {
	// wait longer then the timeout
	time.Sleep(500 * time.Millisecond)

	// TODO assert pre-err

	if !e.IsValid() {
		return
	}
	panic("should not reach here")
}

func TestHandlerDeadline(t *testing.T) {
	t.Skip("TODO")
	// TODO assert new event loop and backoff
}

// TestBindTracer

type TestBindTracerTracer struct {
	*TracerNoOp
}

func TestBindTracer(t *testing.T) {
	if isTinyGo {
		t.Skip("non-pointer tracer validation requires reflection")
	}
	if os.Getenv(EnvAmTestDbgAddr) == "" {
		t.Parallel()
	}

	// init
	m := NewNoRels(t, nil)
	trace := TestBindTracerTracer{&TracerNoOp{Id: t.Name()}}

	// test
	_, err := m.BindTracer(&trace)
	assert.NoError(t, err)
	removed := m.DetachTracer(trace.TracerId())
	_, err = m.BindTracer(trace)
	assert.Error(t, err)

	// assert
	assert.Len(t, m.tracers, 0)
	assert.NoError(t, removed)

	// dispose
	m.Dispose()
	<-m.WhenDisposed()
}

// TestUnbindHandlers

type TestUnbindHandlersHandlers struct {
	*ExceptionHandler
}

func TestUnbindHandlers(t *testing.T) {
	if os.Getenv(EnvAmTestDbgAddr) == "" {
		t.Parallel()
	}

	// init
	m := NewNoRels(t, nil)
	h := &TestUnbindHandlersHandlers{}

	// test
	bindId, err := bindHandlerMaps(m, h)
	if err != nil {
		t.Fatal(err)
	}
	err = m.HandlersDetach(bindId)
	if err != nil {
		t.Fatal(err)
	}

	// assert
	assert.Len(t, m.handlers, 0)

	// dispose
	m.Dispose()
	<-m.WhenDisposed()
}

// TestListHandlers

type TestListHandlersHandlers struct{}

func (h *TestListHandlersHandlers) AEnter(e *Event) bool {
	return false
}
func (h *TestListHandlersHandlers) AnyEnter(e *Event)  {}
func (h *TestListHandlersHandlers) AState(e *Event)    {}
func (h *TestListHandlersHandlers) AnyB(e *Event)      {}
func (h *TestListHandlersHandlers) Unrelated(e *Event) {}

// TODO TestResolverDagSort

func TestCountActive(t *testing.T) {
	if os.Getenv(EnvAmTestDbgAddr) == "" {
		t.Parallel()
	}

	// init
	m := NewNoRels(t, nil)
	m.Add1("A", nil)

	assert.Len(t, m.ActiveStates(S{"A", "B"}), 1)
}

func TestAddErr(t *testing.T) {
	if os.Getenv(EnvAmTestDbgAddr) == "" {
		t.Parallel()
	}

	// add err
	m := NewNoRels(t, nil)
	err := errors.New("test")
	m.AddErrState("B", err, nil)
	m.AddErr(err, nil)
	assert.True(t, m.Is1("B"))
	assert.True(t, m.IsErr())

	// panic to state
	m = NewNoRels(t, nil)
	go func() {
		defer m.PanicToErrState("B", nil)

		panic("test")
	}()
	<-m.WhenErr(context.TODO())
	assert.True(t, m.Is1("B"))
	assert.True(t, m.IsErr())

	// panic to err
	m = NewNoRels(t, nil)
	go func() {
		defer m.PanicToErr(nil)

		panic("test")
	}()
	<-m.WhenErr(context.TODO())
	assert.True(t, m.IsErr())
}

func TestToggle(t *testing.T) {
	if os.Getenv(EnvAmTestDbgAddr) == "" {
		t.Parallel()
	}

	m := NewNoRels(t, nil)
	m.Toggle1("A", nil)
	assert.True(t, m.Is1("A"))
	m.Toggle1("A", nil)
	assert.False(t, m.Is1("A"))

	m = NewNoRels(t, nil)
	m.Toggle(S{"A"}, nil)
	assert.True(t, m.Is1("A"))
	m.Toggle(S{"A"}, nil)
	assert.False(t, m.Is1("A"))

	// TODO test params
}

func TestOpts(t *testing.T) {
	if os.Getenv(EnvAmTestDbgAddr) == "" {
		t.Parallel()
	}

	// TODO test parent tracer

	m := NewNoRels(t, nil)

	tags := []string{"a", "b"}
	m2 := New(m.Context(), Schema{}, &Opts{
		Parent:            m,
		DontLogId:         true,
		DontLogStackTrace: true,
		LogLevel:          LogChanges,
		QueueLimit:        10,
		Tags:              tags,
		Resolver:          &DefaultRelationsResolver{},
	})
	assert.Equal(t, m.Id(), m2.ParentId())
	assert.Equal(t, false, m2.LogStackTrace)
	assert.Equal(t, tags, m2.Tags())
	assert.Equal(t, uint16(10), m2.QueueLimit)
	assert.Equal(t, LogChanges, m2.SemLogger().Level())

	tags2 := []string{"c"}
	m2.SetTags(tags2)
	assert.Equal(t, tags2, m2.Tags())
}

func TestDisposedNoOp(t *testing.T) {
	if os.Getenv(EnvAmTestDbgAddr) == "" {
		t.Parallel()
	}

	m := NewNoRels(t, nil)
	m.Dispose()
	<-m.WhenDisposed()
	e := &Event{}
	s := S{"A"}

	// mutations
	assert.Equal(t, Canceled, m.Set(s, nil))
	assert.Equal(t, Canceled, m.Add1("A", nil))
	assert.Equal(t, Canceled, m.Remove1("A", nil))
	assert.Equal(t, Canceled, m.Toggle1("A", nil))
	assert.Equal(t, Canceled, m.Toggle(s, nil))
	assert.Equal(t, Canceled, m.AddErrState("A", errors.New("e"), nil))
	assert.Equal(t, Canceled, m.EvAdd1(e, "A", nil))
	assert.Equal(t, Canceled, m.EvRemove1(e, "A", nil))
	assert.Equal(t, Canceled, m.EvAddErrState(e, "A", errors.New("e"), nil))
	assert.Equal(t, Canceled, m.processQueue())

	// states
	assert.Len(t, m.Queue(), 0)
	assert.Len(t, m.ActiveStates(nil), 0)
	assert.Len(t, m.Clock(nil), 0)

	// when
	<-m.When1("A", nil)
	<-m.WhenNot1("A", nil)
	<-m.WhenArgs("A", A{}, nil)
	<-m.WhenTime(s, Time{}, nil)
	<-m.WhenQueueEnds()

	// res, _ := m.processHandlers(e)
	// assert.Equal(t, Canceled, res)
	// res, _ = m.handle("test", A{}, false, false, false)
	// assert.Equal(t, Canceled, res)

	// others
	found, _, _ := m.IsQueued(MutationAdd, s, false, false, 0, false, PositionAny)
	assert.False(t, found)
	assert.Equal(t, -1, m.Index1("A"))
	assert.Empty(t, m.Has1("A"))
	assert.Empty(t, m.IsClock(Clock{}))
	assert.Empty(t, m.IsTime(Time{}, s))
	assert.Empty(t, m.String())
	assert.Empty(t, m.Time(nil))
	assert.Empty(t, m.time(nil))
	assert.Empty(t, m.Time(nil).Sum(nil))
	assert.Empty(t, m.Tick("A"))
	assert.Empty(t, m.StringAll())
	assert.Empty(t, m.Inspect(nil))
	assert.Empty(t, m.detectQueueDuplicates(MutationAdd, s, false))
	assert.Empty(t, m.Eval("test", func() {}, nil))
	assert.Empty(t, m.VerifyStates(s))
	assert.Empty(t, m.NewStateCtx("A"))
	assert.Empty(t, m.setActiveStates(s, s, false))
	m.log(LogChanges, "")
	m.Log("")
	m.doDispose(false)
	m.PanicToErr(A{})
	m.PanicToErrState("A", A{})
	m.queueMutation(MutationAdd, s, A{}, nil)
}

func TestCanAdd(t *testing.T) {
	if os.Getenv(EnvAmTestDbgAddr) == "" {
		t.Parallel()
	}
	m := NewRels(t, nil)
	// m.semLogger.SetLevel(LogDecisions)
	m.AddBreakpoint1("C", "", true)
	assert.Equal(t, Canceled, m.CanAdd(S{"A"}, nil), "Cant add A")
	assert.Equal(t, Executed, m.CanAdd(S{"C"}, nil), "Can add C")

	// TODO test handler negotiation

	// dispose
	m.Dispose()
	<-m.WhenDisposed()
}

func TestWhenQuery(t *testing.T) {
	if os.Getenv(EnvAmTestDbgAddr) == "" {
		t.Parallel()
	}
	m := NewNoRels(t, S{"A"})
	query1 := func(c Clock) bool {
		return c["A"] > c["B"]*4
	}
	query2 := func(c Clock) bool {
		return c["A"] < c["B"]
	}
	when1 := m.WhenQuery(query1, nil)
	when2 := m.WhenQuery(query2, nil)

	// 1, 0
	m.Add1("B", nil)
	// 1, 1
	m.Remove1("A", nil)
	// 2, 1
	m.Add1("A", nil)
	// 3, 1
	m.Remove1("A", nil)
	// 4, 1
	select {
	case <-when2:
		assert.Fail(t, "should NOT match")
	case <-when1:
		assert.Fail(t, "should NOT match")
	default:
		// ok
	}
	m.Add1("A", nil)
	// 5, 1 = match
	select {
	case <-when1:
	// ok
	case <-when2:
		assert.Fail(t, "should NOT match")
	default:
		assert.Fail(t, "should match")
	}

	// dispose
	m.Dispose()
	<-m.WhenDisposed()
}

func TestWhenTimeSum(t *testing.T) {
	if os.Getenv(EnvAmTestDbgAddr) == "" {
		t.Parallel()
	}
	// init
	m := NewNoRels(t, S{"A", "B"})

	// initial sum: A:1 B:1 = 2
	sum0 := m.Time(nil).Sum(nil)
	require.Equal(t, uint64(2), sum0)

	// bind: wait for sum >= 8
	whenCh := m.WhenTimeSum(8, nil)

	// tick some, but not enough: Remove+Add both = A:3 B:3 sum=6
	m.Remove(S{"A", "B"}, nil)
	m.Add(S{"A", "B"}, nil)
	sum1 := m.Time(nil).Sum(nil)
	require.Equal(t, uint64(6), sum1)

	// channel should not fire yet
	select {
	case <-whenCh:
		t.Fatal("when shouldnt be resolved")
	default:
		// pass
	}

	// tick A again: Remove1+Add1 = A:5 B:3 sum=8
	m.Remove1("A", nil)
	m.Add1("A", nil)
	sum2 := m.Time(nil).Sum(nil)
	require.Equal(t, uint64(8), sum2)

	// channel should fire now
	select {
	default:
		t.Fatal("when should be resolved")
	case <-whenCh:
		// pass
	}

	// dispose
	m.Dispose()
	<-m.WhenDisposed()
}

func TestActivatedAt(t *testing.T) {
	if os.Getenv(EnvAmTestDbgAddr) == "" {
		t.Parallel()
	}
	m := NewNoRels(t, S{"A"})
	mtime := m.Time(nil).Sum(nil)
	m.Add1("B", nil)
	assert.Equal(t, mtime+1, m.ActivatedAt("B"))
	m.Remove1("B", nil)
	m.Add1("B", nil)
	assert.Equal(t, mtime+3, m.ActivatedAt("B"))

	// dispose
	m.Dispose()
	<-m.WhenDisposed()
}
