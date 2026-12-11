package debugger

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/gdamore/tcell/v2"
	"github.com/mark3labs/mcp-go/mcp"
	"github.com/pancsta/cview"
	"github.com/pancsta/livepage"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"

	am "github.com/pancsta/asyncmachine-go/pkg/machine"
	"github.com/pancsta/asyncmachine-go/pkg/telemetry/dbg"
	"github.com/pancsta/asyncmachine-go/tools/debugger/server"
	"github.com/pancsta/asyncmachine-go/tools/debugger/states"
	"github.com/pancsta/asyncmachine-go/tools/debugger/types"
)

func TestMarkerToggle(t *testing.T) {
	c := server.NewClient("connId", &dbg.DbgMsgStruct{ID: "mach-1"})

	assert.False(t, c.TxIsMarked("tx-0"))
	c.TxMark("tx-0", true)
	assert.True(t, c.TxIsMarked("tx-0"))
	c.TxMark("tx-0", false)
	assert.False(t, c.TxIsMarked("tx-0"))
}

func TestFilterErrs(t *testing.T) {
	c := &Client{
		Client: server.NewClient("connId", &dbg.DbgMsgStruct{ID: "mach-1"}),
	}
	c.MsgTxs = []*dbg.DbgMsgTx{
		{CalledStates: am.S{"ErrFoo"}, Accepted: true},
		{CalledStates: am.S{"WarnBar"}, Accepted: true},
		{CalledStates: am.S{"Foo"}, Accepted: true},
		{CalledStates: am.S{"ErrFoo", "Foo"}, Accepted: true},
	}
	c.MsgTxsParsed = make([]*types.MsgTxParsed, len(c.MsgTxs))
	for i := range c.MsgTxsParsed {
		c.MsgTxsParsed[i] = &types.MsgTxParsed{}
	}

	d := &Debugger{}
	filter := &types.Filters{SkipErrs: true}
	assert.False(t, d.hFilterTx(c, 0, filter), "Err* only")
	assert.False(t, d.hFilterTx(c, 1, filter), "Warn* only")
	assert.True(t, d.hFilterTx(c, 2, filter), "regular state")
	assert.True(t, d.hFilterTx(c, 3, filter), "Err* with other states")
	assert.True(t, d.hFilterTx(c, 0, &types.Filters{}), "filter disabled")
}

func TestFastJumpFiltered(t *testing.T) {
	newJumpClient := func(n int) *Client {
		c := &Client{
			Client: server.NewClient("connId", &dbg.DbgMsgStruct{
				ID:          "mach-1",
				StatesIndex: am.S{"Foo"},
			}),
		}
		for i := range n {
			// every 2nd tx canceled
			c.MsgTxs = append(c.MsgTxs, &dbg.DbgMsgTx{
				MachineID:    "mach-1",
				CalledStates: am.S{"Foo"},
				Accepted:     i%2 == 0,
			})
		}
		c.MsgTxsParsed = make([]*types.MsgTxParsed, n)
		for i := range c.MsgTxsParsed {
			c.MsgTxsParsed[i] = &types.MsgTxParsed{}
		}

		return c
	}

	d := &Debugger{
		Mach: am.New(nil, states.DebuggerSchema, nil),
		C:    newJumpClient(120),
	}

	// no filters
	require.False(t, d.hFiltersActive())
	d.C.CursorTx1 = 1
	assert.Equal(t, 51, d.hFastJumpCursor1(false))
	d.C.CursorTx1 = 0
	assert.Equal(t, 50, d.hFastJumpCursor1(false))
	d.C.CursorTx1 = 20
	assert.Equal(t, 0, d.hFastJumpCursor1(true))

	// filter out canceled txs (every 2nd one)
	d.Mach.Add1(states.DebuggerStates.FilterCanceledTx, nil)
	d.hFilterClientTxs()
	require.True(t, d.hFiltersActive())
	require.Len(t, d.C.MsgTxsFiltered, 60)

	// jump by 50 visible txs, not 50 raw ones
	d.C.CursorTx1 = 1
	assert.Equal(t, 101, d.hFastJumpCursor1(false))
	d.C.CursorTx1 = 101
	assert.Equal(t, 1, d.hFastJumpCursor1(true))
	d.C.CursorTx1 = 101
	assert.Equal(t, 119, d.hFastJumpCursor1(false))
	d.C.CursorTx1 = 119
	assert.Equal(t, 19, d.hFastJumpCursor1(true))
	d.C.CursorTx1 = 0
	assert.Equal(t, 99, d.hFastJumpCursor1(false))
}

func TestFilterOutStates(t *testing.T) {
	c := newClient("connId", &dbg.DbgMsgStruct{
		ID:          "mach-1",
		StatesIndex: am.S{"Foo", "Bar", "ErrFoo"},
	})
	c.MsgSchemaParsed = &types.MsgSchemaParsed{
		Groups: map[string]am.S{"g": {"Foo", "ErrFoo"}},
	}
	d := &Debugger{}

	// no filter
	assert.Equal(t, am.S{"Foo", "Bar", "ErrFoo"}, d.hGroupStates(c))

	// filter out, case-insensitive
	re, err := regexp.Compile("(?i)^err")
	require.NoError(t, err)
	d.filterOut.Store(re)
	assert.Equal(t, am.S{"Foo", "Bar"}, d.hGroupStates(c))

	// filter is part of the selected group
	c.SelectedGroup = "g"
	assert.Equal(t, am.S{"Foo"}, d.hGroupStates(c))

	// group without filter
	d.filterOut.Store(nil)
	assert.Equal(t, am.S{"Foo", "ErrFoo"}, d.hGroupStates(c))
}

func TestLogReaderEval(t *testing.T) {
	c := newClient("connId", &dbg.DbgMsgStruct{ID: "mach-1"})
	tx := &dbg.DbgMsgTx{ID: "tx-1"}

	// evals are not stored as reader entries
	d := &Debugger{}
	d.hParseMsgReader(c, &am.LogEntry{Text: "[eval] fooEval"}, nil, tx)
	assert.Empty(t, c.LogReader["tx-1"])

	u := &logReaderUpdate{
		c: c,
		tx: &dbg.DbgMsgTx{
			PreLogEntries: []*am.LogEntry{{Text: "[eval] fooEval"}},
			LogEntries:    []*am.LogEntry{{Text: "[eval:timeout] barEval"}},
		},
	}
	u.buildEvals()
	require.NotNil(t, u.parentEval)
	nodes := u.parentEval.GetChildren()
	require.Len(t, nodes, 2)
	assert.Contains(t, nodes[0].GetText(), "eval")
	assert.Contains(t, nodes[0].GetText(), "fooEval")
	assert.Contains(t, nodes[1].GetText(), "eval:timeout")
	assert.Contains(t, nodes[1].GetText(), "barEval")
}

func TestLogReaderGroup(t *testing.T) {
	c := newClient("connId", &dbg.DbgMsgStruct{
		ID:          "mach-1",
		StatesIndex: am.S{"Foo", "Bar"},
	})
	inIdx := c.AddReaderEntry("tx-1", &types.LogReaderEntry{
		Kind:      types.LogReaderCtx,
		States:    c.StatesToIndexes(am.S{"Foo"}),
		CreatedAt: 1,
	})
	outIdx := c.AddReaderEntry("tx-1", &types.LogReaderEntry{
		Kind:      types.LogReaderCtx,
		States:    c.StatesToIndexes(am.S{"Bar"}),
		CreatedAt: 1,
	})
	evalIdx := c.AddReaderEntry("tx-1", &types.LogReaderEntry{
		Kind:      types.LogReaderWhenQueue,
		QueueTick: 1,
	})

	u := &logReaderUpdate{
		d:           &Debugger{},
		c:           c,
		statesIndex: c.MsgStruct.StatesIndex,
		groupStates: am.S{"Foo"},
	}
	require.NoError(t, u.buildParsedEntry(&types.LogReaderEntryPtr{
		TxId: "tx-1", EntryIdx: inIdx,
	}))
	require.NotNil(t, u.parentCtx)
	assert.Len(t, u.parentCtx.GetChildren(), 1)

	require.NoError(t, u.buildParsedEntry(&types.LogReaderEntryPtr{
		TxId: "tx-1", EntryIdx: outIdx,
	}))
	assert.Len(t, u.parentCtx.GetChildren(), 1)

	// stateless entries are not group-specific
	require.NoError(t, u.buildParsedEntry(&types.LogReaderEntryPtr{
		TxId: "tx-1", EntryIdx: evalIdx,
	}))
	require.NotNil(t, u.parentWhenQueue)
	assert.Len(t, u.parentWhenQueue.GetChildren(), 1)
}

func TestMarkersExportImport(t *testing.T) {
	tempDir := t.TempDir()

	d := &Debugger{
		params: types.Params{
			OutputDir: tempDir,
		},
		Clients: make(map[string]*Client),
		Mach:    am.New(nil, states.DebuggerSchema, nil),
	}

	t0 := time.Now()
	t1 := t0.Add(time.Second)

	client := &Client{
		Client: server.NewClient("connId", &dbg.DbgMsgStruct{
			ID: "test-mach",
		}),
	}
	client.MsgTxs = []*dbg.DbgMsgTx{
		{MachineID: "test-mach", ID: "tx-0", Time: &t0},
		{MachineID: "test-mach", ID: "tx-1", Time: &t1},
	}
	client.Markers = map[string]struct{}{
		"tx-1": {},
	}

	d.C = client
	d.Clients[client.Id] = client

	// export
	filename := "test-markers-export"
	d.hExportData(filename, false)

	// verify file exists
	gobPath := filepath.Join(tempDir, filename+".gob.br")
	_, err := os.Stat(gobPath)
	require.NoError(t, err)

	// import to new debugger instance
	dImport := &Debugger{
		Clients: make(map[string]*Client),
		Mach:    am.New(nil, states.DebuggerSchema, nil),
	}
	dImport.hImportData(gobPath)

	require.Contains(t, dImport.Clients, "test-mach")
	imported := dImport.Clients["test-mach"]
	assert.True(t, imported.TxIsMarked("tx-1"))
	assert.False(t, imported.TxIsMarked("tx-0"))
}

func TestTimelineMarkersUI(t *testing.T) {
	d := &Debugger{
		Clients: make(map[string]*Client),
		Mach:    am.New(nil, states.DebuggerSchema, nil),
	}
	d.hInitTimelineTx()
	d.hInitTimelineMarkers()

	t0 := time.Now()
	t1 := t0.Add(time.Second)

	c := &Client{
		Client: &server.Client{
			Id: "mach-1",
			Exportable: &server.Exportable{
				MsgStruct: &dbg.DbgMsgStruct{ID: "mach-1", StatesIndex: am.S{"A"}},
				MsgTxs: []*dbg.DbgMsgTx{
					{MachineID: "mach-1", ID: "tx0", Time: &t0},
					{MachineID: "mach-1", ID: "tx1", Time: &t1},
				},
				Markers: map[string]struct{}{
					"tx1": {},
				},
			},
		},
		CursorTx1: 2,
	}

	d.Clients[c.Id] = c
	d.C = c

	d.hUpdateTimelineTx()
	d.hBuildMarkersIndex()
	d.hUpdateTimelineMarker()

	assert.Equal(t, 1, d.timelineMarkers.GetMax())
	assert.Equal(t, 0, d.timelineMarkers.GetProgress())
	assert.Contains(t, d.timelineMarkers.GetTitle(), "Marker 1 / 1")
}

func TestExportMach(t *testing.T) {
	tempDir := t.TempDir()

	d := &Debugger{
		params: types.Params{
			OutputDir:  tempDir,
			OutputMach: true,
		},
		Clients: make(map[string]*Client),
	}

	err := d.hInitMachFile()
	require.NoError(t, err)
	defer func() { _ = d.hCloseMachFile() }()

	stateNames := am.S{"Foo", "Bar", "Baz"}
	schema := am.Schema{
		"Foo": {
			Auto: true,
			Add:  am.S{"Bar"},
		},
	}
	client := &Client{
		Client: &server.Client{
			Id: "test-mach",
			Exportable: &server.Exportable{
				MsgStruct: &dbg.DbgMsgStruct{
					ID:          "test-mach",
					StatesIndex: stateNames,
					States:      schema,
				},
				MsgTxs: []*dbg.DbgMsgTx{
					{
						MachineID: "test-mach",
						ID:        "tx-0",
						Clocks:    am.Time{1, 0, 0},
						QueueTick: 10,
					},
					{
						MachineID: "test-mach",
						ID:        "tx-1",
						Clocks:    am.Time{1, 2, 0},
						QueueTick: 25,
					},
				},
			},
		},
		CursorTx1: 2,
	}

	d.C = client
	d.Clients[client.Id] = client

	err = d.hExportMach()
	require.NoError(t, err)

	content, err := os.ReadFile(filepath.Join(tempDir, "mach.yml"))
	require.NoError(t, err)
	assert.NotEmpty(t, content)

	var ser am.Serialized
	err = yaml.Unmarshal(content, &ser)
	require.NoError(t, err)

	assert.Equal(t, "test-mach", ser.ID)
	assert.Equal(t, stateNames, ser.StateNames)
	assert.Equal(t, am.Time{1, 2, 0}, ser.Time)
	assert.Equal(t, uint64(25), ser.QueueTick)
	assert.Equal(t, uint32(1), ser.MachineTick)

	// schema.yml
	schemaContent, err := os.ReadFile(filepath.Join(tempDir, "schema.yml"))
	require.NoError(t, err)
	assert.NotEmpty(t, schemaContent)

	var gotSchema am.Schema
	err = yaml.Unmarshal(schemaContent, &gotSchema)
	require.NoError(t, err)
	assert.Equal(t, schema, gotSchema)
}

func TestOutputStackTrace(t *testing.T) {
	tempDir := t.TempDir()

	d := &Debugger{
		params: types.Params{
			OutputDir:        tempDir,
			OutputStackTrace: true,
		},
		Clients: make(map[string]*Client),
	}

	err := d.hInitStackTraceFile()
	require.NoError(t, err)
	defer func() { _ = d.hCloseStackTraceFile() }()

	trace := "goroutine 1 [running]:\nmain.main()"
	client := &Client{
		Client: &server.Client{
			Id: "test-mach",
			Exportable: &server.Exportable{
				MsgStruct: &dbg.DbgMsgStruct{
					ID:          "test-mach",
					StatesIndex: am.S{"Foo"},
				},
				MsgTxs: []*dbg.DbgMsgTx{
					{ID: "tx-0", StackTrace: trace},
					{ID: "tx-1"},
				},
			},
		},
		CursorTx1: 1,
	}
	d.C = client
	d.Clients[client.Id] = client

	// queued mutation with a stack trace
	err = d.hUpdateStackTraceFile()
	require.NoError(t, err)
	content, err := os.ReadFile(filepath.Join(tempDir, "stacktrace.md"))
	require.NoError(t, err)
	assert.Equal(t, trace, string(content))

	// no stack trace
	client.CursorTx1 = 2
	err = d.hUpdateStackTraceFile()
	require.NoError(t, err)
	content, err = os.ReadFile(filepath.Join(tempDir, "stacktrace.md"))
	require.NoError(t, err)
	assert.Empty(t, content)
}

func TestMcp(t *testing.T) {
	ctx := context.Background()
	mach, err := am.NewCommon(
		ctx, "dbg-test", states.DebuggerSchema, ss.Names(), nil, nil, nil)
	require.NoError(t, err)

	d := &Debugger{
		Mach:   mach,
		App:    cview.NewApplication(),
		params: types.Params{Version: "1.0.0"},
	}

	srv, err := newMcpServer(d)
	require.NoError(t, err)
	require.NotNil(t, srv)

	// test Keystroke with various cview keys
	keysToTest := []string{
		"enter",
		"tab",
		"shift+tab",
		"Backtab",
		"up",
		"down",
		"left",
		"right",
		"alt+h",
		"ctrl+q",
		"space",
		"esc",
		"home",
		"end",
		"pgup",
		"pgdn",
		"F1",
		"a",
		"?",
	}

	for _, key := range keysToTest {
		t.Run("Keystroke_"+key, func(t *testing.T) {
			req := mcp.CallToolRequest{
				Params: mcp.CallToolParams{
					Name: "Keystroke",
					Arguments: map[string]interface{}{
						"key": key,
					},
				},
			}
			res, err := srv.pressKey(ctx, req)
			require.NoError(t, err)
			assert.False(t, res.IsError, "unexpected error for key %s", key)
		})
	}

	// test invalid key
	t.Run("Keystroke_Invalid", func(t *testing.T) {
		req := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Name: "Keystroke",
				Arguments: map[string]interface{}{
					"key": "invalid_super_key_combination",
				},
			},
		}
		res, err := srv.pressKey(ctx, req)
		require.NoError(t, err)
		assert.True(t, res.IsError)
	})

	// test TypeText
	t.Run("TypeText", func(t *testing.T) {
		req := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Name: "TypeText",
				Arguments: map[string]interface{}{
					"text": "hello\tworld\n",
				},
			},
		}
		res, err := srv.typeText(ctx, req)
		require.NoError(t, err)
		assert.False(t, res.IsError)
	})

	// test MouseLeftClick
	t.Run("MouseLeftClick", func(t *testing.T) {
		req := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Name: "MouseLeftClick",
				Arguments: map[string]interface{}{
					"x": 10,
					"y": 5,
				},
			},
		}
		res, err := srv.mouseLeftClick(ctx, req)
		require.NoError(t, err)
		assert.False(t, res.IsError)
	})

	// test MouseScroll
	for _, dir := range []string{"up", "down", "left", "right"} {
		t.Run("MouseScroll_"+dir, func(t *testing.T) {
			req := mcp.CallToolRequest{
				Params: mcp.CallToolParams{
					Name: "MouseScroll",
					Arguments: map[string]interface{}{
						"x":         10,
						"y":         5,
						"direction": dir,
						"amount":    3,
					},
				},
			}
			res, err := srv.mouseScroll(ctx, req)
			require.NoError(t, err)
			assert.False(t, res.IsError)
		})
	}

	// test MouseScroll invalid direction
	t.Run("MouseScroll_InvalidDir", func(t *testing.T) {
		req := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Name: "MouseScroll",
				Arguments: map[string]interface{}{
					"x":         10,
					"y":         5,
					"direction": "diagonal",
				},
			},
		}
		res, err := srv.mouseScroll(ctx, req)
		require.NoError(t, err)
		assert.True(t, res.IsError)
	})
}

func TestMcpTimeline(t *testing.T) {
	ctx := context.Background()
	newTimelineClient := func(n int) *Client {
		c := &Client{
			Client: server.NewClient("connId", &dbg.DbgMsgStruct{
				ID:          "mach-1",
				StatesIndex: am.S{"Foo"},
			}),
		}
		c.MsgTxs = make([]*dbg.DbgMsgTx, n)
		c.MsgTxsParsed = make([]*types.MsgTxParsed, n)
		c.MsgTxsFiltered = make([]int, n)
		for i := range n {
			c.MsgTxs[i] = &dbg.DbgMsgTx{
				ID:           "tx-" + strconv.Itoa(i+1),
				MachineID:    "mach-1",
				CalledStates: am.S{"Foo"},
				Accepted:     true,
			}
			c.MsgTxsParsed[i] = &types.MsgTxParsed{}
			c.MsgTxsFiltered[i] = i
		}

		return c
	}

	mach := am.New(nil, states.DebuggerSchema, nil)
	d := &Debugger{
		Mach: mach,
		C:    newTimelineClient(120),
	}
	srv := &mcpServer{d: d}

	call := func(args map[string]any) *mcp.CallToolResult {
		req := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Name:      "Timeline",
				Arguments: args,
			},
		}
		res, err := srv.timeline(ctx, req)
		require.NoError(t, err)
		require.NotEmpty(t, res.Content)

		return res
	}
	text := func(res *mcp.CallToolResult) string {
		return res.Content[0].(mcp.TextContent).Text
	}
	lines := func(res *mcp.CallToolResult) []string {
		require.False(t, res.IsError, text(res))
		return strings.Split(text(res), "\n")
	}

	// default amount around the current cursor
	d.C.CursorTx1 = 60
	got := lines(call(nil))
	require.Len(t, got, 101)
	assert.Equal(t, "mach://mach-1/tx-10", got[0])
	assert.Equal(t, "mach://mach-1/tx-60", got[50])
	assert.Equal(t, "mach://mach-1/tx-110", got[100])

	// custom amount
	got = lines(call(map[string]any{"amount": 2}))
	require.Len(t, got, 5)
	assert.Equal(t, "mach://mach-1/tx-58", got[0])
	assert.Equal(t, "mach://mach-1/tx-60", got[2])
	assert.Equal(t, "mach://mach-1/tx-62", got[4])

	// cursor 0 points to the first transition
	d.C.CursorTx1 = 0
	got = lines(call(nil))
	require.Len(t, got, 51)
	assert.Equal(t, "mach://mach-1/tx-1", got[0])
	assert.Equal(t, "mach://mach-1/tx-51", got[50])

	// active filters skip filtered-out transitions
	d.C = newTimelineClient(120)
	for i := range d.C.MsgTxs {
		d.C.MsgTxs[i].Accepted = i%2 == 0
	}
	d.C.CursorTx1 = 59
	mach.Add1(states.DebuggerStates.FilterCanceledTx, nil)
	d.hFilterClientTxs()
	got = lines(call(nil))
	require.Len(t, got, 60)
	assert.Equal(t, "mach://mach-1/tx-1", got[0])
	assert.Equal(t, "mach://mach-1/tx-119", got[59])
	for _, link := range got {
		n, err := strconv.Atoi(strings.TrimPrefix(link, "mach://mach-1/tx-"))
		require.NoError(t, err)
		assert.Equal(t, 1, n%2, link)
	}

	// invalid amount
	res := call(map[string]any{"amount": 0})
	assert.True(t, res.IsError)
	assert.Contains(t, text(res), "amount")

	// no client
	srv = &mcpServer{d: &Debugger{Mach: mach}}
	res = call(nil)
	assert.True(t, res.IsError)
	assert.Contains(t, text(res), "no client")
}

func TestHumanSort(t *testing.T) {
	data := []string{
		"_nco-dev-test-210946-00e4ff1",
		"_rs-nco-dev-test-210946-00e4ff1",
		"_rc-con-dev-test-2870ef",
		"_rs-nw-loc-dev-test-6791e5",
		"_rc-con-dev-test-6791e5",
		"_ns-dev-test-210946-0",
		"_rs-ns-pub-dev-test-210946-0",
		"_rs-ns-loc-dev-test-210946-0",
		"_rs-nco-dev-test-210946-0e7608f",
		"_rc-ns-dev-test-p-36317",
		"_rs-nw-loc-dev-test-b55a1b",
		"_nco-dev-test-210946-0c2bbae",
		"_rc-ns-dev-test-p-44331",
		"_rs-nw-loc-dev-test-2870ef",
		"_nw-dev-test-2870ef",
		"_nw-dev-test-6791e5",
		"_nco-dev-test-210946-0e7608f",
		"_nw-dev-test-b55a1b",
		"_rc-con-dev-test-b55a1b",
		"_rs-nco-dev-test-210946-0c2bbae",
	}

	expected := []string{
		"_nco-dev-test-210946-00e4ff1",
		"_nco-dev-test-210946-0c2bbae",
		"_nco-dev-test-210946-0e7608f",

		"_ns-dev-test-210946-0",

		"_nw-dev-test-2870ef",
		"_nw-dev-test-6791e5",
		"_nw-dev-test-b55a1b",

		"_rc-con-dev-test-2870ef",
		"_rc-con-dev-test-6791e5",
		"_rc-con-dev-test-b55a1b",
		"_rc-ns-dev-test-p-36317",
		"_rc-ns-dev-test-p-44331",
		"_rs-nco-dev-test-210946-00e4ff1",
		"_rs-nco-dev-test-210946-0c2bbae",
		"_rs-nco-dev-test-210946-0e7608f",
		"_rs-ns-loc-dev-test-210946-0",
		"_rs-ns-pub-dev-test-210946-0",
		"_rs-nw-loc-dev-test-2870ef",
		"_rs-nw-loc-dev-test-6791e5",
		"_rs-nw-loc-dev-test-b55a1b",
	}

	humanSort(data)
	join := strings.Join(data, "\n")

	// debug
	// t.Log("\n" + join)

	assert.Equal(t, strings.Join(expected, "\n"), join)
}

func TestHadErrSince(t *testing.T) {
	c := &Client{
		Client: &server.Client{
			Errors: []int{100, 50, 5, 1},
		},
	}

	assert.False(t, c.HadErrSinceTx(300, 5), "tx: %d, dist: %d", 300, 5)
	assert.False(t, c.HadErrSinceTx(105, 3), "tx: %d, dist: %d", 105, 3)

	assert.True(t, c.HadErrSinceTx(55, 10), "tx: %d, dist: %d", 55, 10)
	assert.True(t, c.HadErrSinceTx(6, 2), "tx: %d, dist: %d", 6, 2)
	assert.True(t, c.HadErrSinceTx(100, 2), "tx: %d, dist: %d", 100, 2)
	assert.True(t, c.HadErrSinceTx(1, 1), "tx: %d, dist: %d", 1, 1)
}

func TestLivepageTracker(t *testing.T) {
	release := make(chan struct{})
	empty := make(chan struct{}, 1)
	tr := &livepageTracker{
		handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == livepagePrefix+livepage.PathWs {
				<-release
			}
		}),
		onEmpty: func() { empty <- struct{}{} },
	}

	// a page request does not count
	tr.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(
		http.MethodGet, livepagePrefix+"/", nil))
	assert.Equal(t, 0, tr.Clients())

	// a WS request counts until it closes
	go tr.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(
		http.MethodGet, livepagePrefix+livepage.PathWs, nil))
	require.Eventually(t, func() bool {
		return tr.Clients() == 1
	}, time.Second, 10*time.Millisecond)

	close(release)
	select {
	case <-empty:
	case <-time.After(time.Second):
		t.Fatal("onEmpty not called")
	}
	assert.Equal(t, 0, tr.Clients())
}

func TestThrottleArrow(t *testing.T) {
	d := &Debugger{}
	right := tcell.NewEventKey(tcell.KeyRight, 0, tcell.ModNone)
	left := tcell.NewEventKey(tcell.KeyLeft, 0, tcell.ModNone)

	// the first press always passes
	assert.False(t, d.hThrottleArrow(right))
	// an immediate repeat is throttled
	assert.True(t, d.hThrottleArrow(right))
	// a repeat after the interval passes
	d.lastKeystrokeTime = time.Now().Add(
		-time.Duration(arrowRepeatMs+1) * time.Millisecond)
	assert.False(t, d.hThrottleArrow(right))
	// a different key starts a new press
	assert.False(t, d.hThrottleArrow(left))
	// a gap over the hold window starts a new press
	d.lastKeystroke = tcell.KeyRight
	d.lastKeystrokeTime = time.Now().Add(
		-time.Duration(arrowHoldWindowMs+1) * time.Millisecond)
	assert.False(t, d.hThrottleArrow(right))
}

func TestSelectedCtxUrl(t *testing.T) {
	client := &Client{
		Client: server.NewClient("connId", &dbg.DbgMsgStruct{
			ID:          "mach-1",
			StatesIndex: am.S{"Foo", "Bar"},
		}),
	}
	client.MsgTxs = []*dbg.DbgMsgTx{
		{ID: "tx-1", Clocks: am.Time{1, 2}},
		{ID: "tx-2", Clocks: am.Time{3, 4}},
	}
	client.CursorTx1 = 2
	client.SelectedState = "Bar"

	d := &Debugger{C: client}
	assert.Equal(t, "ctx://mach-1/Bar/4", d.hSelectedCtxUrl())

	// unset cursor falls back to the last transition
	client.CursorTx1 = 0
	assert.Equal(t, "ctx://mach-1/Bar/4", d.hSelectedCtxUrl())

	// no state
	client.SelectedState = ""
	assert.Empty(t, d.hSelectedCtxUrl())
}

func TestJsonlCtxOutputPath(t *testing.T) {
	dir := t.TempDir()
	out := filepath.Join(dir, jsonlCtxFile)
	require.NoError(t, os.WriteFile(out, []byte("input"), 0o644))

	d := &Debugger{
		params: types.Params{
			OutputDir: dir,
			JsonlFile: out,
		},
	}
	err := d.hInitJsonlCtx(d.params)
	require.ErrorContains(t, err, "must differ")
}

func jsonlOffsets(lines []string) []int64 {
	offsets := make([]int64, len(lines))
	var offset int64
	for i, line := range lines {
		offsets[i] = offset
		offset += int64(len(line) + 1)
	}

	return offsets
}

func jsonlWithFields(line string, cursor int64, lineIdx int) string {
	return `{"log_line":` + strconv.Itoa(lineIdx+1) +
		`,"log_cursor":` + strconv.FormatInt(cursor, 10) + `,` +
		strings.TrimPrefix(line, "{")
}

func TestJsonlCtxLineLimit(t *testing.T) {
	dir := t.TempDir()
	in := filepath.Join(dir, "in.jsonl")
	out := filepath.Join(dir, jsonlCtxFile)

	lines := []string{
		`{"msg":"a","mach_ctx":"ctx://mach-1/Bar/1"}`,
		`{"msg":"noise"}`,
		`{"msg":"b","mach_ctx":"ctx://mach-1/Bar/2"}`,
		`{"msg":"c","mach_ctx":"ctx://mach-1/Bar/3"}`,
		`{"msg":"d","mach_ctx":"ctx://mach-1/Bar/4"}`,
	}
	require.NoError(t, os.WriteFile(in, []byte(strings.Join(lines, "\n")+"\n"),
		0o644))

	d := &Debugger{
		params: types.Params{
			OutputDir:  dir,
			JsonlFile:  in,
			JsonlLines: 3,
		},
	}
	require.NoError(t, d.hInitJsonlCtx(d.params))
	defer func() { _ = d.jsonlCtx.close() }()

	require.NoError(t, d.jsonlCtx.writeChunk(
		context.Background(), "ctx://mach-1/Bar/2"))
	got, err := os.ReadFile(out)
	require.NoError(t, err)
	offsets := jsonlOffsets(lines)
	assert.Equal(t, strings.Join([]string{
		jsonlWithFields(lines[0], offsets[0], 0),
		jsonlWithFields(lines[2], offsets[2], 2),
		jsonlWithFields(lines[3], offsets[3], 3),
	}, "\n")+"\n", string(got))
}

func TestJsonlCtxInstanceReset(t *testing.T) {
	dir := t.TempDir()
	in := filepath.Join(dir, "in.jsonl")
	out := filepath.Join(dir, jsonlCtxFile)

	lines := []string{
		`{"msg":"old-1","mach_ctx":"ctx://mach-1/Bar/1"}`,
		`{"msg":"old-2","mach_ctx":"ctx://mach-1/Bar/2"}`,
		`{"msg":"other-mach","mach_ctx":"ctx://mach-2/Bar/1"}`,
	}
	require.NoError(t, os.WriteFile(in, []byte(strings.Join(lines, "\n")+"\n"),
		0o644))

	d := &Debugger{
		params: types.Params{
			OutputDir: dir,
			JsonlFile: in,
		},
	}
	require.NoError(t, d.hInitJsonlCtx(d.params))
	defer func() { _ = d.jsonlCtx.close() }()

	// append a new mach-1 instance, starting from tick 0
	appended := []string{
		`{"msg":"new-0","mach_ctx":"ctx://mach-1/Bar/0"}`,
		`{"msg":"new-1","mach_ctx":"ctx://mach-1/Bar/1"}`,
	}
	f, err := os.OpenFile(in, os.O_APPEND|os.O_WRONLY, 0o644)
	require.NoError(t, err)
	_, err = f.WriteString(strings.Join(appended, "\n") + "\n")
	require.NoError(t, err)
	require.NoError(t, f.Close())
	lines = append(lines, appended...)

	offsets := jsonlOffsets(lines)
	require.NoError(t, d.jsonlCtx.writeChunk(
		context.Background(), "ctx://mach-1/Bar/0"))
	got, err := os.ReadFile(out)
	require.NoError(t, err)
	assert.Equal(t, strings.Join([]string{
		jsonlWithFields(lines[3], offsets[3], 3),
		jsonlWithFields(lines[4], offsets[4], 4),
	}, "\n")+"\n", string(got))

	// refs of other machines survive a reset of mach-1
	require.NoError(t, d.jsonlCtx.writeChunk(
		context.Background(), "ctx://mach-2/Bar/1"))
	got, err = os.ReadFile(out)
	require.NoError(t, err)
	assert.Equal(t, jsonlWithFields(lines[2], offsets[2], 2)+"\n", string(got))
}

func TestJsonlCtxInitializedCutoff(t *testing.T) {
	dir := t.TempDir()
	in := filepath.Join(dir, "in.jsonl")
	out := filepath.Join(dir, jsonlCtxFile)

	lines := []string{
		`{"msg":"old","mach_ctx":"ctx://mach-1/LaygenStart/1"}`,
	}
	require.NoError(t, os.WriteFile(in, []byte(strings.Join(lines, "\n")+"\n"),
		0o644))

	d := &Debugger{
		params: types.Params{
			OutputDir: dir,
			JsonlFile: in,
		},
	}
	require.NoError(t, d.hInitJsonlCtx(d.params))
	defer func() { _ = d.jsonlCtx.close() }()

	appended := []string{
		`{"msg":"initialized","id":"tbot-dev"}`,
		`{"msg":"new","mach_ctx":"ctx://mach-1/LaygenStart/1"}`,
	}
	f, err := os.OpenFile(in, os.O_APPEND|os.O_WRONLY, 0o644)
	require.NoError(t, err)
	_, err = f.WriteString(strings.Join(appended, "\n") + "\n")
	require.NoError(t, err)
	require.NoError(t, f.Close())
	lines = append(lines, appended...)

	offsets := jsonlOffsets(lines)
	require.NoError(t, d.jsonlCtx.writeChunk(
		context.Background(), "ctx://mach-1/LaygenStart/1"))
	got, err := os.ReadFile(out)
	require.NoError(t, err)
	assert.Equal(t, jsonlWithFields(lines[2], offsets[2], 2)+"\n", string(got))
}

func TestJsonlCtx(t *testing.T) {
	dir := t.TempDir()
	in := filepath.Join(dir, "in.jsonl")
	out := filepath.Join(dir, jsonlCtxFile)

	lines := []string{
		`{"msg":"noise"}`,
		`{"msg":"generic","ctx":"ctx://mach-1/Bar/2"}`,
		`{"msg":"target-a","mach_ctx":"ctx://mach-1/Bar/2"}`,
		`{"msg":"continuation"}`,
		`{"msg":"verbose","mach_ctx":"ctx://mach-1/Bar/2",` +
			`"mach_tx":"mach://mach-1/tx-1?t=5",` +
			`"mach_log":"mach://mach-1?t=5"}`,
		`{"msg":"other-state","mach_ctx":"ctx://mach-1/Baz/2"}`,
		`{"msg":"after","mach_ctx":"ctx://mach-1/Bar/4"}`,
		`{"msg":"other-mach","mach_ctx":"ctx://mach-2/Bar/2"}`,
		`{"msg":"tx-only","mach_tx":"mach://mach-1/tx-1?t=5"}`,
	}
	require.NoError(t, os.WriteFile(in, []byte(strings.Join(lines, "\n")+"\n"),
		0o644))

	d := &Debugger{
		params: types.Params{
			OutputDir: dir,
			JsonlFile: in,
		},
	}
	require.NoError(t, d.hInitJsonlCtx(d.params))
	defer func() { _ = d.jsonlCtx.close() }()

	offsets := jsonlOffsets(lines)
	wantChunk := strings.Join([]string{
		jsonlWithFields(lines[2], offsets[2], 2),
		jsonlWithFields(lines[4], offsets[4], 4),
		jsonlWithFields(lines[6], offsets[6], 6),
	}, "\n") + "\n"
	wantBaz := jsonlWithFields(lines[5], offsets[5], 5) + "\n"

	require.NoError(t, d.jsonlCtx.writeChunk(
		context.Background(), "ctx://mach-1/Bar/2"))
	got, err := os.ReadFile(out)
	require.NoError(t, err)
	assert.Equal(t, wantChunk, string(got))

	// another state only returns lines with that state
	require.NoError(t, d.jsonlCtx.writeChunk(
		context.Background(), "ctx://mach-1/Baz/2"))
	got, err = os.ReadFile(out)
	require.NoError(t, err)
	assert.Equal(t, wantBaz, string(got))

	// a missing state at an existing tick is not enough
	require.NoError(t, d.jsonlCtx.writeChunk(
		context.Background(), "ctx://mach-1/Nope/2"))
	got, err = os.ReadFile(out)
	require.NoError(t, err)
	assert.Empty(t, got)

	// a missing tick falls back to the closest logged tick for the state
	require.NoError(t, d.jsonlCtx.writeChunk(
		context.Background(), "ctx://mach-1/Bar/99"))
	got, err = os.ReadFile(out)
	require.NoError(t, err)
	assert.Equal(t, wantChunk, string(got))

	// state selection without a tick falls back to the latest logged tick
	require.NoError(t, d.jsonlCtx.writeChunk(
		context.Background(), "ctx://mach-1/Bar/0"))
	got, err = os.ReadFile(out)
	require.NoError(t, err)
	assert.Equal(t, wantChunk, string(got))

	// no state selection clears the output too
	require.NoError(t, d.jsonlCtx.writeChunk(
		context.Background(), "ctx://mach-1/Bar/2"))
	require.NoError(t, d.jsonlCtx.writeChunk(context.Background(), ""))
	got, err = os.ReadFile(out)
	require.NoError(t, err)
	assert.Empty(t, got)

	// appended lines are picked up without a full rescan
	f, err := os.OpenFile(in, os.O_APPEND|os.O_WRONLY, 0o644)
	require.NoError(t, err)
	appended := `{"msg":"appended","mach_ctx":"ctx://mach-1/Bar/7"}`
	_, err = f.WriteString(appended + "\n")
	require.NoError(t, err)
	require.NoError(t, f.Close())

	require.NoError(t, d.jsonlCtx.writeChunk(
		context.Background(), "ctx://mach-1/Bar/7"))
	got, err = os.ReadFile(out)
	require.NoError(t, err)
	appendedOffset := offsets[len(offsets)-1] + int64(len(lines[len(lines)-1])+1)
	assert.Equal(t,
		wantChunk+jsonlWithFields(appended, appendedOffset, len(lines))+"\n",
		string(got))
}

func TestJsonlCtxBinarySearch(t *testing.T) {
	dir := t.TempDir()
	in := filepath.Join(dir, "in.jsonl")
	out := filepath.Join(dir, jsonlCtxFile)

	var lines []string
	for i := 1; i <= 1000; i++ {
		lines = append(lines,
			`{"msg":"tx","mach_ctx":"ctx://mach-1/Bar/`+strconv.Itoa(i)+`"}`,
			`{"msg":"cont"}`,
		)
	}
	require.NoError(t, os.WriteFile(in, []byte(strings.Join(lines, "\n")+"\n"),
		0o644))

	d := &Debugger{
		params: types.Params{
			OutputDir: dir,
			JsonlFile: in,
		},
	}
	require.NoError(t, d.hInitJsonlCtx(d.params))
	defer func() { _ = d.jsonlCtx.close() }()

	require.NoError(t, d.jsonlCtx.writeChunk(
		context.Background(), "ctx://mach-1/Bar/500"))
	got, err := os.ReadFile(out)
	require.NoError(t, err)
	gotLines := strings.Split(strings.TrimSuffix(string(got), "\n"), "\n")
	require.Len(t, gotLines, 100)
	offsets := jsonlOffsets(lines)
	assert.Equal(t,
		jsonlWithFields(lines[900], offsets[900], 900),
		gotLines[0])
	assert.Contains(t, gotLines[49], `"ctx://mach-1/Bar/500"`)
	assert.Equal(t,
		jsonlWithFields(lines[1098], offsets[1098], 1098),
		gotLines[99])
	for _, line := range gotLines {
		assert.Contains(t, line, `"mach_ctx"`)
	}
}

func TestMatrixRelations(t *testing.T) {
	schema := am.Schema{
		"A": {Add: am.S{"B"}},
		"B": {},
	}
	index := am.S{"A", "B"}
	c := &Client{Client: server.NewClient("conn", &dbg.DbgMsgStruct{
		ID:          "mach-1",
		StatesIndex: index,
		States:      schema,
	})}
	d := &Debugger{C: c, matrix: cview.NewTable()}
	d.hUpdateMatrixRelations()

	// header and footer are empty
	assert.Equal(t, "   ", d.matrix.GetCell(0, 0).GetText())
	assert.Equal(t, "   ", d.matrix.GetCell(1, 0).GetText())
	assert.Equal(t, "   ", d.matrix.GetCell(6, 0).GetText())
	assert.Equal(t, "   ", d.matrix.GetCell(7, 0).GetText())

	// separators
	assert.Equal(t, "---", d.matrix.GetCell(2, 0).GetText())
	assert.Equal(t, "---", d.matrix.GetCell(5, 0).GetText())

	// A -> B
	assert.Equal(t, matrixCellVal(strconv.Itoa(int(am.RelationAdd))),
		d.matrix.GetCell(3, 1).GetText())
	// no B -> A relation
	assert.Equal(t, matrixCellVal("0"), d.matrix.GetCell(4, 0).GetText())
}

func TestMatrixTransition(t *testing.T) {
	schema := am.Schema{"A": {}, "B": {}}
	index := am.S{"A", "B"}
	c := &Client{Client: server.NewClient("conn", &dbg.DbgMsgStruct{
		ID:          "mach-1",
		StatesIndex: index,
		States:      schema,
	})}
	c.MsgTxs = []*dbg.DbgMsgTx{{
		Clocks: am.Time{1, 2},
		Steps: []*am.Step{{
			Type:         am.StepSet,
			FromStateIdx: 0,
			ToStateIdx:   1,
		}},
		CalledStatesIdxs: []int{1},
	}}
	c.MsgTxsParsed = []*types.MsgTxParsed{{TimeSum: 3}}
	c.CursorTx1 = 1

	d := &Debugger{
		Mach:   am.New(nil, states.DebuggerSchema, nil),
		C:      c,
		matrix: cview.NewTable(),
	}
	oldTheme := theme
	theme, _ = mapToTheme(themeDark, true)
	defer func() { theme = oldTheme }()
	d.hUpdateMatrixRelations()

	// currently set and called
	assert.Equal(t, matrixCellVal("0"), d.matrix.GetCell(0, 0).GetText())
	assert.Equal(t, matrixCellVal("0"), d.matrix.GetCell(0, 1).GetText())
	assert.Equal(t, matrixCellVal("0"), d.matrix.GetCell(1, 0).GetText())
	assert.Equal(t, matrixCellVal("1"), d.matrix.GetCell(1, 1).GetText())
	assert.Equal(t, tcell.GetColor(theme.Grey), d.matrix.GetCell(0, 0).Color)
	assert.Equal(t, tcell.GetColor(theme.Grey), d.matrix.GetCell(1, 0).Color)

	// separators
	assert.Equal(t, "---", d.matrix.GetCell(2, 0).GetText())
	assert.Equal(t, "---", d.matrix.GetCell(5, 0).GetText())

	// A -> B step
	assert.Equal(t, matrixCellVal(strconv.Itoa(int(am.StepSet))),
		d.matrix.GetCell(4, 0).GetText())

	// ticks and active after
	assert.Equal(t, matrixCellVal("1"), d.matrix.GetCell(6, 0).GetText())
	assert.Equal(t, matrixCellVal("2"), d.matrix.GetCell(6, 1).GetText())
	assert.Equal(t, matrixCellVal("1"), d.matrix.GetCell(7, 0).GetText())
	assert.Equal(t, matrixCellVal("0"), d.matrix.GetCell(7, 1).GetText())
	assert.Equal(t, tcell.GetColor(theme.Grey), d.matrix.GetCell(7, 1).Color)

	// group subset: clocks must be mapped using the full state index
	c.MsgSchemaParsed = &types.MsgSchemaParsed{
		Groups:      map[string]am.S{"grp": {"B"}},
		GroupsOrder: []string{"grp"},
	}
	c.SelectedGroup = "grp"
	d.hUpdateMatrixRelations()
	assert.Equal(t, matrixCellVal("0"), d.matrix.GetCell(0, 0).GetText())
	assert.Equal(t, matrixCellVal("1"), d.matrix.GetCell(1, 0).GetText())
	assert.Equal(t, "---", d.matrix.GetCell(2, 0).GetText())
	assert.Equal(t, matrixCellVal("2"), d.matrix.GetCell(5, 0).GetText())
	assert.Equal(t, "---", d.matrix.GetCell(4, 0).GetText())
}
