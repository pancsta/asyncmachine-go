package debugger

import (
	"context"
	"encoding/gob"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"os"
	"os/exec"
	"path"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"charm.land/ssh"
	"github.com/gdamore/tcell/v2"
	"github.com/gdamore/tcell/v2/terminfo"
	"github.com/mark3labs/mcp-go/mcp"
	"github.com/pancsta/cview/cbind"
	"github.com/pancsta/livepage"

	"github.com/pancsta/asyncmachine-go/pkg/telemetry/dbg"

	"github.com/pancsta/asyncmachine-go/tools/debugger/states"

	ammcp "github.com/pancsta/asyncmachine-go/pkg/integrations/mcp-go"
	am "github.com/pancsta/asyncmachine-go/pkg/machine"
	"github.com/pancsta/asyncmachine-go/tools/debugger/server"
	"github.com/pancsta/asyncmachine-go/tools/debugger/types"
)

const (
	// TODO customize
	playInterval = 500 * time.Millisecond
	// TODO add param --max-clients
	maxClients      = 5000
	timeFormat      = "15:04:05.000000000"
	fastJumpAmount  = 50
	timelineAmount  = 50
	arrowThrottleMs = 200
	// arrowHoldWindowMs is the max gap between arrow key repeats which still
	// counts as holding the key.
	arrowHoldWindowMs = 500
	// arrowRepeatMs is the min interval between steps while an arrow key is
	// held (~20 transitions per second).
	arrowRepeatMs         = 50
	logUpdateDebounce     = 300 * time.Millisecond
	sidebarUpdateDebounce = time.Second
	searchAsTypeWindow    = 1500 * time.Millisecond
	heartbeatInterval     = 1 * time.Minute
	// heartbeatInterval = 5 * time.Second
	// msgMaxAge             = 0

	// maxMemMb = 100
	maxMemMb        = 50
	msgMaxThreshold = 300
	// max txs queued for scrolling the timelines
	scrollTxThrottle = 3
	logFile          = "log.md"
)

type Client struct {
	*server.Client

	CursorTx1       int
	ReaderCollapsed bool
	SelectedState   string
	// extracted log entries per tx ID
	// TODO GC when all entries are closedAt and the first client's tx is later
	//  than the latest closedAt; whole tx needs to be disposed at the same time
	LogReader map[string][]*types.LogReaderEntry

	logRenderedCursor1    int
	logRenderedLevel      am.LogLevel
	logRenderedFilters    *types.Filters
	logRenderedGroup      string
	logRenderedFilterOut  string
	logRenderedTimestamps bool
	logReaderMx           sync.Mutex
}

func init() {
	gob.Register(server.Exportable{})
	gob.Register(am.Relation(0))
}

func newClient(connId string, schema *dbg.DbgMsgStruct) *Client {
	c := &Client{
		Client:    server.NewClient(connId, schema),
		LogReader: make(map[string][]*types.LogReaderEntry),
	}

	return c
}

func newClientExported(connId string, data *server.Exportable) *Client {
	c := &Client{
		Client:    server.NewClient(connId, data.MsgStruct),
		LogReader: make(map[string][]*types.LogReaderEntry),
	}
	c.Exportable = data

	// backward compatibility
	if c.Exportable.Markers == nil {
		c.Exportable.Markers = make(map[string]struct{})
	}

	return c
}

func (c *Client) AddReaderEntry(txId string, entry *types.LogReaderEntry) int {
	c.logReaderMx.Lock()
	defer c.logReaderMx.Unlock()

	c.LogReader[txId] = append(c.LogReader[txId], entry)

	return len(c.LogReader[txId]) - 1
}

func (c *Client) GetReaderEntry(txId string, idx int) *types.LogReaderEntry {
	c.logReaderMx.Lock()
	defer c.logReaderMx.Unlock()

	ptrTx, ok := c.LogReader[txId]
	if !ok || idx >= len(ptrTx) {
		return nil
	}

	return ptrTx[idx]
}

// ///// ///// /////

// ///// SSH

// ///// ///// /////

func NewSessionScreen(s ssh.Session) (tcell.Screen, error) {
	pi, ch, ok := s.Pty()
	if !ok {
		return nil, errors.New("no pty requested")
	}
	ti, err := terminfo.LookupTerminfo(pi.Term)
	if err != nil {
		return nil, err
	}
	screen, err := tcell.NewTerminfoScreenFromTtyTerminfo(&tty{
		Session: s,
		size:    pi.Window,
		ch:      ch,
	}, ti)
	if err != nil {
		return nil, err
	}
	return screen, nil
}

type tty struct {
	ssh.Session
	size     ssh.Window
	ch       <-chan ssh.Window
	resizecb func()
	mu       sync.Mutex
}

func (t *tty) Start() error {
	go func() {
		for win := range t.ch {
			t.mu.Lock()
			t.size = win
			t.notifyResize()
			t.mu.Unlock()
		}
	}()
	return nil
}

func (t *tty) Stop() error {
	return nil
}

func (t *tty) Drain() error {
	return nil
}

func (t *tty) WindowSize() (window tcell.WindowSize, err error) {
	t.mu.Lock()
	defer t.mu.Unlock()

	return tcell.WindowSize{
		Width:  t.size.Width,
		Height: t.size.Height,
	}, nil
}

func (t *tty) NotifyResize(cb func()) {
	t.mu.Lock()
	defer t.mu.Unlock()

	t.resizecb = cb
}

func (t *tty) notifyResize() {
	if t.resizecb != nil {
		t.resizecb()
	}
}

// ///// ///// /////

// ///// MISC

// ///// ///// /////

// openURL opens the specified URL in the default browser of the user.
// https://gist.github.com/sevkin/9798d67b2cb9d07cb05f89f14ba682f8
func openURL(url string) error {
	var cmd string
	var args []string

	switch runtime.GOOS {
	case "windows":
		cmd = "cmd.exe"
		args = []string{
			"/c", "rundll32", "url.dll,FileProtocolHandler",
			strings.ReplaceAll(url, "&", "^&"),
		}
	case "darwin":
		cmd = "open"
		args = []string{url}
	default:
		if isWSL() {
			cmd = "cmd.exe"
			args = []string{"start", url}
		} else {
			cmd = "xdg-open"
			args = []string{url}
		}
	}

	e := exec.Command(cmd, args...)
	err := e.Start()
	if err != nil {
		return err
	}
	err = e.Wait()
	if err != nil {
		return err
	}

	return nil
}

// isWSL checks if the Go program is running inside Windows Subsystem for Linux
func isWSL() bool {
	releaseData, err := exec.Command("uname", "-r").Output()
	if err != nil {
		return false
	}
	return strings.Contains(strings.ToLower(string(releaseData)), "microsoft")
}

type MarkerItem struct {
	ClientId string
	TxId     string
	Time     time.Time
}

// ///// ///// /////

// ///// MCP SERVER

// ///// ///// /////

type mcpServer struct {
	*ammcp.Server
	d *Debugger
}

func newMcpServer(d *Debugger) (*mcpServer, error) {
	srv, err := ammcp.New(d.Mach, ammcp.Opts{
		Name: "am-dbg",
		Desc: "MCP to control the asyncmachine-go TUI debugger. " +
			"The double-line border panel is currently focused. " +
			"Most features are accessible via ToggleTool.",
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
		Args:           types.ArgsRpc,
		CallSignatures: types.StateCalls,
		Version:        d.params.Version,
	})
	if err != nil {
		return nil, err
	}

	// bind keys from keyboard.go
	keys := slices.Collect(maps.Keys(d.getKeystrokes()))
	keystroke := mcp.NewTool(
		"Keystroke",
		mcp.WithDescription("Press a predefined key combination"),
		mcp.WithString(
			"key",
			mcp.Required(),
			mcp.Description("Name of the state to add"),
			mcp.Enum(keys...),
		),
	)
	// any key combo
	pressKey := mcp.NewTool(
		"PressKey",
		mcp.WithDescription("Press any key combination"),
		mcp.WithString(
			"key",
			mcp.Required(),
			mcp.Description(
				"Key or key combination (e.g. 'enter', 'tab', 'shift+tab', "+
					"'alt+h', 'ctrl+q', 'up', 'down')"),
		),
	)
	typeText := mcp.NewTool(
		"TypeText",
		mcp.WithDescription("Type text into the focused TUI input or view"),
		mcp.WithString(
			"text",
			mcp.Required(),
			mcp.Description("Text to type"),
		),
	)

	// mouse events
	mouseClick := mcp.NewTool(
		"MouseClick",
		mcp.WithDescription(
			"Simulate a mouse left click at a grid position (x, y)"),
		mcp.WithNumber(
			"x",
			mcp.Required(),
			mcp.Description("X coordinate (column, 0-indexed)"),
		),
		mcp.WithNumber(
			"y",
			mcp.Required(),
			mcp.Description("Y coordinate (row, 0-indexed)"),
		),
	)
	mouseScroll := mcp.NewTool(
		"MouseScroll",
		mcp.WithDescription("Simulate mouse scrolling at a grid position (x, y)"),
		mcp.WithNumber(
			"x",
			mcp.Required(),
			mcp.Description("X coordinate (column, 0-indexed)"),
		),
		mcp.WithNumber(
			"y",
			mcp.Required(),
			mcp.Description("Y coordinate (row, 0-indexed)"),
		),
		mcp.WithString(
			"direction",
			mcp.Required(),
			mcp.Description("Scroll direction ('up', 'down', 'left', 'right')"),
			mcp.Enum("up", "down", "left", "right"),
		),
		mcp.WithNumber(
			"amount",
			mcp.Description("Number of scroll steps (default: 1)"),
			mcp.DefaultNumber(1),
		),
	)

	// TUI

	textScreen := mcp.NewTool(
		"TextScreen",
		mcp.WithDescription("Get text content of the TUI screen"),
	)
	textReader := mcp.NewTool(
		"TextLogReader",
		mcp.WithDescription("Get text content of the Log Reader pane"),
	)
	textHelp := mcp.NewTool(
		"TextHelp",
		mcp.WithDescription("Get text content of the Help dialog"),
	)
	textLog := mcp.NewTool(
		"TextLog",
		mcp.WithDescription("Get text content of the current log buffer"),
	)
	textClients := mcp.NewTool(
		"TextClients",
		mcp.WithDescription("Get a full clients list"),
	)
	netGraph := mcp.NewTool(
		"NetworkGraph",
		mcp.WithDescription("Get an XML of the network graph"),
	)
	txSteps := mcp.NewTool(
		"Transition Steps",
		mcp.WithDescription(
			"Get a markdown sequence diagram of the transition steps",
		),
	)
	serializedMach := mcp.NewTool(
		"SerializedMachine",
		mcp.WithDescription(
			"Get a YAML of the serialized machine state",
		),
	)
	timeline := mcp.NewTool(
		"Timeline",
		mcp.WithDescription(
			"Get filtered transitions around the cursor, one mach:// link per line",
		),
		mcp.WithNumber(
			"amount",
			mcp.Description(
				"Transitions to return before and after the cursor (default: 50)"),
			mcp.DefaultNumber(timelineAmount),
		),
	)

	// methods

	goToMachAddr := mcp.NewTool("GoToMachAddr",
		mcp.WithDescription("Show a specific machine, transition, or mach time"),
		mcp.WithString(
			"url",
			mcp.Required(),
			mcp.Description("Address to go to"),
		))

	// server
	srvDbg := &mcpServer{
		Server: srv,
		d:      d,
	}

	// bind handlers
	srv.Mcp.AddTool(textScreen, srvDbg.textScreen)
	srv.Mcp.AddTool(textReader, srvDbg.textReader)
	srv.Mcp.AddTool(textHelp, srvDbg.textHelp)
	srv.Mcp.AddTool(textLog, srvDbg.textLog)
	srv.Mcp.AddTool(textClients, srvDbg.textClients)
	srv.Mcp.AddTool(netGraph, srvDbg.netGraph)
	srv.Mcp.AddTool(txSteps, srvDbg.txSteps)
	srv.Mcp.AddTool(serializedMach, srvDbg.serializedMach)
	srv.Mcp.AddTool(timeline, srvDbg.timeline)
	srv.Mcp.AddTool(goToMachAddr, srvDbg.goToMachAddr)
	srv.Mcp.AddTool(keystroke, srvDbg.pressKey)
	srv.Mcp.AddTool(pressKey, srvDbg.pressKey)
	srv.Mcp.AddTool(typeText, srvDbg.typeText)
	srv.Mcp.AddTool(mouseClick, srvDbg.mouseLeftClick)
	srv.Mcp.AddTool(mouseScroll, srvDbg.mouseScroll)

	return srvDbg, nil
}

func (m *mcpServer) goToMachAddr(
	ctx context.Context, req mcp.CallToolRequest,
) (*mcp.CallToolResult, error) {
	url, err := req.RequireString("url")
	if err != nil {
		return mcp.NewToolResultError(err.Error()), nil
	}
	machUrl, err := types.ParseMachUrl(url)
	if err != nil {
		return mcp.NewToolResultError(err.Error()), nil
	}
	m.d.GoToMachAddress(machUrl, false, false)

	return mcp.NewToolResultText("ok"), nil
}

func (m *mcpServer) timeline(
	ctx context.Context, req mcp.CallToolRequest,
) (*mcp.CallToolResult, error) {
	amount := req.GetInt("amount", timelineAmount)

	var links []string
	var err error
	ok := m.d.Mach.Eval("Timeline", func() {
		links, err = m.d.hTimelineLinks(amount)
	}, ctx)
	if !ok {
		return mcp.NewToolResultError(am.ErrEvalTimeout.Error()), nil
	}
	if err != nil {
		return mcp.NewToolResultError(err.Error()), nil
	}

	return mcp.NewToolResultText(strings.Join(links, "\n")), nil
}

func (m *mcpServer) textReader(
	ctx context.Context, req mcp.CallToolRequest,
) (*mcp.CallToolResult, error) {
	// check if reader visible
	if m.d.Mach.Not1(ss.LogReaderVisible) {
		return mcp.NewToolResultError(fmt.Sprintf(
			"state %s not active", ss.LogReaderVisible,
		)), nil
	}

	return mcp.NewToolResultText(m.d.LogReaderText()), nil
}

func (m *mcpServer) textScreen(
	ctx context.Context, req mcp.CallToolRequest,
) (*mcp.CallToolResult, error) {
	var text string
	m.d.Mach.Eval("textScreen", func() {
		text = m.d.App.ScreenText()
	}, ctx)

	return mcp.NewToolResultText(text), nil
}

func (m *mcpServer) textHelp(
	ctx context.Context, req mcp.CallToolRequest,
) (*mcp.CallToolResult, error) {
	var text string
	m.d.Mach.Eval("textHelp", func() {
		text = textViewToText(m.d.helpDialogLeft) + "\n\n" +
			textViewToText(m.d.helpDialogRight)
	}, ctx)

	return mcp.NewToolResultText(text), nil
}

func (m *mcpServer) textLog(
	ctx context.Context, req mcp.CallToolRequest,
) (*mcp.CallToolResult, error) {
	p := *m.d.Params.Load()
	if !p.OutputLog {
		return mcp.NewToolResultError("--output-log not set"), nil
	}

	log, err := os.ReadFile(path.Join(p.OutputDir, logFile))
	if err != nil {
		return nil, err
	}
	return mcp.NewToolResultText(string(log)), nil
}

func (m *mcpServer) textClients(
	ctx context.Context, req mcp.CallToolRequest,
) (*mcp.CallToolResult, error) {
	p := *m.d.Params.Load()
	if !p.OutputClients {
		return mcp.NewToolResultError("--output-clients not set"), nil
	}

	log, err := os.ReadFile(path.Join(p.OutputDir, "clients.md"))
	if err != nil {
		return nil, err
	}
	return mcp.NewToolResultText(string(log)), nil
}

func (m *mcpServer) netGraph(
	ctx context.Context, req mcp.CallToolRequest,
) (*mcp.CallToolResult, error) {
	p := *m.d.Params.Load()
	if !p.OutputLog {
		return mcp.NewToolResultError("--output-clients not set"), nil
	}

	log, err := os.ReadFile(path.Join(p.OutputDir, "graph.xml"))
	if err != nil {
		return nil, err
	}
	return mcp.NewToolResultText(string(log)), nil
}

func (m *mcpServer) txSteps(
	ctx context.Context, req mcp.CallToolRequest,
) (*mcp.CallToolResult, error) {
	p := *m.d.Params.Load()
	if !p.OutputTx {
		return mcp.NewToolResultError("--output-tx not set"), nil
	}

	log, err := os.ReadFile(path.Join(p.OutputDir, "tx.md"))
	if err != nil {
		return nil, err
	}
	return mcp.NewToolResultText(string(log)), nil
}

func (m *mcpServer) serializedMach(
	ctx context.Context, req mcp.CallToolRequest,
) (*mcp.CallToolResult, error) {
	p := *m.d.Params.Load()
	if !p.OutputMach {
		return mcp.NewToolResultError("--output-mach not set"), nil
	}

	content, err := os.ReadFile(path.Join(p.OutputDir, "mach.yml"))
	if err != nil {
		return nil, err
	}
	return mcp.NewToolResultText(string(content)), nil
}

func (m *mcpServer) pressKey(
	ctx context.Context, req mcp.CallToolRequest,
) (*mcp.CallToolResult, error) {
	key, err := req.RequireString("key")
	if err != nil {
		return mcp.NewToolResultError(err.Error()), nil
	}

	mod, evKey, ch, err := cbind.Decode(key)
	if err != nil {
		return mcp.NewToolResultError(err.Error()), nil
	}

	m.d.App.QueueEvent(tcell.NewEventKey(evKey, ch, mod))
	return mcp.NewToolResultText("ok"), nil
}

func (m *mcpServer) typeText(
	ctx context.Context, req mcp.CallToolRequest,
) (*mcp.CallToolResult, error) {
	text, err := req.RequireString("text")
	if err != nil {
		return mcp.NewToolResultError(err.Error()), nil
	}

	for _, ch := range text {
		var (
			key tcell.Key     = tcell.KeyRune
			mod tcell.ModMask = tcell.ModNone
		)
		switch ch {
		case '\n', '\r':
			key = tcell.KeyEnter
		case '\t':
			key = tcell.KeyTab
		}
		m.d.App.QueueEvent(tcell.NewEventKey(key, ch, mod))
	}

	return mcp.NewToolResultText("ok"), nil
}

func (m *mcpServer) mouseLeftClick(
	ctx context.Context, req mcp.CallToolRequest,
) (*mcp.CallToolResult, error) {
	x, err := req.RequireInt("x")
	if err != nil {
		return mcp.NewToolResultError(err.Error()), nil
	}
	y, err := req.RequireInt("y")
	if err != nil {
		return mcp.NewToolResultError(err.Error()), nil
	}

	m.d.App.QueueEvent(
		tcell.NewEventMouse(x, y, tcell.ButtonPrimary, tcell.ModNone))
	m.d.App.QueueEvent(tcell.NewEventMouse(x, y, tcell.ButtonNone, tcell.ModNone))

	return mcp.NewToolResultText("ok"), nil
}

func (m *mcpServer) mouseScroll(
	ctx context.Context, req mcp.CallToolRequest,
) (*mcp.CallToolResult, error) {
	x, err := req.RequireInt("x")
	if err != nil {
		return mcp.NewToolResultError(err.Error()), nil
	}
	y, err := req.RequireInt("y")
	if err != nil {
		return mcp.NewToolResultError(err.Error()), nil
	}
	direction, err := req.RequireString("direction")
	if err != nil {
		return mcp.NewToolResultError(err.Error()), nil
	}
	amount := req.GetInt("amount", 1)
	if amount <= 0 {
		amount = 1
	}

	var btn tcell.ButtonMask
	switch strings.ToLower(direction) {
	case "up":
		btn = tcell.WheelUp
	case "down":
		btn = tcell.WheelDown
	case "left":
		btn = tcell.WheelLeft
	case "right":
		btn = tcell.WheelRight
	default:
		return mcp.NewToolResultError("invalid direction: " + direction), nil
	}

	for i := 0; i < amount; i++ {
		m.d.App.QueueEvent(tcell.NewEventMouse(x, y, btn, tcell.ModNone))
	}

	return mcp.NewToolResultText("ok"), nil
}

// ///// ///// /////

// ///// LIVEPAGE

// ///// ///// /////

// livepageTracker counts livepage WebSocket connections. The page's WS handler
// blocks for the whole lifetime of a connection.
type livepageTracker struct {
	handler http.Handler
	count   atomic.Int32
	onEmpty func()
}

func (t *livepageTracker) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	isWs := r.URL.Path == livepagePrefix+livepage.PathWs
	if isWs {
		t.count.Add(1)
		defer func() {
			if t.count.Add(-1) == 0 && t.onEmpty != nil {
				t.onEmpty()
			}
		}()
	}
	t.handler.ServeHTTP(w, r)
}

// Clients returns the number of connected browsers.
func (t *livepageTracker) Clients() int {
	return int(t.count.Load())
}
