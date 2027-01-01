[`cd /`](/README.md)

## Not an FSM

When an [FSM](https://en.wikipedia.org/wiki/Finite-state_machine) transitions between `A -> B -> C`, it runs the `AB`
handler, then the `BC` handler. When asyncmachine transitions between `AB -> BC` it runs the following handlers
`AExit, CEnter, BB, AC, AB, BC` for negotiation and `AEnd, CState` after consensus. [Playground link](https://play.golang.com/p/2oPnPvIt7SR).

# 🦾 /pkg/machine

**`/pkg/machine`** is a nondeterministic, multi-state, clock-based, relational, optionally accepting, and non-blocking
**state machine**. It's a form of a _rules engine_ that can orchestrate blocking APIs into fully controllable async
state-machines. Write ops are [state mutations](/docs/manual.md#mutations), read ops are [state checking](/docs/manual.md#active-states),
and subscriptions are [state waiting](/docs/manual.md#waiting). It's dependency-free and a building block of a [larger project](https://asyncmachine.dev).

## Installation

```go
import am "github.com/pancsta/asyncmachine-go/pkg/machine"
```

## Features

Features are explained using [Mermaid flow diagrams](/docs/diagrams.md), and the headers link to relevant sections of
the [manual](/docs/manual.md).

### [Multi-state](/docs/manual.md#mutations)

Many states can be active at the same time.

<div align="center"><picture>
  <source media="(prefers-color-scheme: dark)" srcset="https://pancsta.github.io/assets/asyncmachine-go/diagrams/basics-multi.mermaid.dark.svg">
  <source media="(prefers-color-scheme: light)" srcset="https://pancsta.github.io/assets/asyncmachine-go/diagrams/basics-multi.mermaid.light.svg">
  <img alt="" src="https://pancsta.github.io/assets/asyncmachine-go/diagrams/basics-multi.mermaid.light.svg">
</picture></div>

### [Clock and state contexts](/docs/manual.md#clock-and-context)

States have clocks that produce contexts (odd = active; even = inactive).

<div align="center"><picture>
  <source media="(prefers-color-scheme: dark)" srcset="https://pancsta.github.io/assets/asyncmachine-go/diagrams/basics-clocks.mermaid.dark.svg">
  <source media="(prefers-color-scheme: light)" srcset="https://pancsta.github.io/assets/asyncmachine-go/diagrams/basics-clocks.mermaid.light.svg">
  <img alt="" src="https://pancsta.github.io/assets/asyncmachine-go/diagrams/basics-clocks.mermaid.light.svg">
</picture></div>

### [Queue](/docs/manual.md#queue-and-history)

Queue of mutations enables a lock-free [actor model](https://en.wikipedia.org/wiki/Actor_model).

<div align="center"><picture>
  <source media="(prefers-color-scheme: dark)" srcset="https://pancsta.github.io/assets/asyncmachine-go/diagrams/basics-queue.mermaid.dark.svg">
  <source media="(prefers-color-scheme: light)" srcset="https://pancsta.github.io/assets/asyncmachine-go/diagrams/basics-queue.mermaid.light.svg">
  <img alt="" src="https://pancsta.github.io/assets/asyncmachine-go/diagrams/basics-queue.mermaid.light.svg">
</picture></div>

### [AOP handlers](/docs/manual.md#transition-handlers)

States are [Aspects](https://en.wikipedia.org/wiki/Aspect-oriented_programming) with Enter, State, Exit, and End handlers.

<div align="center"><picture>
  <source media="(prefers-color-scheme: dark)" srcset="https://pancsta.github.io/assets/asyncmachine-go/diagrams/basics-handlers.mermaid.dark.svg">
  <source media="(prefers-color-scheme: light)" srcset="https://pancsta.github.io/assets/asyncmachine-go/diagrams/basics-handlers.mermaid.light.svg">
  <img alt="" src="https://pancsta.github.io/assets/asyncmachine-go/diagrams/basics-handlers.mermaid.light.svg">
</picture></div>

### [Negotiation](/docs/manual.md#transition-lifecycle)

Transitions are cancellable (during the negotiation phase).

<div align="center"><picture>
  <source media="(prefers-color-scheme: dark)" srcset="https://pancsta.github.io/assets/asyncmachine-go/diagrams/basics-negotiation.mermaid.dark.svg">
  <source media="(prefers-color-scheme: light)" srcset="https://pancsta.github.io/assets/asyncmachine-go/diagrams/basics-negotiation.mermaid.light.svg">
  <img alt="" src="https://pancsta.github.io/assets/asyncmachine-go/diagrams/basics-negotiation.mermaid.light.svg">
</picture></div>

### [Relations](/docs/manual.md#relations)

States are connected via Require, Remove, and Add relations.

<div align="center"><picture>
  <source media="(prefers-color-scheme: dark)" srcset="https://pancsta.github.io/assets/asyncmachine-go/diagrams/basics-relations.mermaid.dark.svg">
  <source media="(prefers-color-scheme: light)" srcset="https://pancsta.github.io/assets/asyncmachine-go/diagrams/basics-relations.mermaid.light.svg">
  <img alt="" src="https://pancsta.github.io/assets/asyncmachine-go/diagrams/basics-relations.mermaid.light.svg">
</picture></div>

### [Subscriptions](/docs/manual.md#waiting)

Channel-broadcast waiting on clock values.

<div align="center"><picture>
  <source media="(prefers-color-scheme: dark)" srcset="https://pancsta.github.io/assets/asyncmachine-go/diagrams/basics-subscriptions.mermaid.dark.svg">
  <source media="(prefers-color-scheme: light)" srcset="https://pancsta.github.io/assets/asyncmachine-go/diagrams/basics-subscriptions.mermaid.light.svg">
  <img alt="" src="https://pancsta.github.io/assets/asyncmachine-go/diagrams/basics-subscriptions.mermaid.light.svg">
</picture></div>

### [Error handling](/docs/manual.md#error-handling)

Error is a state, handled just like any other mutation.

```go
val, err := someOp()
if err != nil {
    mach.AddErr(err, nil)
    return // no err needed
}
```

### [Tracers](/docs/manual.md#tracing-and-metrics)

Synchronous tracers for internal events.

```text
TransitionInit TransitionStart TransitionEnd HandlerStart HandlerEnd
MachineInit MachineDispose NewSubmachine QueueEnd SchemaChange VerifyStates
```

## Usage

### [Raw Strings](/examples/raw_strings/raw_strings.go)

```go
// ProcessingFile to FileProcessed
// 1 async and 1 sync state
package main

import am "github.com/pancsta/asyncmachine-go/pkg/machine"

func main() {
    // init the state machine
    mach := am.New(nil, am.Schema{
        "ProcessingFile": { // async
            Remove: am.S{"FileProcessed"},
        },
        "FileProcessed": { // async
            Remove: am.S{"ProcessingFile"},
        },
        "InProgress": { // sync
            Auto:    true,
            Require: am.S{"ProcessingFile"},
        },
    }, nil)
    mach.HandlersBind(&Handlers{
        Filename: "README.md",
    })
    // change the state
    mach.Add1("ProcessingFile", nil)
    // wait for completed
    select {
    case <-time.After(5 * time.Second):
        println("timeout")
    case <-mach.WhenErr(nil):
        println("err:", mach.Err())
    case <-mach.When1("FileProcessed", nil):
        println("done")
    }
}

type Handlers struct {
    Filename string
}

// negotiation handler
func (h *Handlers) ProcessingFileEnter(e *am.Event) bool {
    // read-only ops
    // decide if moving fwd is ok
    // no blocking
    // lock-free critical section
    return true
}

// final handler
func (h *Handlers) ProcessingFileState(e *am.Event) {
    // read & write ops
    // no blocking
    // lock-free critical section
    mach := e.Machine
    // clock-based expiration context
    stateCtx := mach.NewStateCtx("ProcessingFile")
    // unblock
    go func() {
        // re-check the state ctx
        if stateCtx.Err() != nil {
            return // expired
        }
        // blocking call
        err := processFile(h.Filename, stateCtx)
        // re-check the state ctx after a blocking call
        if stateCtx.Err() != nil {
            return // expired
        }
        if err != nil {
            mach.AddErr(err, nil)
            return
        }
        // move to the next state in the flow
        mach.Add1("FileProcessed", nil)
    }()
}
```

### [Waiting](/examples/subscriptions/example_subscriptions.go)

Subscriptions do not allocate goroutines and channels are reused.

```go
// wait until Foo becomes active
<-mach.When1("Foo", nil)

// wait until Foo becomes inactive
<-mach.WhenNot1("Foo", nil)

// wait for Foo to be activated with an arg ID=123
<-mach.WhenArgs("Foo", am.A{"ID": 123}, nil)

// wait for Foo to have a tick >= 6
<-mach.WhenTime1("Foo", 6, nil)

// wait for Foo to have a tick >= 6 and Bar tick >= 10
<-mach.WhenTime(am.S{"Foo", "Bar"}, am.Time{6, 10}, nil)

// wait for Foo to have a tick increased by 2
<-mach.WhenTicks("Foo", 2, nil)

// wait for next time Foo is active (even if currently active)
<-mach.WhenNextActive("Foo", nil)

// wait for a mutation to execute
<-mach.WhenQueue(mach.Add1("Foo", nil))

// wait for machine time to be >= 16
<-mach.WhenTimeSum(16)

// wait for an error
<-mach.WhenErr(nil)

// wait on a time query
<-mach.WhenQuery(func(c am.Clock) bool {
    // Foo activated >5 times and Bar activated twice as much
    return c["Foo"] >= 10 && c["Bar"] >= 2*c["Foo"]
}, nil)
```

### State Targeting

[`Transition`](/docs/manual.md#transition-lifecycle) is available within [transition handlers](/docs/manual.md#transition-handlers).

```go
var (
    tx am.Transition
    t1 am.Time
    t2 am.Time
)

// was Foo added and Bar removed?
added, removed := tx.TimeIndexDiff()
added.Is1("Foo") && removed.Is1("Bar")

// was Foo called?
tx.TimeIndexCalled().Is1("Foo")

// was Foo active before?
tx.TimeIndexBefore().Is1("Foo")

// will Foo be active after?
tx.TimeIndexAfter().Is1("Foo")

// is Foo queued?
mach.WillBe1("Foo")

// is Foo queued at the end?
mach.WillBe1("Foo", am.PositionLast)

// number of states which ticked
len(tx.TimeIndexTimeDiff().ActiveStates())

// did Foo tick between t1 and t2?
t2.DiffSince(t1).NonZeroStates().Is1("Foo")
```

### Negotiation

Returning `false` cancels the whole transition, while returning a sublist of called states cancels the missing ones only.

```go
// reject this state if called directly
if e.StateCalled() {
  return e.AcceptWithoutThis()
}
return e.Accept()

// ...

// reject this state if implied by another state
if e.StateImplied() {
  return e.AcceptWithoutThis()
}
return e.Accept()

// ...

// reject Foo if called directly
if tx.CalledStates().Is1("Foo") {
  return e.AcceptWithout1("Foo")
}
```

### [Schema File](/docs/schema.md)

```go
// BasicStatesDef contains all the states of the Basic state machine.
type BasicStatesDef struct {
    *am.StatesBase

    // ErrNetwork indicates a generic network error.
    ErrNetwork string
    // ErrHandlerTimeout indicates one of state machine handlers has timed out.
    ErrHandlerTimeout string

    // Start indicates the machine should be working. Removing start can force
    // stop the machine.
    Start string
    // Ready indicates the machine meets criteria to perform work, and requires
    // Start.
    Ready string
    // Healthcheck is a periodic request making sure that the machine is still
    // alive.
    Healthcheck string
}

var BasicSchema = am.Schema{

    // Errors

    ssB.ErrNetwork:        {Require: S{Exception}},
    ssB.ErrHandlerTimeout: {Require: S{Exception}},

    // Basics

    ssB.Start:       {},
    ssB.Ready:       {Require: S{ssB.Start}},
    ssB.Healthcheck: {},
}
```

### [Passing Args](/docs/manual.md#typesafe-arguments)

```go
// Example with typed state names (ss) and typed arguments (A).
mach.Add1(ss.KillingWorker, Pass(&A{
    ConnAddr:   ":5555",
    WorkerAddr: ":5556",
}))
```

### Mutations and Relations

While [mutations](/docs/manual.md#mutations) are the heartbeat of asyncmachine, it's the [relations](/docs/manual.md#relations)
which define the **rules of the flow**. Check out the [relation playground](https://play.golang.com/p/KcKedlscCA3) and
quiz yourself (maybe a [fancier playground](https://goplay.tools/snippet/KcKedlscCA3)).

```go
mach := newMach("DryWaterWet", am.Schema{
    "Wet": {
        Require: am.S{"Water"},
    },
    "Dry": {
        Remove: am.S{"Water"},
    },
    "Water": {
        Add:    am.S{"Wet"},
        Remove: am.S{"Dry"},
    },
})
mach.Add1("Dry", nil)
mach.Add1("Water", nil)
// TODO quiz: is Wet active?
```

## Demos

- [Handler playground](https://play.golang.com/p/2oPnPvIt7SR)
- [Relation playground](https://play.golang.com/p/KcKedlscCA3)
- Interactively use the [TUI debugger](/tools/cmd/am-dbg/README.md) with data pre-generated by a [secai bot](https://github.com/pancsta/secai):

```bash
go run github.com/pancsta/asyncmachine-go/tools/cmd/am-dbg@latest \
  --import-data https://pancsta.github.io/assets/asyncmachine-go/am-dbg-exports/secai-cook.gob.br \
  mach://cook
```

## [Examples](/examples/README.md)

All examples and benchmarks can be found in [/examples](/examples/README.md).

## Devtools

<div align="center">
    <a href="/tools/cmd/am-dbg/README.md">
        <img src="https://pancsta.github.io/assets/asyncmachine-go/am-dbg/am-dbg.png"
            alt="am-dbg"></a>
</div>

- [`/tools/cmd/am-dbg`](/tools/cmd/am-dbg/README.md) Multi-client TUI debugger.
- [`/tools/cmd/am-gen`](/tools/cmd/am-gen) Generates schema files, Grafanas, and code fixes.
- [`/tools/cmd/arpc`](/tools/cmd/arpc) Network-native REPL and CLI.
- [`/tools/cmd/am-vis`](/tools/cmd/am-vis) Generates D2 diagrams of the machine graph.
- [`/tools/cmd/am-relay`](/tools/cmd/am-relay) Serves and converts formats from other pkgs.

## Apps

**asyncmachine-go** synchronizes state for the following projects:

- [Deepswapp Browser](https://deepswapp.com) - Browse your browser with another browser
- [secai](https://github.com/pancsta/secai) - AI Workflows framework
  - [livepage](https://github.com/pancsta/livepage) [go-app](https://go-app.dev/) HTML projection ([code](https://github.com/pancsta/secai/tree/main/web/browser))
  - WebAssembly [go-app](https://go-app.dev/) PWA ([code](https://github.com/pancsta/secai/blob/v0.8.0/web))
- Self-hosting of [pkg/rpc](/pkg/rpc/states), [pkg/x/workerpool](/pkg/x/workerpool/states), [pkg/x/pubsub](/pkg/x/pubsub/states)
- [arpc REPL](/tools/repl/states) - Cobra-based REPL
- [am-dbg TUI Debugger](/tools/debugger/states) - Single state-machine TUI app
- [libp2p PubSub Simulator](https://github.com/pancsta/go-libp2p-pubsub-benchmark/#libp2p-pubsub-simulator) - Sandbox
  simulator for libp2p-pubsub
- [libp2p PubSub Benchmark](https://github.com/pancsta/go-libp2p-pubsub-benchmark/#libp2p-pubsub-benchmark) -
  Benchmark of libp2p-pubsub ported to asyncmachine-go

## Documentation

- [API](https://pkg.go.dev/github.com/pancsta/asyncmachine-go/pkg/machine)
- [diagrams](/docs/diagrams.md) \| [cookbook](/docs/cookbook.md)
- [manual.md](/docs/manual.md) \| [manual.pdf](https://pancsta.github.io/assets/asyncmachine-go/manual.pdf)
  - [Machine and States](/docs/manual.md#machine-and-states)
  - [Changing State](/docs/manual.md#changing-state)
  - [Advanced Topics](/docs/manual.md#advanced-topics)
  - [Cheatsheet](/docs/manual.md#cheatsheet)

## API

The common API methods are listed below. There's more for [local state machines](https://pkg.go.dev/github.com/pancsta/asyncmachine-go/pkg/machine),
but all of these are also implemented in the [transparent RPC layer](/pkg/rpc/README.md).

```go
// A (arguments) is a map of named arguments for a Mutation.
type A map[string]any
// S (state names) is a string list of state names.
type S []string
// ActiveNow encodes states active at the same time as one chain step, eg
// "Step2_SameTime", for use with pkg/history.WasStateChain.
func ActiveNow(states ...S) string
func ActiveNow1(states ...string) string
type Time []uint64
type Clock map[string]uint64
type Result int
type Schema = map[string]State

// Api is a subset of Machine for alternative implementations.
type Api interface {
  // ///// REMOTE

  // Mutations (remote)

  Add1(state string, args A) Result
  Add(states S, args A) Result
  Remove1(state string, args A) Result
  Remove(states S, args A) Result
  AddErr(err error, args A) Result
  AddErrState(state string, err error, args A) Result
  Toggle(states S, args A) Result
  Toggle1(state string, args A) Result
  Set(states S, args A) Result

  // Traced mutations (remote)

  EvAdd1(event *Event, state string, args A) Result
  EvAdd(event *Event, states S, args A) Result
  EvRemove1(event *Event, state string, args A) Result
  EvRemove(event *Event, states S, args A) Result
  EvAddErr(event *Event, err error, args A) Result
  EvAddErrState(event *Event, state string, err error, args A) Result
  EvToggle(event *Event, states S, args A) Result
  EvToggle1(event *Event, state string, args A) Result

  // Waiting (remote)

  WhenArgs(state string, args A, ctx context.Context) <-chan struct{}

  // ///// LOCAL

  // Checking (local)

  Err() error
  IsErr() bool
  Is(states S) bool
  Is1(state string) bool
  Any(states ...S) bool
  Any1(state ...string) bool
  Not(states S) bool
  Not1(state string) bool
  IsTime(time Time, states S) bool
  WasTime(time Time, states S) bool
  IsClock(clock Clock) bool
  WasClock(clock Clock) bool
  Has(states S) bool
  Has1(state string) bool
  CanAdd(states S, args A) Result
  CanAdd1(state string, args A) Result
  CanRemove(states S, args A) Result
  CanRemove1(state string, args A) Result
  Transition() *Transition
  IsLocal() bool
  ErrInternal() <-chan error

  // Waiting (local)

  When(states S, ctx context.Context) <-chan struct{}
  When1(state string, ctx context.Context) <-chan struct{}
  WhenNot(states S, ctx context.Context) <-chan struct{}
  WhenNot1(state string, ctx context.Context) <-chan struct{}
  WhenTime(states S, times Time, ctx context.Context) <-chan struct{}
  WhenTime1(state string, tick uint64, ctx context.Context) <-chan struct{}
  WhenTicks(state string, ticks int, ctx context.Context) <-chan struct{}
  WhenNextActive(state string, ctx context.Context) <-chan struct{}
  WhenQuery(query func(clock Clock) bool, ctx context.Context) <-chan struct{}
  WhenErr(ctx context.Context) <-chan struct{}
  WhenQueue(tick Result) <-chan struct{}

  // Getters (local)

  StateNames() S
  ActiveStates(states S) S
  Tick(state string) uint64
  Clock(states S) Clock
  Time(states S) Time
  QueueTick() uint64
  MachineTick() uint32
  QueueLen() uint16
  NewStateCtx(state string, e ...*Event) context.Context
  Export() (*Serialized, Schema, error)
  Schema() Schema
  Switch(groups ...S) string
  Groups() (map[string][]int, []string)
  Index(states S) []int
  Index1(state string) int

  // Misc (local)

  Id() string
  ParentId() string
  ParseStates(states S) S
  Tags() []string
  Context() context.Context
  ContextParent() context.Context
  String() string
  StringAll() string
  Log(msg string, args ...any)
  SemLogger() SemLogger
  Inspect(states S) string
  HandlersBind(handlers any, opts ...BindOpts) (string, error)
  HandlersBindMaps(negotiations map[string]HandlerNegotiation,
    finals map[string]HandlerFinal, opts ...BindOpts) (string, error)
  HandlersDetach(bindingId string) error
  Handlers() []string
  StatesVerified() bool
  Tracers() []Tracer
  TracerDetach(id string) error
  TracerBind(tracer Tracer) (string, error)
  AddBreakpoint(added S, removed S, strict bool)
  AddBreakpoint1(added string, removed string, strict bool)
  Dispose()
  WhenDisposed() <-chan struct{}
  IsDisposed() bool
  OnDispose(fn HandlerDispose)
}
```

## Constructors

There are several ways to initialize a state machine.

```go
import (
  am "github.com/pancsta/asyncmachine-go/pkg/machine"
  amnew "github.com/pancsta/asyncmachine-go/pkg/helpers/new"
)

// barebones
am.New(ctx context.Context, schema am.Schema, opts *am.Opts) *am.Machine

// commonly sufficient for further customizations
am.NewCommon(
	ctx context.Context, id string, stateSchema Schema, stateNames am.S,
	handlers any, parent am.Api, opts *Opts,
) (*am.Machine, error)

// complete state machine with telemetry
amnew.FullMach[GStates am.States, GGroups any](
	p amnew.FullMachParams[GStates, GGroups],
) (*amnew.FullMachRet, error)

// dynamic state machine
amnew.DynMach(
	ctx context.Context, schema am.Schema,
	negs map[string]am.HandlerNegotiation,
	finals map[string]am.HandlerFinal, state am.S,
) (*am.Machine, error)
```

### [Dynamic State Machines](/docs/manual.md#dynamic-state-machines)

Both handlers and schemas are fully dynamic, including via dynamically interpreted Go code thanks to
[`yaegi`](/pkg/integrations/yaegi).

```go
import amn "github.com/pancsta/asyncmachine-go/pkg/helpers/new"

// ...

// states
var (
  StateFoo = "Foo"
  StateBar = "Bar"
  StateBaz = "Baz"
)

// machine
mach, err := amn.NewDynMach(ctx, machine.Schema{
  // schema

  StateFoo: {
    Auto:    true,
    Require: []string{StateBar},
  },
  StateBar: {
    Auto:    true,
    Require: []string{StateBaz},
  },
  StateBaz: {
    Auto: true,
  },
}, map[string]machine.HandlerNegotiation{

  // FooEnter() handler
  StateFoo + machine.SuffixEnter: func(e *machine.Event) bool {
    return rand.Intn(2) == 1
  },
}, map[string]machine.HandlerFinal{

  // FooState() handler
  StateFoo + machine.SuffixState: func(e *machine.Event) {
    mach := e.Machine()
    ctx := mach.NewStateCtx(StateFoo)

    mach.Fork(ctx, e, func() {
      mach.EvRemove1(e, StateBar, nil)
    })
  },
},
  S{StateFoo},
)

// ...

mach.SetSchema(machine.Schema{
  StateFoo: {
    Auto:    true,
    Require: []string{StateBar},
  },
  StateBar: {
    Auto:    true,
    Require: []string{StateBaz},
  },
  StateBaz: {
    Auto: true,
  },
  "NewOne": {
    Auto: true,
  },
}, am.S{StateFoo, StateBar, StateBaz, "NewOne"})
```

## Tests

It's very easy to get a grasp of how asyncmachine works by reading the [idiomatic test suite](/pkg/machine/machine_test.go).
Consider the example below of a `context.Context` bound to a state instance or inactivity:

```go
func TestStateCtxBasic(t *testing.T) {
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
```

## Status

Release Candidate, semantically versioned, partially optimized.

## Concepts

**asyncmachine** is loosely based on the following concepts:

- [dependency graph](https://en.wikipedia.org/wiki/Dependency_graph)
- [async event emitter](https://en.wikipedia.org/wiki/Event-driven_architecture)
- [nondeterministic state machine](https://en.wikipedia.org/wiki/Nondeterministic_finite_automaton)
- [queue](https://en.wikipedia.org/wiki/Queue_(abstract_data_type))
- [aspect-oriented programming](https://en.wikipedia.org/wiki/Aspect-oriented_programming)
- [SQL relations](https://en.wikipedia.org/wiki/SQL)
- [Paxos negotiation](https://en.wikipedia.org/wiki/Paxos_(computer_science))
- [logical clock](https://en.wikipedia.org/wiki/Logical_clock)
- [programming by contract](https://en.wikipedia.org/wiki/Design_by_contract)
- [non-blocking](https://en.wikipedia.org/wiki/Non-blocking_algorithm)
- [actor model](https://en.wikipedia.org/wiki/Actor_model)
- [causal inference](https://en.wikipedia.org/wiki/Causal_inference)
- [declarative logic](https://en.wikipedia.org/wiki/Declarative_programming)

### State-Oriented Programming

This is a new term which could possibly encapsulate the unique way of modeling the control flow using
**asyncmachine**. Unlike common state machines, there are no transition paths between states, and the activation /
deactivation is decided by the state consensus. The consensus is calculated from a mutation, active states, relations
between states, and negotiating methods. Just like Object-Oriented Programming solves domain complexity,
State-Oriented Programming tries to solve the unpredictability of the flow.

## monorepo

[Go back to the monorepo root](/README.md) to continue reading.
