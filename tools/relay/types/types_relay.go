package types

import (
	"context"
	"encoding/gob"
	"net"
	"path/filepath"
	"regexp"
	"time"

	am "github.com/pancsta/asyncmachine-go/pkg/machine"
	arpc "github.com/pancsta/asyncmachine-go/pkg/rpc"
)

const (
	CmdRotateDbg = "rotate-dbg"
	CmdArpcToDbg = "arpc-to-dbg"
)

type OutputFunc func(msg string, args ...any)

// nolint:lll
type CliArgs struct {
	// general

	Debug    bool         `arg:"--debug" help:"Enable debugging for asyncmachine"`
	Dir      string       `arg:"--dir" default:"am-relay" help:"Base directory for dbg dumps, REPL addr files, and history shards"`
	HttpAddr string       `arg:"--http-addr" default:"localhost:12736" help:"Relay HTTP listen address for --rest, --wasm and --graph"`
	Name     string       `arg:"-n,--name" help:"Name of this relay"`
	Version  bool         `arg:"-v,--version" help:"Print version and exit"`
	Convert  *ArgsConvert `arg:"subcommand:convert" help:"Convert data formats"`

	// acl

	AllowedPubKeys          []string `arg:"--acl-api-key,separate,env:AM_RELAY_ACL_API_KEY" help:"List of allowed API keys (repeatable)"`
	AllowedIds              []string `arg:"--acl-mach-id,separate,env:AM_RELAY_ACL_MACH_ID" help:"List of allowed machine IDs (repeatable)"`
	AllowedWebsocketOrigins []string `arg:"--acl-ws-origin,separate,env:AM_RELAY_ACL_WS_ORIGIN" help:"List of allowed WebSocket origins (repeatable)"`

	// arpc-to-dbg

	ArpcToDbgEnable  bool   `arg:"--arpc-to-dbg" help:"aRPC to am-dbg telemetry proxy (remote schema sync)"`
	ArpcToDbgDbgAddr string `arg:"--arpc-to-dbg-dbg-addr" help:"Address of the am-dbg server"`
	ArpcToDbgRpcAddr string `arg:"--arpc-to-dbg-rpc-addr" help:"Address of the aRPC server to connect to"`

	// dbg

	DbgEnable        bool          `arg:"--dbg" help:"Rotate dbg protocol with fragmented dump files"`
	DbgFwdAddrs      []string      `arg:"--dbg-fwd-addr,separate" help:"Address of an RPC server to forward data to (repeatable)"`
	DbgFwdReplayMax  int           `arg:"--dbg-fwd-replay-max" default:"100" help:"Max number of recent tx msgs kept for replay to (re)connected fwd targets"`
	DbgIntervalTime  time.Duration `arg:"--dbg-interval-duration" default:"24h" help:"Amount of human time to create a dump file"`
	DbgIntervalTx    int           `arg:"--dbg-interval-tx" default:"10000" help:"Amount of transitions to create a dump file"`
	DbgListenAddr    string        `arg:"--dbg-listen-addr" default:"localhost:12732" help:"Listen address for the rotated dbg RPC server"`
	DbgOutput        string        `arg:"--dbg-output" default:"am-dbg-dump" help:"Output file base name"`
	DbgOutputClients bool          `arg:"--dbg-output-clients" help:"Write a plain text client list into clients.txt inside --dir"`
	DbgOutputMach    bool          `arg:"--dbg-output-mach" default:"true" help:"Export serialized machines as YAML into dir/machs/id.yml"`

	// graph

	GraphEnable     bool     `arg:"--graph" help:"Run a NetworkGraph over UDP"`
	GraphAddr       string   `arg:"--graph-addr" default:"localhost:12735" help:"Listen address for the NetworkGraph (UDP)"`
	GraphDb         bool     `arg:"--graph-db" help:"Expose the GQL DB graph over the relay HTTP API at /graph/ (implies --graph)"`
	GraphHist       bool     `arg:"--graph-hist" help:"Expose the SQL history graph over the relay HTTP API at /graph/ (implies --graph)"`
	GraphHistShards int      `arg:"--graph-hist-shards" default:"1" help:"Number of history SQLite shards"`
	GraphId         uint8    `arg:"--graph-id" default:"0" help:"NetworkGraph cipher send ID (0-255, unique per peer)"`
	GraphKey        string   `arg:"--graph-key" help:"Pre-shared key for NetworkGraph UDP encryption (hex, 32 bytes)"`
	GraphPeers      []string `arg:"--graph-peer,separate" help:"NetworkGraph peer addresses to emit to (repeatable)"`

	// rest+grpc

	Rest     bool   `arg:"--rest" help:"Expose state machines at /rest/ on --http-addr"`
	Grpc     bool   `arg:"--grpc" help:"Expose state machines over the gRPC API"`
	GrpcAddr string `arg:"--grpc-addr" default:"localhost:12737" help:"Listen address for the gRPC API"`

	// wasm

	WasmEnable    bool   `arg:"--wasm" help:"WebSockets to local TCP listeners for WASM (uses --http-addr)"`
	WasmStaticDir string `arg:"--wasm-static-dir" help:"Directory with static files to serve (optional)"`

	// wireguard

	WireGuardConfigs []string `arg:"--wireguard,separate" placeholder:"CONFIG" help:"WireGuard config files (wg-quick format), first is primary and the rest are fallbacks"`

	// internal

	RotateDbg *ArgsRotateDbg `arg:"-"`
	Wasm      *ArgsWasm      `arg:"-"`
	ArpcToDbg *ArgsArpcToDbg `arg:"-"`
	Graph     *ArgsGraph     `arg:"-"`
	Wg        *ArgsWireGuard `arg:"-"`
	Output    OutputFunc     `arg:"-"`
	Parent    am.Api         `arg:"-"`
	// Machines exposed via --rest. Defaults to the relay machine.
	RestMachs []am.Api `arg:"-"`
}

// ArgsConvert groups data conversion subcommands.
type ArgsConvert struct {
	// nolint:lll
	HistoryToDbg *ArgsHistoryToDbg `arg:"subcommand:history-to-dbg" help:"Convert a GORM history DB to an am-dbg dump"`
}

// ArgsHistoryToDbg converts a GORM history SQLite DB into an am-dbg dump.
type ArgsHistoryToDbg struct {
	In  string `arg:"--in,required" help:"Input SQLite history database"`
	Out string `arg:"--out,required" help:"Output am-dbg dump (.gob.br)"`
}

// ArgsGraph configures a NetworkGraph and its optional DB and history graphs.
type ArgsGraph struct {
	Addr       string
	Peers      []string
	Key        string
	Id         uint8
	Db         bool
	Hist       bool
	HistShards int
	HistDir    string
}

// ResolveCLI translates the inline CLI flags into the programmatic args.
func (a *CliArgs) ResolveCLI() {
	if a.DbgEnable {
		a.RotateDbg = &ArgsRotateDbg{
			ListenAddr:    a.DbgListenAddr,
			FwdAddrs:      a.DbgFwdAddrs,
			FwdReplayMax:  a.DbgFwdReplayMax,
			IntervalTx:    a.DbgIntervalTx,
			IntervalTime:  a.DbgIntervalTime,
			Filename:      a.DbgOutput,
			Dir:           filepath.Join(a.Dir, "dbg"),
			OutputMach:    a.DbgOutputMach,
			OutputClients: a.DbgOutputClients,
		}
	}
	if a.WasmEnable {
		a.Wasm = &ArgsWasm{
			ListenAddr:  a.HttpAddr,
			StaticDir:   a.WasmStaticDir,
			ReplAddrDir: filepath.Join(a.Dir, "repl"),
		}
	}
	if a.GraphEnable || a.GraphDb || a.GraphHist {
		a.Graph = &ArgsGraph{
			Addr:       a.GraphAddr,
			Peers:      a.GraphPeers,
			Key:        a.GraphKey,
			Id:         a.GraphId,
			Db:         a.GraphDb,
			Hist:       a.GraphHist,
			HistShards: a.GraphHistShards,
			HistDir:    filepath.Join(a.Dir, "history"),
		}
	}
	if a.ArpcToDbgEnable {
		a.ArpcToDbg = &ArgsArpcToDbg{
			RpcAddr: a.ArpcToDbgRpcAddr,
			DbgAddr: a.ArpcToDbgDbgAddr,
		}
	}
	if len(a.WireGuardConfigs) > 0 {
		a.Wg = &ArgsWireGuard{
			ConfigFiles: a.WireGuardConfigs,
		}
	}
}

// AnyEnabled returns true if at least one relay feature is enabled.
func (a *CliArgs) AnyEnabled() bool {
	return a.RotateDbg != nil || a.Wasm != nil || a.ArpcToDbg != nil ||
		a.Convert != nil || a.Wg != nil ||
		a.DbgEnable || a.WasmEnable || a.ArpcToDbgEnable ||
		a.Rest || a.Grpc || a.GraphEnable || a.GraphDb || a.GraphHist ||
		len(a.WireGuardConfigs) > 0 || a.Graph != nil
}

// ArgsWireGuard configures an in-process userspace WireGuard endpoint.
type ArgsWireGuard struct {
	// ConfigFiles are wg-quick configs - the first is the primary one, the rest
	// are fallbacks. Only one endpoint is active at a time.
	ConfigFiles []string
	// EndpointTimeout is the initial handshake timeout. Default 10s.
	EndpointTimeout time.Duration
	// DeadTimeout is the no-handshake timeout of an established tunnel.
	// Default 3m.
	DeadTimeout time.Duration
}

// ArgsRotateDbg converts dbg dumps to other formats / versions.
// am-relay convert-dbg am-dbg-dump.gob.br -o am-vis
// nolint:lll
type ArgsRotateDbg struct {
	ListenAddr   string        `arg:"-l,--listen-addr" default:"localhost:12732" help:"Listen address for the RPC server"`
	FwdAddrs     []string      `arg:"-f,--fwd-addr,separate" help:"Address of an RPC server to forward data to (repeatable)"`
	FwdReplayMax int           `arg:"--fwd-replay-max" default:"100" help:"Max number of recent tx msgs kept for replay to (re)connected fwd targets"`
	IntervalTx   int           `arg:"--interval-tx" default:"10000" help:"Amount of transitions to create a dump file"`
	IntervalTime time.Duration `arg:"--interval-duration" default:"24h" help:"Amount of human time to create a dump file"`
	// TODO max file size
	Filename      string `arg:"-o,--output" default:"am-dbg-dump" help:"Output file base name"`
	Dir           string `arg:"-d,--dir" default:"." help:"Output directory"`
	OutputMach    bool   `arg:"--output-mach" default:"true" help:"Export serialized machines as YAML into dir/machs/id.yml and dir/machs/id.schema.yml"`
	OutputClients bool   `arg:"--output-clients" help:"Write a plain text client list into clients.txt inside --dir"`
}

// ArgsArpcToDbg proxies an aRPC NetMach's telemetry to am-dbg.
// am-relay arpc-to-dbg RPC_ADDR DBG_ADDR
// nolint:lll
type ArgsArpcToDbg struct {
	RpcAddr string `arg:"positional,required" help:"Address of the aRPC server to connect to"`
	DbgAddr string `arg:"positional,required" help:"Address of the am-dbg server"`
}

// ArgsWasm
// nolint:lll
type ArgsWasm struct {
	ListenAddr  string `arg:"-l,--listen-addr" default:"localhost:12733" help:"Listen address for HTTP server"`
	StaticDir   string `arg:"-s,--static-dir" help:"Directory with static files to serve (optional)"`
	ReplAddrDir string `arg:"-r,--repl-addr-dir" help:"Directory for creating tunneled REPLs' addr files (optional)"`
	// Match incoming tunnels by mach IDs and pass directly to new RPC clients
	TunnelMatchers []TunnelMatcher `arg:"-"`
	// Match incoming TCP dials by mach IDs and pass directly to new RPC servers
	DialMatchers []DialMatcher `arg:"-"`
}

type DialMatcher struct {
	Id        *regexp.Regexp
	NewServer NewServerFunc
}

type NewServerFunc func(
	ctx context.Context, id string, conn net.Conn,
) (*arpc.Server, error)

type TunnelMatcher struct {
	Id        *regexp.Regexp
	NewClient NewClientFunc
}

type NewClientFunc func(
	ctx context.Context, id string, conn net.Conn,
) (*arpc.Client, error)

// ///// ///// /////

// ///// ARGS

// ///// ///// /////

const APrefix = "relay"

type Args struct {
	am.ArgsBase `json:"-"`
}

func (Args) ArgsPrefix() string {
	return APrefix
}

// ----- TODO per-state args

// A is a struct for node arguments. It's a typesafe alternative to [am.A].
type A struct {
	Args `json:"-"`

	Id         string `log:"id"`
	Addr       string `log:"addr"`
	RemoteAddr string `log:"remote_addr"`

	// non-rpc fields

	Conn net.Conn
}

// ARpc is a subset of A, that can be passed over RPC.
type ARpc struct {
	Args `json:"-"`

	Id   string `log:"id"`
	Addr string `log:"addr"`
}

// ----- RPC boilerplate

func init() {
	for _, arg := range ArgsRpc {
		gob.Register(arg)
	}
}

// ArgsRpc will be available in the REPL.
var ArgsRpc = []am.ArgsApi{ARpc{}}
