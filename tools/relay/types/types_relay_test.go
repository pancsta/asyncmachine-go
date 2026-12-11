package types

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/alexflint/go-arg"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestResolveCLI(t *testing.T) {
	a := &CliArgs{
		Dir:             "base",
		DbgEnable:       true,
		DbgListenAddr:   "localhost:1",
		DbgFwdAddrs:     []string{"a", "b"},
		DbgFwdReplayMax: 5,
		DbgIntervalTx:   7,
		DbgIntervalTime: time.Minute,
		DbgOutput:       "out",
		DbgOutputMach:   true,

		WasmEnable:    true,
		HttpAddr:      "localhost:2",
		WasmStaticDir: "static",

		ArpcToDbgEnable:  true,
		ArpcToDbgRpcAddr: "rpc",
		ArpcToDbgDbgAddr: "dbg",

		GraphHist: true,
	}

	assert.True(t, a.AnyEnabled())
	a.ResolveCLI()

	assert.Equal(t, "localhost:1", a.RotateDbg.ListenAddr)
	assert.Equal(t, []string{"a", "b"}, a.RotateDbg.FwdAddrs)
	assert.Equal(t, 5, a.RotateDbg.FwdReplayMax)
	assert.Equal(t, 7, a.RotateDbg.IntervalTx)
	assert.Equal(t, time.Minute, a.RotateDbg.IntervalTime)
	assert.Equal(t, "out", a.RotateDbg.Filename)
	assert.Equal(t, filepath.Join("base", "dbg"), a.RotateDbg.Dir)
	assert.True(t, a.RotateDbg.OutputMach)

	// --http-addr is shared with --wasm
	assert.Equal(t, "localhost:2", a.Wasm.ListenAddr)
	assert.Equal(t, "static", a.Wasm.StaticDir)
	assert.Equal(t, filepath.Join("base", "repl"), a.Wasm.ReplAddrDir)

	assert.Equal(t, "rpc", a.ArpcToDbg.RpcAddr)
	assert.Equal(t, "dbg", a.ArpcToDbg.DbgAddr)
	assert.NotNil(t, a.Graph)
	assert.True(t, a.Graph.Hist)
	assert.Equal(t, filepath.Join("base", "history"), a.Graph.HistDir)
}

func TestACLEnv(t *testing.T) {
	t.Setenv("AM_RELAY_ACL_MACH_ID", "a,b")
	t.Setenv("AM_RELAY_ACL_API_KEY", "k1,k2")
	t.Setenv("AM_RELAY_ACL_WS_ORIGIN", "http://a,http://b")

	var a CliArgs
	p, err := arg.NewParser(arg.Config{}, &a)
	require.NoError(t, err)
	require.NoError(t, p.Parse([]string{}))
	assert.Equal(t, []string{"a", "b"}, a.AllowedIds)
	assert.Equal(t, []string{"k1", "k2"}, a.AllowedPubKeys)
	assert.Equal(t, []string{"http://a", "http://b"}, a.AllowedWebsocketOrigins)

	// CLI flags append to env values for slices
	var b CliArgs
	p, err = arg.NewParser(arg.Config{}, &b)
	require.NoError(t, err)
	require.NoError(t, p.Parse([]string{"--acl-mach-id", "c"}))
	assert.Equal(t, []string{"a", "b", "c"}, b.AllowedIds)
	assert.Equal(t, []string{"k1", "k2"}, b.AllowedPubKeys)
	assert.Equal(t, []string{"http://a", "http://b"}, b.AllowedWebsocketOrigins)
}

func TestAnyEnabled(t *testing.T) {
	assert.False(t, (&CliArgs{}).AnyEnabled())

	assert.True(t, (&CliArgs{Rest: true}).AnyEnabled())
	assert.True(t, (&CliArgs{Grpc: true}).AnyEnabled())
	assert.True(t, (&CliArgs{GraphEnable: true}).AnyEnabled())
	assert.True(t, (&CliArgs{Graph: &ArgsGraph{}}).AnyEnabled())
	assert.True(t, (&CliArgs{GraphDb: true}).AnyEnabled())
	assert.True(t, (&CliArgs{GraphHist: true}).AnyEnabled())
	assert.True(t, (&CliArgs{Wasm: &ArgsWasm{}}).AnyEnabled())
	assert.True(t, (&CliArgs{RotateDbg: &ArgsRotateDbg{}}).AnyEnabled())
	assert.True(t, (&CliArgs{ArpcToDbg: &ArgsArpcToDbg{}}).AnyEnabled())
	assert.True(t, (&CliArgs{Convert: &ArgsConvert{}}).AnyEnabled())
}
