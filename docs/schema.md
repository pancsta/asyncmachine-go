# Schema Formats

This document contains a brief overview of `asyncmachine-go` schema formats. JSON schemas can be found in [`/docs/jsonschema`](/docs/jsonschema).

- [Schema v0](#schema-v0)
- [Schema v1](#schema-v1)
- [Schema v2](#schema-v2)
- [Schema v3](#schema-v3)
- [YAML Schema](#yaml-schema)
- [YAML Machine](#yaml-machine)
- [StringAll Format](#stringall-format)
- [State Chain Format](#state-chain-format)
- [URL Formats](#url-formats)
- [Other Schemas](#other-schemas)

## Schema v0

- type safety **NO**
- reflection **NO**
- bootstrapped **NO**
- inheritance **NO**
- generated **NO**
- bootstrapped **NO**

Schemas for `asyncmachine-go` are optional and for simple things, we don't need a typed schema (nor type safety), and we
can construct the machine like so:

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
```

All the state-related calls happen via raw strings. It's good for prototyping and nothing else.

## Schema v1

- type safety **YES**
- reflection **NO**
- bootstrapped **NO**
- inheritance **NO**
- generated **NO**
- bootstrapped **NO**

The `v1` is the simplest schema file format:

```go
package states

import am "github.com/pancsta/asyncmachine-go/pkg/machine"

// S is a type alias for a list of state names.
type S = am.S

// States map defines relations and properties of states.
var States = am.Schema{
    CreatingExpense: {Remove: GroupExpense},
    ExpenseCreated:  {Remove: GroupExpense},
    WaitingForApproval: {
        Auto:   true,
        Remove: GroupApproval,
    },
    ApprovalGranted: {Remove: GroupApproval},
    PaymentInProgress: {
        Auto:   true,
        Remove: GroupPayment,
    },
    PaymentCompleted: {Remove: GroupPayment},
}

// Groups of mutually exclusive states.

var (
    GroupExpense  = S{CreatingExpense, ExpenseCreated}
    GroupApproval = S{WaitingForApproval, ApprovalGranted}
    GroupPayment  = S{PaymentInProgress, PaymentCompleted}
)

// #region boilerplate defs

// Names of all the states (pkg enum).

const (
    CreatingExpense    = "CreatingExpense"
    ExpenseCreated     = "ExpenseCreated"
    WaitingForApproval = "WaitingForApproval"
    ApprovalGranted    = "ApprovalGranted"
    PaymentInProgress  = "PaymentInProgress"
    PaymentCompleted   = "PaymentCompleted"
)

// Names is an ordered list of all the state names.
var Names = S{CreatingExpense, ExpenseCreated, WaitingForApproval, ApprovalGranted, PaymentInProgress, PaymentCompleted}

// #endregion
```

Usage:

```go
import ss "github.com/pancsta/asyncmachine-go/examples/temporal_expense/states"

// ...

h := &MachineHandlers{}
mach, err := am.NewCommon(ctx, "expense", ss.Schema, ss.Names, h, nil, nil)
```

## Schema v2

- type safety **YES**
- reflection **YES**
- bootstrapped **YES**
- inheritance **YES**
- generated **NO**
- bootstrapped **YES**

The `v2` is the actual schema file format and should be used everywhere. The problem is the use of
reflection that causes issues with **TinyGo**. Bootstrappable by `am-gen schema`.

```go
import (
    am "github.com/pancsta/asyncmachine-go/pkg/machine"
    "github.com/pancsta/asyncmachine-go/pkg/states"
    . "github.com/pancsta/asyncmachine-go/pkg/states/global"
)

// ...

// ServerStatesDef contains all the states of the Client state machine.
type ServerStatesDef struct {
    *am.StatesBase

    // basics

    // Ready - Client is fully connected to the server.
    Ready string

    // rpc

    // Starting listening
    RpcStarting string
    // setting up RPC accepting
    RpcAccepting string
    // RPC is accepting or has accepted connections
    RpcReady string

    // RPC client connected (technically)
    ClientConnected string
    // RPC client fully usable
    HandshakeDone string

    // How many times the client requested a full sync.
    MetricSync string
    // TCP tunneled over websocket
    WebSocketTunnel string

    // inherit from SharedStatesDef
    *SharedStatesDef
}

// ServerGroupsDef contains all the state groups of the Client state machine.
type ServerGroupsDef struct {
    *SharedGroupsDef

    // Rpc is a group for RPC ready states.
    Rpc S
}

// ServerSchema represents all relations and properties of ClientStates.
var ServerSchema = Schema{}.Merge(
    // inherit from SharedSchema
    SharedSchema,
    am.Schema{

        ssS.ErrNetwork: {
            Require: S{am.StateException},
            Remove:  S{ssS.ClientConnected},
        },

        // inject Server states into HandshakeDone
        ssS.HandshakeDone: StateAdd(
            SharedSchema[ssS.HandshakeDone],
            am.State{
                Require: S{ssS.ClientConnected},
                // TODO why?
                Remove: S{Exception},
            }),

        // Server

        ssS.Start: {Add: S{ssS.RpcStarting}},
        ssS.Ready: {
            Auto:    true,
            Require: S{ssS.HandshakeDone, ssS.RpcReady},
        },

        ssS.RpcStarting: {
            Require: S{ssS.Start},
            Remove:  sgS.Rpc,
        },
        ssS.RpcAccepting: {
            Require: S{ssS.Start},
            Remove:  sgS.Rpc,
        },
        ssS.RpcReady: {
            Require: S{ssS.Start},
            Remove:  sgS.Rpc,
        },
        ssS.ClientConnected: {
            Require: S{ssS.RpcReady},
        },

        ssS.MetricSync:      {Multi: true},
        ssS.WebSocketTunnel: {},
    })

// EXPORTS AND GROUPS

var (
    ssS = am.NewStates(ServerStatesDef{})
    sgS = am.NewStateGroups(ServerGroupsDef{
        Rpc: S{ssS.RpcStarting, ssS.RpcAccepting, ssS.RpcReady},
    }, SharedGroups)

    // ServerStates contains all the states for the Client machine.
    ServerStates = ssS
    // ServerGroups contains all the state groups for the Client machine.
    ServerGroups = sgS
)
```

See [`/tools/cmd/am-gen`](/tools/cmd/am-gen/README.md) for schema bootstrapping commands.

## Schema v3

- type safety **YES**
- reflection **NO**
- inheritance **NO**
- generated **YES**
- bootstrapped **NO**

The `v3` schema file format is a flattened `v2` via a code generation script rooted in each `states` directory. It works
well with **TinyGo** and can also be useful to examine the whole inherited schema in a single file. It's API compatible
with `v2`, so no code changes are required besides adding the `tinygo` build tag.

```go
type ServerStatesDef struct {
	*am.StatesBase
	Ready             string
	RpcStarting       string
	RpcAccepting      string
	RpcReady          string
	ClientConnected   string
	HandshakeDone     string
	MetricSync        string
	WebSocketTunnel   string
	ErrNetworkTimeout string
	ErrRpc            string
	ErrDelivery       string
	Handshaking       string
	ErrNetwork        string
	ErrHandlerTimeout string
	Start             string
	Healthcheck       string
	Heartbeat         string
	ErrOnClient       string
}

var ServerSchema = am.Schema{
	ssS2.ClientConnected: {Require: S{ssS2.RpcReady}},
	ssS2.ErrDelivery:     {Require: S{ssS2.Exception}},
	ssS2.ErrHandlerTimeout: {
		Add:     S{ssS2.Exception},
		Multi:   true,
		Require: S{ssS2.Exception},
	},
	ssS2.ErrNetwork: {
		Remove:  S{ssS2.ClientConnected},
		Require: S{ssS2.Exception},
	},
	ssS2.ErrNetworkTimeout: {Require: S{ssS2.Exception}},
	ssS2.ErrOnClient:       {Require: S{ssS2.Exception}},
	ssS2.ErrRpc:            {Require: S{ssS2.Exception}},
	ssS2.Exception:         {Multi: true},
	ssS2.HandshakeDone: {
		Remove:  S{ssS2.Handshaking, ssS2.HandshakeDone, ssS2.Exception},
		Require: S{ssS2.Start, ssS2.ClientConnected},
	},
	ssS2.Handshaking: {
		Remove:  S{ssS2.Handshaking, ssS2.HandshakeDone},
		Require: S{ssS2.Start},
	},
	ssS2.Healthcheck: {Multi: true},
	ssS2.Heartbeat:   {},
	ssS2.MetricSync:  {Multi: true},
	ssS2.Ready: {
		Auto:    true,
		Require: S{ssS2.HandshakeDone, ssS2.RpcReady},
	},
	ssS2.RpcAccepting: {
		Remove:  S{ssS2.RpcStarting, ssS2.RpcAccepting, ssS2.RpcReady},
		Require: S{ssS2.Start},
	},
	ssS2.RpcReady: {
		Remove:  S{ssS2.RpcStarting, ssS2.RpcAccepting, ssS2.RpcReady},
		Require: S{ssS2.Start},
	},
	ssS2.RpcStarting: {
		Remove:  S{ssS2.RpcStarting, ssS2.RpcAccepting, ssS2.RpcReady},
		Require: S{ssS2.Start},
	},
	ssS2.Start:           {Add: S{ssS2.RpcStarting}},
	ssS2.WebSocketTunnel: {},
}
```

See [`/tools/cmd/am-gen`](/tools/cmd/am-gen/README.md) for generation scripts.

## YAML Schema

YAML schema files are useful for bootstrapping the project boilerplate via `am-gen starter-kit`. Serialized struct of
[`/pkg/machine.Schema`](https://pkg.go.dev/github.com/pancsta/asyncmachine-go/pkg/machine#Serialized) type.

```yaml
Start:
BaseDBReady:
    remove:
        - BaseDBStarting
BaseDBSaving:
    multi: true
BaseDBStarting:
    remove:
        - BaseDBReady
CharacterReady:
    remove:
        - RestoreCharacter
        - GenCharacter
CheckStories:
    multi: true
    require:
        - Start
CheckingMenuRefs:
    multi: true
    require:
        - Start
RestoreCharacter:
GenCharacter:
```

## YAML Machine

YAML machine files can be used to generate a schema via `am-gen schema-from-file`. Serialized struct of
[`/pkg/machine.Serialized`](https://pkg.go.dev/github.com/pancsta/asyncmachine-go/pkg/machine#Serialized) type.

```yaml
id: my-serialized-mach
state_names:
    - Start
    - BaseDBReady
    - BaseDBSaving
time:
    - 1
    - 2
    - 0
queue_tick: 25
machine_tick: 1
```

## StringAll Format

`Machine.StringAll()` returns a one-line snapshot of all states and their clock ticks:

```text
(Active1:1 Active2:3) [Inactive1:0 Inactive2:2]
```

## State Chain Format

A state chain is an ordered activation sequence (represented as an `am.S`):

```go
ActiveWayBefore ActiveBefore_ActiveBeforeToo ActiveNow
```

## URL Formats

Machine addresses are implemented in `am-dbg` and `am-vis` for convenient copy-pasta.

**Format**: `mach://<mach-id>[/<tx-id>[/<step>]][?<query-params>]`

- **Host (`MachId`)**: State machine identifier (e.g. `mach://my-mach`).
- **Path (`TxId`, `Step`)**:
  - `/<tx-id>`: Specific transition ID (e.g. `mach://my-mach/hd723h2hd`).
  - `/<tx-id>/<step>`: Step index within the transition (e.g. `mach://my-mach/hd723h2hd/2`).
- **Query Parameters**:
  - `t=<uint64>`: Machine time (`MachTime`).
  - `q=<uint64>`: Queue tick (`QueueTick`).
  - `ht=<RFC3339>`: Wall-clock timestamp (`HumanTime`).
  - `state=<string>`: Selected/highlighted state name.
  - `group=<string>`: Selected/highlighted state group name.

Example:

```text
mach://auth-service/hd723h2hd/2?state=Ready&t=1450
```

### State Context URLs

**Format**: `ctx://<mach-id>/<state>/<tick>`

State context URLs point to a specific state clock tick, as created by
[`Machine.NewStateCtx`](https://pkg.go.dev/github.com/pancsta/asyncmachine-go/pkg/machine#Machine.NewStateCtx).

- **Host (`MachId`)**: State machine identifier.
- **State**: State name whose clock tick is referenced.
- **Tick**: State clock tick (`uint64`) at which the context was created.

Example:

```text
ctx://auth-service/Ready/7
```

## Other Schemas

### JSON Schemas

- [`getter_req.json`](/docs/jsonschema/getter_req.json) — getter request.
- [`getter_resp.json`](/docs/jsonschema/getter_resp.json) — getter response.
- [`msg_kind_req.json`](/docs/jsonschema/msg_kind_req.json) — message kind
  request.
- [`msg_kind_resp.json`](/docs/jsonschema/msg_kind_resp.json) — message kind
  response.
- [`mutation_req.json`](/docs/jsonschema/mutation_req.json) — mutation request.
- [`mutation_resp.json`](/docs/jsonschema/mutation_resp.json) — mutation
  response.
- [`waiting_req.json`](/docs/jsonschema/waiting_req.json) — waiting request.
- [`waiting_resp.json`](/docs/jsonschema/waiting_resp.json) — waiting response.

### OpenAPI

- [`rest.yaml`](/docs/openapi/rest.yaml) — JSON REST API for state machines.
- [`relay.yaml`](/docs/openapi/relay.yaml) — combined `am-relay` HTTP and
  WebSocket API.
- [`netgraph.yaml`](/docs/openapi/netgraph.yaml) — NetworkGraph HTTP and
  WebSocket API.

### gRPC

- [`api.proto`](/pkg/integrations/grpc/api.proto) — gRPC service and message
  definitions.
- [`grpc.md`](/docs/grpc.md) — generated gRPC API reference.
