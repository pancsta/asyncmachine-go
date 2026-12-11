# <img src="https://pancsta.github.io/assets/asyncmachine-go/logo-25.png" /> /tools/cmd/arpc

[`cd /`](/README.md)

> [!NOTE]
> **asyncmachine-go** is a declarative execution model based on AOP, actor model, and state machines.

## am-relay

`am-relay` converts formats and relays connections. It can rotate [dbg telemetry](/pkg/telemetry/README.md#dbg)
into chunked file dumps, tunnel WebSockets to local TCP listeners, expose machines over REST, gRPC and NetworkGraphs,
and mirror graphs into GQL and SQL history. All features can be combined in a single process.

```bash
.rw-r--r--@ 713k foo 17 Nov 12:19 am-dbg-dump-2025-11-17_12-19-35.gob.br
.rw-r--r--@ 737k foo 17 Nov 12:20 am-dbg-dump-2025-11-17_12-20-02.gob.br
.rw-r--r--@ 749k foo 17 Nov 12:20 am-dbg-dump-2025-11-17_12-20-28.gob.br
```

## Installation

[Download a release binary](https://github.com/pancsta/asyncmachine-go/releases/latest)

```bash
go install github.com/pancsta/asyncmachine-go/tools/cmd/am-relay@latest
```

```bash
go run github.com/pancsta/asyncmachine-go/tools/cmd/am-relay@latest
```

## Features

- rotate dbg telemetry
- convert GORM history DBs into am-dbg dumps (`convert history-to-dbg`)
- websocket-to-tcp listen
- websocket-to-tcp dial
- JSON REST API at `/rest/` (`--rest`)
- gRPC API (`--grpc`)
- NetworkGraph over UDP (`--graph`), optionally with a GQL DB graph
  (`--graph-db`) and a SQL history graph (`--graph-hist`) at `/graph/`
- encrypted NetworkGraph datagrams (`--graph-key` + `--graph-id`)

`$ am-relay --help`

```text
Usage: am-relay [options]

Options:
  --debug                Enable debugging for asyncmachine
  --dir DIR              Base directory for dbg dumps, REPL addr files, and history shards [default: am-relay]
  --http-addr HTTP-ADDR  Relay HTTP listen address for --rest, --wasm and /graph/ [default: localhost:12736]
  --name NAME, -n NAME   Name of this relay
  --version, -v          Print version and exit
  --acl-api-key ACL-API-KEY
                         List of allowed API keys (repeatable) [env: AM_RELAY_ACL_API_KEY]
  --acl-mach-id ACL-MACH-ID
                         List of allowed machine IDs (repeatable) [env: AM_RELAY_ACL_MACH_ID]
  --acl-ws-origin ACL-WS-ORIGIN
                         List of allowed WebSocket origins (repeatable) [env: AM_RELAY_ACL_WS_ORIGIN]
  --arpc-to-dbg          aRPC to am-dbg telemetry proxy (remote schema sync)
  --arpc-to-dbg-dbg-addr ARPC-TO-DBG-DBG-ADDR
                         Address of the am-dbg server
  --arpc-to-dbg-rpc-addr ARPC-TO-DBG-RPC-ADDR
                         Address of the aRPC server to connect to
  --dbg                  Rotate dbg protocol with fragmented dump files
  --dbg-fwd-addr DBG-FWD-ADDR
                         Address of an RPC server to forward data to (repeatable)
  --dbg-fwd-replay-max DBG-FWD-REPLAY-MAX
                         Max number of recent tx msgs kept for replay [default: 100]
  --dbg-interval-duration DBG-INTERVAL-DURATION
                         Amount of human time to create a dump file [default: 24h]
  --dbg-interval-tx DBG-INTERVAL-TX
                         Amount of transitions to create a dump file [default: 10000]
  --dbg-listen-addr DBG-LISTEN-ADDR
                         Listen address for the rotated dbg RPC server [default: localhost:12732]
  --dbg-output DBG-OUTPUT
                         Output file base name [default: am-dbg-dump]
  --dbg-output-clients   Write a plain text client list into clients.txt inside --dir
  --dbg-output-mach      Export serialized machines as YAML into dir/machs/id.yml [default: true]
  --graph                Run a NetworkGraph over UDP
  --graph-addr GRAPH-ADDR
                         Listen address for the NetworkGraph (UDP) [default: localhost:12735]
  --graph-db             Expose the GQL DB graph at /graph/ (implies --graph)
  --graph-hist           Expose the SQL history graph at /graph/ (implies --graph)
  --graph-hist-shards GRAPH-HIST-SHARDS
                         Number of history SQLite shards [default: 1]
  --graph-id GRAPH-ID    NetworkGraph cipher send ID (0-255, unique per peer) [default: 0]
  --graph-key GRAPH-KEY  Pre-shared key for NetworkGraph UDP encryption (hex, 32 bytes)
  --graph-peer GRAPH-PEER
                         NetworkGraph peer addresses to emit to (repeatable)
  --rest                 Expose state machines at /rest/ on --http-addr
  --grpc                 Expose state machines over the gRPC API
  --grpc-addr GRPC-ADDR  Listen address for the gRPC API [default: localhost:12737]
  --wasm                 WebSockets to local TCP listeners for WASM (uses --http-addr)
  --wasm-static-dir WASM-STATIC-DIR
                         Directory with static files to serve (optional)
  --help, -h             display this help and exit
```

All flags can be combined, eg:

```bash
am-relay --dbg --wasm --arpc-to-dbg \
  --rest --grpc --graph --graph-db --graph-hist
```

ACL flags are repeatable, and env vars are comma-separated. Slice values from
env and flags are combined:

```bash
AM_RELAY_ACL_MACH_ID=relay,browser-1 \
AM_RELAY_ACL_API_KEY=secret-1,secret-2 \
AM_RELAY_ACL_WS_ORIGIN=http://localhost:8080 \
  am-relay --rest --graph
```

### `dbg` protocol rotation

`$ am-relay --dbg --help`

```text
Options:
  --dbg-listen-addr DBG-LISTEN-ADDR
                         Listen address for the rotated dbg RPC server [default: localhost:12732]
  --dbg-fwd-addr DBG-FWD-ADDR
                         Address of an RPC server to forward data to (repeatable)
  --dbg-fwd-replay-max DBG-FWD-REPLAY-MAX
                         Max number of recent tx msgs kept for replay [default: 100]
  --dbg-interval-tx DBG-INTERVAL-TX
                         Amount of transitions to create a dump file [default: 10000]
  --dbg-interval-duration DBG-INTERVAL-DURATION
                         Amount of human time to create a dump file [default: 24h]
  --dbg-output DBG-OUTPUT
                         Output file base name [default: am-dbg-dump]
  --dbg-output-mach      Export serialized machines as YAML into dir/machs/id.yml [default: true]
  --dbg-output-clients   Write a plain text client list into clients.txt inside --dir
```

### Convert history to am-dbg

Convert a GORM history SQLite database into an am-dbg dump:

```bash
am-relay convert history-to-dbg --in history.sqlite --out dump.gob.br
```

Open the result with:

```bash
am-dbg --import-data dump.gob.br
```

History records contain machine time, transition metadata, called states, and
arguments. Fields unavailable in history (log entries, transition steps, queue
tokens, groups, tags) are left empty.

### Relay of WebAssembly

`$ am-relay --wasm --help`

```text
Options:
  --http-addr HTTP-ADDR  Relay HTTP listen address for --rest, --wasm and /graph/ [default: localhost:12736]
  --wasm-static-dir WASM-STATIC-DIR
                         Directory with static files to serve (optional)
```

WASM relay is also usable as a library - this allows passing the connection directly to aRPC clients and servers within
the same process.

```go
import (
    amrelay "github.com/pancsta/asyncmachine-go/tools/relay"
    amrelayt "github.com/pancsta/asyncmachine-go/tools/relay/types"
)

// ...

relay, err := amrelay.New(ctx, amrelayt.CliArgs{
    Name:   "wasm-demo",
    Debug:  true,
    Parent: fooMach,
    Wasm: &amrelayt.ArgsWasm{
        ListenAddr: example.EnvRelayHttpAddr,
        StaticDir:  "./client",
        ReplAddrDir: "tmp",
        TunnelMatchers: []amrelayt.TunnelMatcher{{
            Id:        regexp.MustCompile("^browser-bar-"),
            NewClient: newClient,
        }},
        DialMatchers: []amrelayt.DialMatcher{{
            Id: regexp.MustCompile("^browser-foo-"),
            NewServer: func(ctx context.Context, id string, conn net.Conn) (*arpc.Server, error) {
                return mux.NewServer(nil, id, conn)
            },
        }},
    },
})
if err != nil {
    panic(err)
}
relay.Start(nil)
```

## Graphs and APIs

`am-relay` can run a NetworkGraph (`--graph`) and optionally expose a GQL DB
graph (`--graph-db`) and a sharded SQL history graph (`--graph-hist`) over its
HTTP API at `/graph/`, next to JSON REST at `/rest/` and gRPC (`--grpc`).

```bash
am-relay --rest --grpc --graph --graph-db --graph-hist
```

- REST: `http://localhost:12736/rest/`
  - `GET|POST /rest/mach`
  - `GET|POST /rest/mach/{id}`
  - `POST /rest/mach/{id}/wait`
  - `POST /rest/dispose/{id}`
- NetworkGraph: `udp://localhost:12735`
- Graph HTTP: `http://localhost:12736/graph/`
  - `POST /graph/query` raw GQL
  - `GET /graph/machine?id=X`
  - `GET /graph/history?id=X&action=...`
  - `GET /graph/ws` WebSocket
- gRPC: `localhost:12737`
- History shards: `am-relay/history/hist-N.sqlite` (`--graph-hist-shards`)

All output goes under `--dir` (default `am-relay`): `dbg/`, `repl/`, and
`history/` subdirectories.

`--http-addr` is the single relay HTTP listener shared by `--rest`, `--wasm`
and the graph endpoints (`/rest/`, `/graph/`). gRPC keeps its own
`--grpc-addr`. Encrypted graphs use `--graph-key <64 hex chars>` and a unique
`--graph-id <0-255>` per peer.

## monorepo

- [`/examples/wasm`](/examples/wasm)
- [`/pkg/rpc`](/pkg/rpc)

[Go back to the monorepo root](/README.md) to continue reading.
