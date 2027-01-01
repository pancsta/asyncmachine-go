# 🦾 /pkg/integrations

[`cd /`](/README.md)

> [!NOTE]
> **asyncmachine-go** is a declarative execution model based on AOP, actor model, and state machines.

**/pkg/integrations** integrates asyncmachine-go with other projects and technologies:

- [JSON](#json)
- [NATS](#nats)
- [MCP](#mcp)
- [REST](#rest)
- [gRPC](#grpc)
- [Ark ECS](#ark-ecs)
- [Interpreted State Machines](#interpreted-state-machines)

## JSON

JSON types cover **mutations**, **subscriptions**, and **data getters**. Each of these is divided in request and
response objects which have a (/docs/jsonschema). Their usage depends on the specific implementation, eg in NATS each
machine has a dedicated subtopic for mutation requests.

- [`MutationReq`](/pkg/integrations/integrations.go) ([jsonschema](/docs/jsonschema/mutation_req.json))
- [`MutationResp`](/pkg/integrations/integrations.go) ([jsonschema](/docs/jsonschema/mutation_resp.json))
- [`WaitingReq`](/pkg/integrations/integrations.go) ([jsonschema](/docs/jsonschema/waiting_req.json))
- [`WaitingResp`](/pkg/integrations/integrations.go) ([jsonschema](/docs/jsonschema/waiting_resp.json))
- [`GetterReq`](/pkg/integrations/integrations.go) ([jsonschema](/docs/jsonschema/getter_req.json))
- [`GetterResp`](/pkg/integrations/integrations.go) ([jsonschema](/docs/jsonschema/getter_resp.json))

```go
import "github.com/pancsta/asyncmachine-go/pkg/integrations"

// create a subscription to Foo
reqSub := integrations.NewWaitingReq()
reqSub.States = am.S{"Foo"}
j, err := json.Marshal(reqSub)
```

## NATS

[NATS](https://github.com/nats-io/nats-server/) is a popular and high-performance messaging system made in Go.
State machines are exposed under a **topic**, with each state machine also being subscribed to a dedicated subtopic
"\[topic\].\[machineID\]" for mutation requests. Optional [queue] allows to load-balance requests across multiple
subscribers.

```go
import am "github.com/pancsta/asyncmachine-go/pkg/machine"
import nats "github.com/pancsta/asyncmachine-go/pkg/integrations/nats"

// ...

// var mach *am.Machine
// var ctx context.Context
// var nc *nats.Conn

// expose mach under mytopic
_ = nats.ExposeMachine(ctx, mach, nc, "mytopic", "")
// mutate - add Foo
res, _ := nats.Add(ctx, nc, topic, mach.Id(), am.S{"Foo"}, nil)
if res == am.Executed {
    print("Foo added to mach")
}
```

### TODO

- recipient matching (filters similar to the REPL ones)
- better error handling (avoid overreporting)

## MCP

Every state machine with typed args (including network machines) can have an MCP
server thanks to [`mcp-go`](https://github.com/mark3labs/mcp-go). See
[`/tools/cmd/am-dbg`](/tools/cmd/am-dbg/README.md) for how to extend it with
custom getters (as **asyncmachine** does not return data).

```go
import ammcp "github.com/pancsta/asyncmachine-go/pkg/integrations/mcp-go"

// ...

var mach am.Api

srv, err := ammcp.New(mach, ammcp.Opts{
    Name: "am-dbg",
    Desc: "MCP to control the asyncmachine-go TUI debugger." +
        " The double-line border panel is currently focused. Most features are accessible via ToggleTool.",
    MutCallback: func(ctx context.Context) error {
        ok := d.Mach.Eval("MCPTool", func() {
            d.hRedrawFull(false)
        }, ctx)
        if !ok {
            return am.ErrEvalTimeout
        }
        return nil
    },
    StatesInclude:  states.DebuggerGroups.Mcp,
    StatesReadonly: states.DebuggerGroups.McpReadonly,
    Args:           types.ARpc{},
    ParseRpc:       types.ParseRpc,
    StateCalls:     types.StateCalls,
    Version:        d.params.Version,
})
if err != nil {
    return nil, err
}
srv.Http.Start(":8753")
```

## REST

[JSON REST API](/pkg/integrations/rest/rest.go) exposing a group of machines: list/get/create, mutate, wait, and dispose.

- `GET /mach`, `GET /mach/{id}`
- `POST /mach`, `POST /mach/{id}`, `POST /mach/{id}/wait`
- `POST /dispose/{id}`

```go
import (
    amhelp "github.com/pancsta/asyncmachine-go/pkg/helpers"
    "github.com/pancsta/asyncmachine-go/pkg/integrations/rest"
)

srv := rest.New(ctx, amhelp.MachGroup{mach})
go srv.ListenAndServe(":8080")
```

## gRPC

[gRPC API](/pkg/integrations/grpc/grpc.go), equivalent to REST with the same machine group and filters.
See the [gRPC reference](/docs/grpc.md) and [`api.proto`](/pkg/integrations/grpc/api.proto).

```go
import (
    amhelp "github.com/pancsta/asyncmachine-go/pkg/helpers"
    amgrpc "github.com/pancsta/asyncmachine-go/pkg/integrations/grpc"
)

srv := amgrpc.New(ctx, amhelp.MachGroup{mach})
go srv.ListenAndServe(":9090")
```

## Ark ECS

[Ark](https://github.com/mlange-42/ark) ECS integration: back a [`/pkg/graph`](/pkg/graph) with an Ark ECS world, so
custom entities/components and graph machines can share the same world.

```go
import (
    "github.com/mlange-42/ark/ecs"
    amark "github.com/pancsta/asyncmachine-go/pkg/integrations/ark"
)

type Position struct {
    X, Y float64
}

type Health struct {
    HP int
}

// create an Ark world and an asyncmachine graph backed by it
world, graph, err := amark.New(parent)
if err != nil {
    panic(err)
}

// generic Ark ECS entities/components can live next to the graph
positions := ecs.NewMap1[Position](world)
healths := ecs.NewMap1[Health](world)
entity := positions.NewEntity(&Position{X: 1, Y: 2})
healths.Add(entity, &Health{HP: 100})

// query entities with Position + Health using an Ark ECS query
query := ecs.NewFilter2[Position, Health](world).Query()
defer query.Close()
for query.Next() {
    pos, health := query.Get()
    if health.HP > 0 {
        pos.X += 1
    }
}

// query machines stored in the graph
if mach, ok := graph.Machine("my-machine"); ok {
    println("machine:", mach.ID)
}
println("machines:", graph.MachineCount())
```

## Interpreted State Machines

State machines can be extended from interpreted (dynamic) Go source code without compilation via [traefik/yaegi](https://github.com/traefik/yaegi).
This includes adding new states, modifying schema relations, and binding handlers. It can happen either inside the
interpreted code or outside in the host. The host is available as `H` and the `Run` functions return extensions of the
passed asyncmachine. See [/pkg/integrations/yaegi](/pkg/integrations/yaegi).

```go
type Host struct {
	Mach *am.Machine
	Host any
}

var H *Host

type Ret struct {
	Schema    am.Schema
	Names     am.S
	BindingId string
}
```

## Status

Testing, not semantically versioned.

## monorepo

[Go back to the monorepo root](/README.md) to continue reading.
