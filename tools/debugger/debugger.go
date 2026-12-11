// Package debugger provides a TUI debugger with multi-client support. Runnable
// command can be found in tools/cmd/am-dbg.
package debugger

// TODO
//  - ProcessFilterChange state
//  - DoUpdateLog state
//  - refac WalkUnsage to Walk via delayed writes, to fix races
//  - use the `hMethod` convention and impl Eval2Getter

import (
	"bufio"
	"context"
	_ "embed"
	"encoding/gob"
	"fmt"
	"log"
	"math"
	"net"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"charm.land/ssh"
	"github.com/PuerkitoBio/goquery"
	"github.com/andybalholm/brotli"
	"github.com/gdamore/tcell/v2"
	"github.com/pancsta/cview"
	tclive "github.com/pancsta/cview/tcell-livepage"
	"github.com/pancsta/livepage"
	"github.com/soheilhy/cmux"
	"github.com/zyedidia/clipper"
	"gopkg.in/yaml.v3"

	"github.com/pancsta/asyncmachine-go/internal/utils"
	amgraph "github.com/pancsta/asyncmachine-go/pkg/graph"
	amhelp "github.com/pancsta/asyncmachine-go/pkg/helpers"
	am "github.com/pancsta/asyncmachine-go/pkg/machine"
	arpc "github.com/pancsta/asyncmachine-go/pkg/rpc"
	ssam "github.com/pancsta/asyncmachine-go/pkg/states"
	"github.com/pancsta/asyncmachine-go/pkg/telemetry/dbg"
	"github.com/pancsta/asyncmachine-go/tools/debugger/server"
	"github.com/pancsta/asyncmachine-go/tools/debugger/states"
	"github.com/pancsta/asyncmachine-go/tools/debugger/types"
	"github.com/pancsta/asyncmachine-go/tools/visualizer/traces"
)

type (
	S = am.S
	A = types.A
)

// livepagePrefix is the URL prefix of the livepage UI on the web server.
const livepagePrefix = "/livepage"

var (
	Pass = am.Pass
	ss   = states.DebuggerStates
)

// TODO avoid globals
var theme Theme

type Debugger struct {
	*am.ExceptionHandler
	*ssam.DisposedHandlers

	Mach       *am.Machine
	Clients    map[string]*Client
	LayoutRoot *cview.Panels
	// selected client
	C   *Client
	App *cview.Application
	// TODO GC removed machines
	History       []*types.MachAddress
	HistoryCursor int
	// read-only params clone
	Params atomic.Pointer[types.Params]

	// TODO pass via state
	params types.Params
	// sorted list of markers TODO clean up on client disconn
	markers []*MarkerItem
	// graphHash is a hash of all schema hashes
	graphHash          string
	tree               *cview.TreeView
	treeRoot           *cview.TreeNode
	log                *cview.TextView
	timelineTxs        *cview.ProgressBar
	timelineMarkers    *cview.ProgressBar
	focusable          []*cview.Box
	playTimer          *time.Ticker
	currTxBarRight     *cview.TextView
	currTxBarLeft      *cview.TextView
	nextTxBarLeft      *cview.TextView
	nextTxBarRight     *cview.TextView
	helpDialog         *cview.Flex
	statusBarRight     *cview.TextView
	clientList         *cview.List
	mainGrid           *cview.Grid
	logRebuildEnd      int
	lastScrolledTxTime time.Time
	// repaintScheduled controls the UI paint debounce
	repaintScheduled atomic.Bool
	// repaintMx guards the pending repaint requests
	repaintMx         sync.Mutex
	repaintComponents map[cview.Primitive]struct{}
	repaintAll        bool
	graph             *amgraph.Graph
	// update client list scheduled
	updateCLScheduled  atomic.Bool
	buildCLScheduled   atomic.Bool
	lastKeystroke      tcell.Key
	lastKeystrokeTime  time.Time
	matrix             *cview.Table
	exportDialog       *cview.Modal
	contentPanels      *cview.Panels
	toolbars           [4]*cview.Table
	schemaLogGrid      *cview.Grid
	treeMatrixGrid     *cview.Grid
	selectedState      atomic.Pointer[string]
	selectedClient     atomic.Pointer[string]
	selectedSchemaHash atomic.Pointer[string]
	// TODO should be after a redraw, not before
	// redrawCallback is auto-disposed in hDraw()
	redrawCallback func()
	heartbeatT     *time.Ticker
	logReader      *cview.TreeView

	helpDialogLeft  *cview.TextView
	helpDialogRight *cview.TextView
	addressBar      *cview.Table
	tagsBar         *cview.TextView
	clip            clipper.Clipboard
	// toolbarItems is a list of row of toolbars items
	toolbarItems     [4][]toolbarItem
	clientListFile   *os.File
	txFileMd         *os.File
	stackTraceFileMd *os.File
	machFileYml      *os.File
	schemaFileYml    *os.File
	msgsDelayed      []*dbg.DbgMsgTx
	msgsDelayedConns []string
	currTxBar        *cview.Flex
	nextTxBar        *cview.Flex
	mainGridCols     []int
	// reader tree root node names to expanded state
	logReaderExpanded map[string]bool
	logReaderScroll   int
	// fallback for Y-based selection restore
	logReaderSelectedY int
	// semantic selection restore
	logReaderSelected       string
	logReaderSelectedLevel  int
	logReaderSelectedParent string
	treeGroups              *cview.DropDown
	treeFilterOut           *cview.InputField
	treeLayout              *cview.Flex
	// list of states to show, bypassing other ones from the schema
	schemaTreeStates am.S
	selectedGroup    atomic.Pointer[string]
	// filterOut hides top-level states matching this regexp (dynamic group)
	filterOut    atomic.Pointer[regexp.Regexp]
	filterOutStr string
	// number of appended log msgs without a rebuild
	logAppends        int
	logRenderedClient string
	lastResize        uint64
	logLastResize     uint64
	sshSrv            *ssh.Server
	logFile           *os.File
	// jsonlCtx is an external JSONL source narrowed by the current ctx:// URL.
	jsonlCtx *jsonlCtx
	// TODO state: remove
	ctxJsonl       context.Context
	ctxJsonlCancel context.CancelFunc
	// TODO handle in LogBuiltState
	logFileMx         sync.Mutex
	statusBarLeft     *cview.TextView
	focusablePrims    []cview.Primitive
	mouseFocusChanged bool
	Focused           cview.Primitive
	// skip the next selection action
	treeGroupSkip  bool
	preModalFocus  cview.Primitive
	overlay        *cview.TextView
	graphFileMd    *os.File
	graphFileMgml  *os.File
	ServerMux      cmux.CMux
	ServerHttp     *http.Server
	tracePage      *livepage.Page[*traces.View]
	livepageScreen *tclive.Screen
	// livepageHandler counts livepage browser connections
	livepageHandler http.Handler
	// screenMux is the single cview screen, projected to all UIs
	screenMux       *tclive.ScreenMux
	ctxCancelCursor context.CancelFunc
	ctxCursor       context.Context
	callLogFiles    map[string]*os.File
	// length of the current file
	callLogFilesLen map[string]int64
	// num of calls in the current file
	callLogCount map[string]int
	// count value of the last active separator
	callLogLastSep map[string]int

	// public  host to connect to, resolved from 0.0.0.0
	listenHost     string
	listenAddrRpc  string
	listenAddrHttp string
	listenAddrSsh  string

	// diagrams

	// machine diagram cache
	diagMachDom atomic.Pointer[goquery.Document]
	// machine diagram name (no dir, no extension)
	diagMachName atomic.Pointer[string]
	// state diagram cache
	diagStateDom atomic.Pointer[goquery.Document]
	// state diagram path (no extension)
	diagStatePath             atomic.Pointer[string]
	diagMachUpdate            chan struct{}
	diagStepsUpdate           chan struct{}
	diagStateUpdate           chan struct{}
	diagSkipGroup             atomic.Pointer[string]
	diagStepsFileD2           *os.File
	diagStepsFileD2Svg        *os.File
	diagStepsFileMermaid      *os.File
	diagStepsFileMermaidAscii *os.File
	loadingPos                int
	cacheToolbarMarked        bool
}

// TODO split to New and Init
func New(ctx context.Context, p types.Params) (*Debugger, error) {
	var err error

	// init the debugger
	d := &Debugger{
		DisposedHandlers:  &ssam.DisposedHandlers{},
		Clients:           make(map[string]*Client),
		markers:           make([]*MarkerItem, 0),
		logReaderExpanded: make(map[string]bool),
		callLogFiles:      make(map[string]*os.File),
		callLogFilesLen:   make(map[string]int64),
		callLogCount:      make(map[string]int),
		callLogLastSep:    make(map[string]int),
		diagMachUpdate:    make(chan struct{}, 1),
		diagStepsUpdate:   make(chan struct{}, 1),
		diagStateUpdate:   make(chan struct{}, 1),
	}

	// pointer defs
	d.diagSkipGroup.Store(new(string))
	d.diagMachName.Store(new(string))
	d.diagStatePath.Store(new(string))
	d.selectedState.Store(new(string))
	d.selectedGroup.Store(new(string))
	d.selectedSchemaHash.Store(new(string))
	d.selectedClient.Store(new(string))
	// TODO params def

	id := utils.RandId(0)
	if p.Id != "" {
		id = p.Id
	}
	mach, err := am.NewCommon(ctx, "d-"+id, states.DebuggerSchema,
		ss.Names(), d, nil, &am.Opts{
			DontLogId: true,
			Tags:      []string{"am-dbg"},
		})
	if err != nil {
		return nil, err
	}
	d.Mach = mach
	mach.SetGroups(states.DebuggerGroups, ss)

	// cview UI work runs on the machine's queue via Eval, so match the
	// timeout cview uses for its own event loop
	mach.EvalTimeout = 30 * time.Second

	// self debug
	if p.DebugAddr != "" {
		_ = amhelp.MachDebug(mach, p.DebugAddr, p.LogLevel, false,
			amhelp.SemConfigEnv(true))
	}
	if p.Repl {
		// start a dedicated aRPC server for the REPL, create an addr file
		err = arpc.MachRepl(mach, "", &arpc.ReplOpts{
			AddrDir: p.OutputDir,
			Args:    types.ArgsRpc,
		})
		mach.AddErr(err, nil)
	}
	// mach.AddBreakpoint1(ss.AddressFocused, "", false)
	// mach.AddBreakpoint1(ss.AddressFocused, "", true)
	// mach.AddBreakpoint1(ss.Disposing, "", false)
	// mach.AddBreakpoint1(ss.Disposing, "", true)

	err = d.hSetParams(p)
	if err != nil {
		return nil, err
	}

	// cview TUI app, driven by the debugger's state machine
	d.App, err = cview.NewApplicationWithMach(mach)
	if err != nil {
		return nil, err
	}

	// single sim screen, projected to all enabled UIs
	d.screenMux, err = tclive.NewScreenMux(ctx)
	if err != nil {
		return nil, err
	}
	// screen override (tests, embedders)
	if d.params.Screen != nil {
		d.screenMux.Attach(d.params.Screen, nil, tclive.AttachOpts{})
	}
	// local PTY
	if d.params.Screen == nil && d.params.UiPty {
		screen, err := tcell.NewScreen()
		if err == nil {
			err = screen.Init()
		}
		if err != nil {
			mach.Log("local PTY disabled: %s", err)
		} else {
			d.screenMux.Attach(screen, nil, tclive.AttachOpts{})
		}
	}
	// livepage
	if d.params.UiLivepage {
		w, h := d.screenMux.Size()
		screen, err := tclive.NewScreen(ctx, tclive.Opts{
			Title:           "am-dbg",
			Cols:            w,
			Rows:            h,
			RefreshInterval: 100 * time.Millisecond,
			Live: livepage.Opts{
				Prefix:   livepagePrefix,
				Debounce: 100 * time.Millisecond,
			},
		})
		if err != nil {
			d.screenMux.Fini()
			return nil, err
		}
		d.livepageScreen = screen
		live := &livepageTracker{handler: screen.Handler()}
		client := d.screenMux.Attach(screen, nil, tclive.AttachOpts{
			DeferredSize: true,
			Clients:      live.Clients,
		})
		live.onEmpty = func() {
			// the last browser is gone, follow the other UIs again
			d.screenMux.SetDeferred(client, true)
		}
		d.livepageHandler = live
	}
	d.App.SetScreen(d.screenMux)

	if d.params.Version == "" {
		d.params.Version = "(devel)"
	}

	if d.params.UiWeb {
		d.tracePage, err = traces.NewPage(
			ctx, mach, "/traces", d.params.TracesNetDiff)
		if err != nil {
			d.screenMux.Fini()
			return nil, err
		}
		d.tracePage.Compo().SetOnStateClick(func(state string) {
			d.Mach.Add1(ss.StateNameSelected, Pass(&A{State: state}))
		})
		d.tracePage.Compo().SetOnTimeClick(func(machTime uint64) {
			if d.C == nil {
				return
			}
			id := d.C.Id
			if machTime == 0 {
				machTime = 1
			}
			// TODO find filtered tx around this time value (time may not
			// exist, find the closest one)
			go d.GoToMachAddress(&types.MachAddress{
				MachId:   id,
				MachTime: machTime,
			}, false, true)
		})
	}

	// logging
	semLog := mach.SemLogger()
	if d.params.DbgLogger != nil {
		semLog.SetSimple(d.params.DbgLogger.Printf, d.params.LogLevel)
	} else {
		semLog.SetSimple(log.Printf, d.params.LogLevel)
	}
	semLog.SetArgsMapper(amhelp.LogArgsMapper)

	d.graph, err = amgraph.New(d.Mach)
	if err != nil {
		mach.AddErr(fmt.Errorf("graph init: %w", err), nil)
	}

	// import data TODO state
	if d.params.ImportData != "" {
		d.params.Print("Importing data from %s\nPlease wait...\n",
			d.params.ImportData)
		start := time.Now()
		mach.Log("Importing data from %s", d.params.ImportData)
		d.hImportData(d.params.ImportData)
		if d.Mach.IsErr() {
			d.params.Print("ERROR: %s\n", d.Mach.Err())
		} else {
			mach.Log("Imported data in %s", time.Since(start))
		}
	}

	mach.OnDispose(func(id string, ctx context.Context) {
		d.Dispose()
	})

	return d, nil
}

func (d *Debugger) hSetParams(p types.Params) error {
	mach := d.Mach

	// validate
	if p.LogLevel > am.LogEverything {
		p.LogLevel = am.LogEverything
	}
	if p.FilterLogLevel > am.LogEverything {
		p.FilterLogLevel = am.LogEverything
	}
	p.OutputDiagrams.Value = max(p.OutputDiagrams.Value, p.OutputDiagrams.Value)
	p.OutputDiagConcurrency = max(p.OutputDiagConcurrency, 0)
	p.ViewTimelines.Value = max(p.ViewTimelines.Value, p.ViewTimelines.Value)

	// rain adjusts the default view
	if p.ViewRain && p.StartupView == "tree-log" {
		p.StartupView = "tree-matrix"
	}

	// compute addr
	httpAddr := ""
	sshAddr := ""
	rpcAddr := p.ListenAddr
	if p.ListenAddr != "-1" && p.ListenAddr != "" {
		host, port, err := net.SplitHostPort(p.ListenAddr)
		d.listenHost = host

		// global listen
		if host == "0.0.0.0" {
			listenHost, err := utils.GetGlobalUnicastIp()
			if err != nil {
				return err
			}
			d.listenHost = listenHost
			mach.Log("public host: %s", listenHost)
		}

		if err == nil {
			dbgPort, _ := strconv.Atoi(port)
			httpAddr = host + ":" + strconv.Itoa(dbgPort+1)
			sshAddr = host + ":" + strconv.Itoa(dbgPort+2)

			d.listenAddrRpc = d.listenHost + ":" + strconv.Itoa(dbgPort)
			d.listenAddrHttp = d.listenHost + ":" + strconv.Itoa(dbgPort+1)
			d.listenAddrSsh = d.listenHost + ":" + strconv.Itoa(dbgPort+2)
		}
	}
	if !p.UiSsh {
		sshAddr = ""
	}
	if !p.UiWeb {
		httpAddr = ""
	}
	p.AddrRpc = rpcAddr
	p.AddrHttp = httpAddr
	p.AddrSsh = sshAddr
	p.UiSsh = p.UiSsh && sshAddr != ""
	p.UiWeb = p.UiWeb && httpAddr != ""
	if p.UiLivepage && !p.UiWeb {
		mach.Log("--ui-livepage requires --ui-web, disabling")
	}
	p.UiLivepage = p.UiLivepage && p.UiWeb && httpAddr != ""
	p.TailMode = p.TailMode && p.MachUrl == ""
	p.Version = utils.GetVersion()

	// default filters
	if p.Filters == nil {
		p.Filters = &types.Filters{
			LogLevel:           p.FilterLogLevel,
			SkipOutGroup:       p.FilterGroup,
			SkipCanceledTx:     p.FilterCanceledTx,
			SkipAutoTx:         p.FilterAutoTx,
			SkipAutoCanceledTx: p.FilterAutoCanceledTx,
			SkipEmptyTx:        p.FilterEmptyTx,
			SkipHealthTx:       p.FilterHealthTx,
			SkipQueuedTx:       p.FilterQueuedTx,
			SkipChecks:         p.FilterChecks,
			SkipErrs:           p.FilterErrs,
			SkipRpcMach:        p.FilterRpcMachs,
		}
	}
	d.statesFromFilters(p.Filters)

	// other defaults
	if p.Print == nil {
		p.Print = func(txt string, args ...any) {
			fmt.Printf(txt, args...)
		}
	}
	if p.FilterDisconn {
		d.Mach.Add1(ss.FilterDisconn, nil)
	} else {
		d.Mach.Remove1(ss.FilterDisconn, nil)
	}
	if p.FilterReaderGroup {
		d.Mach.Add1(ss.FilterReaderGroup, nil)
	} else {
		d.Mach.Remove1(ss.FilterReaderGroup, nil)
	}

	// TODO avoid globals
	var err error
	if p.ViewTheme == "light" {
		theme, err = mapToTheme(themeLight, false)
	} else {
		theme, err = mapToTheme(themeDark, true)
	}
	if err != nil {
		return err
	}

	// apply theme to defaults
	theme.Apply()

	// clipboard
	if p.EnableClipboard {
		clip, err := clipper.GetClipboard(clipper.Clipboards...)
		if err != nil {
			mach.AddErr(fmt.Errorf("clipboard init: %w", err), nil)
		}
		d.clip = clip
	}

	// TODO dispose old files

	// ensure dirs exist
	err = os.MkdirAll(path.Join(p.OutputDir, "diagrams"), 0o755)
	if err != nil {
		return err
	}
	err = os.MkdirAll(path.Join(p.OutputDir, "call-log"), 0o755)
	if err != nil {
		return err
	}

	// client list file
	if p.OutputClients {
		p := path.Join(p.OutputDir, "clients.md")
		clientListFile, err := os.Create(p)
		if err != nil {
			mach.AddErr(err, nil)
		}
		d.clientListFile = clientListFile
	}

	// graph files
	if p.OutputGraph {
		loc := path.Join(p.OutputDir, "graph.md")
		d.graphFileMd, err = os.Create(loc)
		if err != nil {
			mach.AddErr(err, nil)
		}
		loc = path.Join(p.OutputDir, "graph.xml")
		d.graphFileMgml, err = os.Create(loc)
		if err != nil {
			mach.AddErr(err, nil)
		}
	}

	// expand links
	d.logReaderExpanded["__link_nodes"] = p.ViewExpandLinks

	// SAVE
	d.params = p
	d.paramsSave()

	// log file
	if p.OutputLog {
		d.hInitLogFile()
	}

	// external JSONL machine lines for the selected ctx:// URL
	if p.JsonlFile != "" {
		if err := d.hInitJsonlCtx(p); err != nil {
			return err
		}
	}

	// tx files
	if p.OutputTx {
		if err := d.hInitTxFile(); err != nil {
			return err
		}
	}

	// stack trace file
	if p.OutputStackTrace {
		if err := d.hInitStackTraceFile(); err != nil {
			return err
		}
	}

	// mach file
	if p.OutputMach {
		if err := d.hInitMachFile(); err != nil {
			return err
		}
	}

	if p.OutputDiagrams != types.ParamsOutputDiagramsNone {
		if err := d.hInitDiagFiles(); err != nil {
			return err
		}
	}

	return nil
}

// params save updates the read-only public params
func (d *Debugger) paramsSave() {
	clone := d.params
	d.Params.Store(&clone)
}

func (d *Debugger) hInitTxFile() error {
	// markdown
	loc := path.Join(d.params.OutputDir, "tx.md")
	txFile, err := os.Create(loc)
	if err != nil {
		return err
	}
	d.txFileMd = txFile

	return nil
}

func (d *Debugger) hCloseTxFile() error {
	if d.txFileMd == nil {
		return nil
	}
	return d.txFileMd.Close()
}

func (d *Debugger) hUpdateTxFile() error {
	if !d.params.OutputTx || d.txFileMd == nil || d.C == nil ||
		d.C.MsgStruct == nil {
		return nil
	}

	tx := d.hCurrentTx()
	if tx == nil {
		_ = d.txFileMd.Truncate(0)
		return nil
	}

	index := d.C.MsgStruct.StatesIndex
	_ = d.txFileMd.Truncate(0)
	_, err := d.txFileMd.WriteAt([]byte(tx.TxString(index)), 0)
	return err
}

func (d *Debugger) hInitStackTraceFile() error {
	loc := path.Join(d.params.OutputDir, "stacktrace.md")
	f, err := os.Create(loc)
	if err != nil {
		return err
	}
	d.stackTraceFileMd = f

	return nil
}

func (d *Debugger) hCloseStackTraceFile() error {
	if d.stackTraceFileMd == nil {
		return nil
	}
	return d.stackTraceFileMd.Close()
}

// hUpdateStackTraceFile writes the stack trace of the current queued mutation
// into stacktrace.md, or truncates the file when there's none.
func (d *Debugger) hUpdateStackTraceFile() error {
	if !d.params.OutputStackTrace || d.stackTraceFileMd == nil || d.C == nil {
		return nil
	}

	trace := ""
	if tx := d.hCurrentTx(); tx != nil {
		trace = tx.StackTrace
	}

	_ = d.stackTraceFileMd.Truncate(0)
	_, err := d.stackTraceFileMd.WriteAt([]byte(trace), 0)
	return err
}

func (d *Debugger) hInitMachFile() error {
	loc := path.Join(d.params.OutputDir, "mach.yml")
	machFile, err := os.Create(loc)
	if err != nil {
		return err
	}
	d.machFileYml = machFile

	schemaLoc := path.Join(d.params.OutputDir, "schema.yml")
	schemaFile, err := os.Create(schemaLoc)
	if err != nil {
		_ = machFile.Close()
		d.machFileYml = nil
		return err
	}
	d.schemaFileYml = schemaFile

	return nil
}

func (d *Debugger) hCloseMachFile() error {
	var err error

	if d.machFileYml != nil {
		err = d.machFileYml.Close()
		d.machFileYml = nil
	}

	if d.schemaFileYml != nil {
		if closeErr := d.schemaFileYml.Close(); err == nil {
			err = closeErr
		}
		d.schemaFileYml = nil
	}

	return err
}

// hExportMach export tmp/mach.yml file
func (d *Debugger) hExportMach() error {
	if !d.params.OutputMach || d.machFileYml == nil || d.C == nil ||
		d.C.MsgStruct == nil {

		return nil
	}

	tx := d.hCurrentTx()
	var machTime am.Time
	var qTick uint64
	var machTick uint32

	if tx != nil {
		machTime = tx.Clocks
		qTick = tx.QueueTick
		if d.C.CursorTx1 > 0 {
			machTick = uint32(d.C.CursorTx1 - 1)
		}
	} else {
		machTime = make(am.Time, len(d.C.MsgStruct.StatesIndex))
	}

	ser := &am.Serialized{
		ID:          d.C.Id,
		StateNames:  d.C.MsgStruct.StatesIndex,
		Time:        machTime,
		QueueTick:   qTick,
		MachineTick: machTick,
	}

	data, err := yaml.Marshal(ser)
	if err != nil {
		return err
	}

	_ = d.machFileYml.Truncate(0)
	_, err = d.machFileYml.WriteAt(data, 0)
	if err != nil {
		return err
	}

	if d.schemaFileYml == nil {
		return nil
	}

	schemaData, err := yaml.Marshal(d.C.MsgStruct.States)
	if err != nil {
		return err
	}

	_ = d.schemaFileYml.Truncate(0)
	_, err = d.schemaFileYml.WriteAt(schemaData, 0)
	return err
}

func (d *Debugger) hInitLogFile() {
	p := path.Join(d.params.OutputDir, logFile)
	logFile, err := os.Create(p)
	if err != nil {
		d.Mach.AddErr(err, nil)
		return
	}
	d.logFile = logFile
}

// TODO error
func (d *Debugger) hCloseLogFile() {
	d.logFileMx.Lock()
	defer d.logFileMx.Unlock()
	d.Mach.AddErr(d.logFile.Close(), nil)
	d.logFile = nil
}

func (d *Debugger) hCloseCallLogFiles() {
	for _, f := range d.callLogFiles {
		f.Close()
	}
	d.callLogFiles = make(map[string]*os.File)
}

func (d *Debugger) hInitDiagFiles() error {
	dir := d.params.OutputDir
	diagDir := path.Join(dir, "diagrams")
	var err error

	// TODO CLI flag

	// D2
	txD2File := path.Join(diagDir, "steps.d2")
	d.diagStepsFileD2, err = os.Create(txD2File)
	if err != nil {
		return nil
	}
	txD2SvgFile := path.Join(diagDir, "steps.d2.svg")
	d.diagStepsFileD2Svg, err = os.Create(txD2SvgFile)
	if err != nil {
		return err
	}

	// mermaid
	txMermaidFile := path.Join(diagDir, "steps.mermaid")
	d.diagStepsFileMermaid, err = os.Create(txMermaidFile)
	if err != nil {
		return err
	}
	txMermaidAsciiFile := path.Join(diagDir, "steps.mermaid.txt")
	d.diagStepsFileMermaidAscii, err = os.Create(txMermaidAsciiFile)
	if err != nil {
		return err
	}

	return nil
}

func (d *Debugger) hCloseDiagFiles() {
	if d.diagStepsFileD2Svg == nil {
		return
	}
	d.diagStepsFileD2Svg.Close()
	d.diagStepsFileD2.Close()
	d.diagStepsFileMermaid.Close()
	d.diagStepsFileMermaidAscii.Close()
}

// hSetCursor1 sets the tx cursor, 1-based.
// TODO take ctx, not e, use e.SwapArgs
func (d *Debugger) hSetCursor1(e *am.Event, args *A) {
	cursor1 := args.Cursor1
	skipHistory := args.SkipHistory
	trimHistory := args.TrimHistory
	filterBack := args.FilterBack
	c := d.C
	tx := d.hCurrentTx()

	// ctx TODO take ctx instead of self-cancel
	if d.ctxCancelCursor != nil {
		d.ctxCancelCursor()
	}
	d.ctxCursor, d.ctxCancelCursor = context.WithCancel(d.Mach.Context())
	ctx := am.EvToCtx(d.ctxCursor, e)

	// TODO optimize for no-change?
	c.CursorTx1 = d.hFilterTxCursor1(c, cursor1, filterBack)

	if d.HistoryCursor == 0 && !skipHistory {
		d.hPrependHistory(d.hGetMachAddress())
	} else if trimHistory {
		d.hTrimHistory()
	}

	// debug
	// d.State.DbgLogger.Printf("HistoryCursor: %d\n", d.HistoryCursor)
	// d.State.DbgLogger.Printf("History: %v\n", d.History)

	d.lastScrolledTxTime = time.Time{}
	if tx != nil {
		d.Mach.EvAdd1(e, ss.TxSelected, nil)
		tx := d.hCurrentTx()
		if tx != nil {
			d.lastScrolledTxTime = *tx.Time
		}
		_ = d.hUpdateTxFile()
		_ = d.hUpdateStackTraceFile()

		// diagram steps
		if d.params.OutputDiagrams != types.ParamsOutputDiagramsNone &&
			tx != nil {

			d.Mach.GoAfter(d.ctxCursor, time.Second/2, func() {
				parsed := c.TxParsed(c.CursorTx1 - 1)
				// TODO parsed msg nil
				if parsed == nil {
					err := fmt.Errorf("parsed tx missing for %s", tx.ID)
					d.Mach.AddErrState(ss.ErrDiagrams, err, nil)
					return
				}

				// render diagram
				d.hDiagramsStepsRendering(ctx, tx, parsed)
				// TODO update state diagram
			})
		}
	} else {
		d.Mach.EvRemove1(e, ss.TxSelected, nil)
	}

	// update markes and maybe toolbar
	if d.hUpdateTimelineMarker() {
		d.hUpdateToolbar()
	}

	d.hUpdateTraces(ctx)

	// narrow the external JSONL by the selected ctx:// URL
	d.hScheduleJsonlUpdate()

	// diagrams
	d.Mach.GoAfter(ctx, time.Second, func() {
		if err := d.diagramsMachUpdating(ctx); err != nil {
			d.Mach.EvAddErrState(e, ss.ErrDiagrams, err, nil)
			return
		}
	})
	d.Mach.GoAfter(ctx, time.Second, func() {
		if err := d.diagramsStateUpdating(ctx); err != nil {
			d.Mach.EvAddErrState(e, ss.ErrDiagrams, err, nil)
			return
		}
	})
}

func (d *Debugger) hUpdateGraphHash() {
	schemas := ""
	for _, c := range d.Clients {
		schemas += amhelp.SchemaHash(c.MsgStruct.States)
	}

	d.graphHash = am.Hash(schemas, 20)
}

// hGetMachAddress returns the address of the currently visible view (mach, tx).
func (d *Debugger) hGetMachAddress() *types.MachAddress {
	c := d.C
	if c == nil {
		return nil
	}
	a := &types.MachAddress{
		MachId: c.Id,
	}
	// TODO getter
	if c.CursorTx1 > 0 {
		tx := c.MsgTxs[c.CursorTx1-1]
		a.TxId = tx.ID
		a.MachTime = tx.TimeSum()
		// TODO queue tick
	}

	// GET params
	a.State = c.SelectedState
	a.Group = c.SelectedGroup

	return a
}

// GoToMachAddress tries to render a view of the provided address (mach, tx).
// Blocks. TODO state: GoToMachAddr, MachAddr
func (d *Debugger) GoToMachAddress(
	addr *types.MachAddress, skipHistory bool, preserveGroup bool,
) bool {
	// TODO should be an async state
	// TODO ctx
	ctx := context.TODO()

	if addr.MachId == "" {
		return false
	}

	if preserveGroup {
		addr.Group = *d.selectedGroup.Load()
	}

	var wait <-chan struct{}
	mach := d.Mach

	// select the target mach, if not selected
	// TODO race
	c := d.C
	if c == nil || c.Id != addr.MachId {
		// TODO extract as amhelp.WhenNextActive
		if mach.Is1(ss.ClientSelected) {
			// TODO next active in ()
			wait = mach.WhenTicks(ss.ClientSelected, 2, ctx)
		} else {
			wait = mach.When1(ss.ClientSelected, ctx)
		}
		res := mach.Add1(ss.SelectingClient, Pass(&A{
			ClientId: addr.MachId,
		}))
		if res == am.Canceled {
			return false
		}
	} else {
		wait = mach.When1(ss.ClientSelected, ctx)
	}

	// TODO timeout
	select {
	case <-wait:
	case <-time.After(time.Second):
		return false
	}

	if addr.TxId != "" {
		scrollArgs := &A{
			TxId: addr.TxId,
		}
		mach.Add1(ss.ScrollToTx, Pass(scrollArgs))

	} else if addr.MachTime != 0 {
		txIdx := d.C.TxAtMachTime(addr.MachTime)
		tx := d.C.Tx(txIdx)
		if tx == nil {
			return false
		}
		mach.Add1(ss.ScrollToTx, Pass(&A{
			TxId: tx.ID,
		}))

	} else if !addr.HumanTime.IsZero() {
		tx := c.Tx(c.TxAtHTime(addr.HumanTime))
		mach.Add1(ss.ScrollToTx, Pass(&A{
			TxId: tx.ID,
		}))

	} else if addr.QueueTick != 0 {
		tx := c.Tx(c.TxAtQueueTick(addr.QueueTick))
		mach.Add1(ss.ScrollToTx, Pass(&A{
			TxId: tx.ID,
		}))

	} else if addr.IsCtx && addr.State != "" {
		tx := c.Tx(c.TxAtStateTick(addr.State, addr.StateTick))
		if tx != nil {
			mach.Add1(ss.ScrollToTx, Pass(&A{
				TxId: tx.ID,
			}))
		}
	}

	// TODO needed?
	d.Mach.Eval("GoToMachAddress", func() {
		d.hUpdateAddressBar()
	}, nil)

	// GET params
	if addr.State != "" {
		d.Mach.Add1(ss.StateNameSelected, Pass(&A{
			State: addr.State,
		}))
	}
	if addr.Group != "" {
		// TODO fix group IDs, merge with SetGroupState
		d.Mach.Eval("GoToMachAddress", func() {
			label := ""
			for l := range c.MsgStruct.Groups {
				if types.NormalizeGroupName(l) == types.NormalizeGroupName(addr.Group) {
					label = l
					break
				}
			}
			d.selectedGroup.Store(&label)
			c.SelectedGroup = label
			d.hBuildSchemaTree()
			d.hUpdateSchemaTree()
			d.hUpdateTreeGroups()
			d.Mach.Add(am.S{ss.ToolToggled, ss.UpdateLogScheduled}, Pass(&A{
				FilterTxs:     true,
				LogRebuildEnd: len(c.MsgTxs),
			}))
		}, nil)
	} else {
		d.Mach.Add1(ss.SetGroup, Pass(&A{
			Group: "all",
		}))
	}

	return true
}

// func (d *Debugger) hSetCursor1(
//   cursor int, cursorStep int, skipHistory bool,
// ) {
// 	if d.C.CursorTx1 == cursor {
// 		return
// 	}
//
// 	// TODO validate
// 	d.C.CursorTx1 = cursor
//
// 	if d.HistoryCursor == 0 && !skipHistory {
// 		// add current mach if needed
// 		if len(d.History) > 0 && d.History[0].MachId != d.C.id {
// 			d.hPrependHistory(d.hGetMachAddress())
// 		}
// 		// keeping the current tx as history head
// 		if tx := d.C.tx(d.C.CursorTx1 - 1); tx != nil {
// 			// dup the current machine if tx differs
// 			if len(d.History) > 1 && d.History[1].MachId == d.C.id &&
// 				d.History[1].TxId != tx.ID {
//
// 				d.hPrependHistory(d.History[0].Clone())
// 			}
// 			if len(d.History) > 0 {
// 				d.History[0].TxId = tx.ID
// 			}
// 		}
// 	}
//
// 	// debug
// 	// d.Params.DbgLogger.Printf("HistoryCursor: %d\n", d.HistoryCursor)
// 	// d.Params.DbgLogger.Printf("History: %v\n", d.History)
//
// 	if cursor == 0 {
// 		d.lastScrolledTxTime = time.Time{}
// 	} else {
// 		tx := d.hCurrentTx()
// 		d.lastScrolledTxTime = *tx.Time
//
// 		// tx file
// 		if d.Params.OutputTx {
// 			index := d.C.MsgStruct.StatesIndex
// 			_, _ = d.txListFile.WriteAt([]byte(tx.TxString(index)), 0)
// 		}
// 	}
//
// 	// reset the step timeline
// 	// TODO validate
// 	d.C.CursorStep1 = cursorStep
// 	d.Mach.Remove1(ss.TimelineStepsScrolled, nil)
// }

func (d *Debugger) hRemoveHistory(clientId string) {
	hist := make([]*types.MachAddress, 0)
	for i, item := range d.History {
		if i <= d.HistoryCursor && d.HistoryCursor > 0 {
			d.HistoryCursor--
		}
		if item.MachId == clientId {
			continue
		}

		hist = append(hist, item)
	}

	d.History = hist
}

func (d *Debugger) hPrependHistory(addr *types.MachAddress) {
	// add hist if URL changes (excl GET params)
	if len(d.History) > 0 && d.History[0].StringBase() == addr.StringBase() {
		return
	}
	d.History = slices.Concat([]*types.MachAddress{addr}, d.History)
	// dbg := make([]string, len(d.History))
	// for i := range d.History {
	// 	dbg[i] = d.History[i].String()
	// }
	// dump.Println(dbg)
	d.hTrimHistory()
}

// hTrimHistory will trim the head to the current position, making it the newest
// entry
func (d *Debugger) hTrimHistory() {
	// remove head
	if d.HistoryCursor > 0 {
		rm := d.HistoryCursor
		if rm >= len(d.History) {
			rm = len(d.History)
		}
		d.History = d.History[rm:]
	}

	// prepend
	d.HistoryCursor = 0
	if len(d.History) > 100 {
		d.History = d.History[100:]
	}

	// debug
	// d.Params.DbgLogger.Printf("HistoryCursor: %d\n", d.HistoryCursor)
	// d.Params.DbgLogger.Printf("History: %v\n", d.History)
}

func (d *Debugger) hGetClient(machId string) *Client {
	if d.Clients == nil {
		return nil
	}
	c, ok := d.Clients[machId]
	if !ok {
		return nil
	}

	return c
}

func (d *Debugger) hGetClientTx(
	machId, txId string,
) (*Client, *dbg.DbgMsgTx) {
	c := d.hGetClient(machId)
	if c == nil {
		return nil, nil
	}
	idx := c.TxIndex(txId)
	if idx < 0 {
		return nil, nil
	}
	tx := c.Tx(idx)
	if tx == nil {
		return nil, nil
	}

	return c, tx
}

// Client returns the current Client. Thread safe via Eval().
func (d *Debugger) Client() (*Client, error) {
	// SelectingClient locks d.C TODO amhelp.WaitForAll
	<-d.Mach.WhenNot1(ss.SelectingClient, nil)

	c, _ := amhelp.EvalGetter(nil, "Client", 3, d.Mach,
		func() (*Client, error) {
			return d.C, nil
		})

	if c == nil {
		return nil, fmt.Errorf("no client selected")
	}
	return c, nil
}

// NextTx returns the next transition. Thread safe via Eval().
func (d *Debugger) NextTx() *dbg.DbgMsgTx {
	// SelectingClient locks d.C
	<-d.Mach.WhenNot1(ss.SelectingClient, nil)

	tx, _ := amhelp.EvalGetter(d.Mach.Context(), "NextTx", 3, d.Mach,
		func() (*dbg.DbgMsgTx, error) {
			return d.hNextTx(), nil
		})

	return tx
}

func (d *Debugger) hNextTx() *dbg.DbgMsgTx {
	idx := d.hNextTxIdx()
	if idx < 0 {
		return nil
	}
	return d.C.MsgTxs[idx]
}

func (d *Debugger) hNextTxIdx() int {
	c := d.C
	if c == nil {
		return -1
	}

	return d.hFilterTxCursor1(c, c.CursorTx1+1, false) - 1
}

// CurrentTx returns the current transition. Thread safe via Eval().
func (d *Debugger) CurrentTx() *dbg.DbgMsgTx {
	var tx *dbg.DbgMsgTx

	// SelectingClient locks d.C
	<-d.Mach.WhenNot1(ss.SelectingClient, nil)

	// TODO eval to getter
	d.Mach.Eval("CurrentTx", func() {
		tx = d.hCurrentTx()
	}, nil)

	// TODO confirm tx != nil, return err
	return tx
}

func (d *Debugger) hCurrentTx() *dbg.DbgMsgTx {
	c := d.C
	if c == nil {
		return nil
	}

	if c.CursorTx1 == 0 || len(c.MsgTxs) < c.CursorTx1 {
		return nil
	}

	return c.MsgTxs[c.CursorTx1-1]
}

func (d *Debugger) hCurrentTxParsed() *types.MsgTxParsed {
	c := d.C
	if c == nil {
		return nil
	}

	if c.CursorTx1 == 0 || len(c.MsgTxsParsed) < c.CursorTx1 {
		return nil
	}

	return d.C.MsgTxsParsed[d.C.CursorTx1-1]
}

// PrevTx returns the previous transition. Thread safe via Eval().
func (d *Debugger) PrevTx() *dbg.DbgMsgTx {
	<-d.Mach.WhenNot1(ss.SelectingClient, nil)

	tx, _ := amhelp.EvalGetter(nil, "PrevTx", 3, d.Mach,
		func() (*dbg.DbgMsgTx, error) {
			return d.hPrevTx(), nil
		})

	// TODO confirm tx != nil, return err
	return tx
}

func (d *Debugger) hPrevTx() *dbg.DbgMsgTx {
	idx := d.hPrevTxIdx()
	if idx < 0 {
		return nil
	}
	return d.C.MsgTxs[idx]
}

func (d *Debugger) hPrevTxIdx() int {
	c := d.C
	if c == nil {
		return -1
	}

	return d.hFilterTxCursor1(c, c.CursorTx1-1, true) - 1
}

func (d *Debugger) hConnectedClients() int {
	// if only 1 client connected, select it (if SelectConnected == true)
	var conns int
	for _, c := range d.Clients {
		if c.Connected.Load() {
			conns++
		}
	}

	return conns
}

func (d *Debugger) MachAddr() *types.MachAddress {
	addr, _ := amhelp.EvalGetter(d.Mach.Context(), "MachAddr", 3, d.Mach,
		func() (*types.MachAddress, error) {
			if d.C == nil {
				return nil, fmt.Errorf("no client selected")
			}

			ret := &types.MachAddress{
				MachId: d.C.Id,
			}
			if d.C.CursorTx1 > 0 {
				tx := d.C.MsgTxs[d.C.CursorTx1-1]
				ret.TxId = tx.ID
				ret.MachTime = d.C.MsgTxsParsed[d.C.CursorTx1-1].TimeSum
				ret.HumanTime = *tx.Time
				ret.QueueTick = tx.QueueTick
			}
			if d.C.SelectedGroup != "" {
				ret.Group = d.C.SelectedGroup
			}

			return ret, nil
		})

	return addr
}

func (d *Debugger) Dispose() {
	if d.ctxJsonlCancel != nil {
		d.ctxJsonlCancel()
	}
	if d.jsonlCtx != nil {
		_ = d.jsonlCtx.close()
		d.jsonlCtx = nil
	}

	// TODO switch to Disposed mixin
	// logger
	logger := d.params.DbgLogger
	if logger != nil {
		// check if the logger is writing to a file
		if file, ok := logger.Writer().(*os.File); ok {
			file.Close()
		}
	}
}

func (d *Debugger) Start() {
	d.Mach.Add1(ss.Start, nil)
}

// TODO state: SetOptsState
func (d *Debugger) SetFilterLogLevel(lvl am.LogLevel) {
	d.Mach.Eval("SetFilterLogLevel", func() {
		d.params.Filters.LogLevel = lvl

		// process the toolbarItem change
		d.Mach.Add1(ss.ToolToggled, nil)
		d.hUpdateSchemaLogGrid()
		d.Mach.Add1(ss.UpdateFocus, nil)
		d.hRedrawFull(false)
	}, nil)
}

// TODO state: ImportingData, DataImported
func (d *Debugger) hImportData(filename string) {
	// TODO show error msg (for dump old formats)

	// support URLs
	var reader *bufio.Reader
	u, err := url.Parse(filename)
	if err == nil && u.Host != "" {

		// download
		resp, err := http.Get(filename)
		if err != nil {
			d.Mach.AddErr(err, nil)
			return
		}
		reader = bufio.NewReader(resp.Body)
	} else {

		// read from fs
		fr, err := os.Open(filename)
		if err != nil {
			d.Mach.AddErr(err, nil)
			return
		}
		defer fr.Close()
		reader = bufio.NewReader(fr)
	}

	// decompress brotli
	brReader := brotli.NewReader(reader)

	// decode gob
	decoder := gob.NewDecoder(brReader)
	var res []*server.Exportable
	err = decoder.Decode(&res)
	if err != nil {
		d.Mach.AddErr(fmt.Errorf("import failed: %w", err), nil)
		return
	}

	// parse the data
	for _, data := range res {
		id := data.MsgStruct.ID
		d.Clients[id] = newClientExported(id, data)
		if d.graph != nil {
			err := d.graph.AddMachine(amgraph.MsgDbgToMach(data.MsgStruct))
			if err != nil {
				d.Mach.AddErr(fmt.Errorf("import failed: %w", err), nil)
				return
			}
		}
		d.Mach.Add1(ss.InitClient, Pass(&A{
			Id: id,
		}))
		for i := range data.MsgTxs {
			d.hParseMsg(d.Clients[id], i)
		}
	}

	// update graph file
	amgraph.AddErrGraph(nil, d.Mach,
		d.hUpdateGraphFile(nil))

	// GC
	runtime.GC()
}

// ///// ///// /////

// ///// PRIV

// ///// ///// /////

func (d *Debugger) hUpdateToolbar() {
	f := fmt.Sprintf

	// tx filters
	for i, row := range d.toolbarItems {
		focused := d.Mach.Is1(ss.Toolbar1Focused)
		switch i {
		case 1:
			focused = d.Mach.Is1(ss.Toolbar2Focused)
		case 2:
			focused = d.Mach.Is1(ss.Toolbar3Focused)
		case 3:
			focused = d.Mach.Is1(ss.Toolbar4Focused)
		}

		for ii, item := range row {
			text := ""
			_, sel := d.toolbars[i].GetSelection()

			// checked
			esc := cview.Escape
			if item.active != nil && item.active() {
				if item.activeLabel != nil {
					text += f(" [::b]%s[::-]", esc("["+item.activeLabel()+"]"))
				} else {
					text += f(" [::b]%s[::-]", esc("[X]"))
				}

				// button - dedicated icon
			} else if item.active == nil && item.icon != "" {
				text += f(" ["+theme.Grey+"]%s[-]%s["+theme.Grey+"]%s[-]",
					esc("["), item.icon, esc("]"))

				// unchecked
			} else if item.active == nil {
				text += f(" [" + theme.Grey + "][ ][-]")

				// button - default icon
			} else {
				text += f(" [ ]")
			}

			// focused
			if sel != -1 && d.toolbarItems[i][sel].id == item.id && focused {
				text += "[" + theme.White + "]" + item.label
			} else if !focused {
				text += f("[%s]%s", theme.Grey, item.label)
			} else {
				text += f("%s", item.label)
			}

			cell := d.toolbars[i].GetCell(0, ii)
			cell.SetText(text)
			cell.SetTextColor(tcell.GetColor(theme.White))
			d.toolbars[i].SetCell(0, ii, cell)
		}
	}
}

func (d *Debugger) hUpdateAddressBar() {
	machId := ""
	machConn := false
	txId := ""
	stepId := ""
	if d.C != nil {
		machId = d.C.Id
		if d.C.CursorTx1 > 0 {
			// TODO conflict with GC?
			txId = d.C.MsgTxs[d.C.CursorTx1-1].ID
		}
		machConn = d.C.Connected.Load()
	}

	// copy
	copyCell := d.addressBar.GetCell(0, colCopy)
	copyCell.SetBackgroundColor(tcell.GetColor(theme.LightGrey))
	copyCell.SetTextColor(tcell.GetColor(theme.BgPrimary))
	if machId == "" {
		copyCell.SetSelectable(false)
		copyCell.SetBackgroundColor(tcell.ColorDefault)
	} else {
		copyCell.SetSelectable(true)
	}
	pasteCell := d.addressBar.GetCell(0, colPaste)
	pasteCell.SetTextColor(tcell.GetColor(theme.BgPrimary))
	pasteCell.SetBackgroundColor(tcell.GetColor(theme.LightGrey))

	// history fwd
	fwdCell := d.addressBar.GetCell(0, colNext)
	fwdCell.SetBackgroundColor(tcell.GetColor(theme.LightGrey))
	fwdCell.SetTextColor(tcell.GetColor(theme.BgPrimary))
	fwdMachCell := d.addressBar.GetCell(0, colNextMach)
	fwdMachCell.SetBackgroundColor(tcell.GetColor(theme.LightGrey))
	fwdMachCell.SetTextColor(tcell.GetColor(theme.BgPrimary))
	fwdMachCell.SetSelectable(true)
	if d.HistoryCursor > 0 {
		fwdCell.SetSelectable(true)
	} else {
		fwdCell.SetSelectable(false)
		fwdCell.SetTextColor(tcell.GetColor(theme.Grey))
		fwdCell.SetBackgroundColor(tcell.ColorDefault)
	}

	// scan until machId changes
	nextMach := false
	for i := d.HistoryCursor; i > 0; i-- {
		if d.History[i].MachId != d.History[i-1].MachId {
			nextMach = true
			break
		}
	}
	if !nextMach {
		fwdMachCell.SetSelectable(false)
		fwdMachCell.SetTextColor(tcell.GetColor(theme.Grey))
		fwdMachCell.SetBackgroundColor(tcell.ColorDefault)
	}

	// history back
	backCell := d.addressBar.GetCell(0, colPrev)
	backCell.SetBackgroundColor(tcell.GetColor(theme.LightGrey))
	backCell.SetTextColor(tcell.GetColor(theme.BgPrimary))
	backMachCell := d.addressBar.GetCell(0, colPrevMach)
	backMachCell.SetBackgroundColor(tcell.GetColor(theme.LightGrey))
	backMachCell.SetTextColor(tcell.GetColor(theme.BgPrimary))
	backMachCell.SetSelectable(true)
	if d.HistoryCursor < len(d.History)-1 {
		backCell.SetSelectable(true)
	} else {
		backCell.SetSelectable(false)
		backCell.SetTextColor(tcell.GetColor(theme.Grey))
		backCell.SetBackgroundColor(tcell.ColorDefault)
	}

	prevMach := false
	// scan until machId changes
	for i := d.HistoryCursor; i < len(d.History)-1; i++ {
		if d.History[i].MachId != d.History[i+1].MachId {
			prevMach = true
			break
		}
	}
	if !prevMach {
		backMachCell.SetSelectable(false)
		backMachCell.SetTextColor(tcell.GetColor(theme.Grey))
		backMachCell.SetBackgroundColor(tcell.ColorDefault)
	}

	// detect clipboard
	if d.clip == nil {
		copyCell.SetTextColor(tcell.GetColor(theme.Grey))
		copyCell.SetSelectable(false)
		copyCell.SetBackgroundColor(tcell.ColorDefault)
		pasteCell.SetTextColor(tcell.GetColor(theme.Grey))
		pasteCell.SetSelectable(false)
		pasteCell.SetBackgroundColor(tcell.ColorDefault)
	}

	// address
	machColor := "[" + theme.Grey + "]"
	if machConn {
		machColor = "[" + theme.Active + "]"
	}
	addrCell := d.addressBar.GetCell(0, colAddr)
	if machId != "" && txId != "" {
		s := ""
		if stepId != "" {
			s = "/" + stepId
		}
		addrCell.SetText(machColor + "mach://[-][::u]" + machId +
			"[::-][" + theme.Grey + "]/" + txId + s)
	} else if machId != "" {
		addrCell.SetText(machColor + "mach://[-][::u]" + machId)
	} else {
		addrCell.SetText("[" + theme.Grey + "]mach://[-]")
	}

	// tags
	tags := ""
	if machId != "" {
		if len(d.C.MsgStruct.Tags) > 0 {
			tags += "[::b]#[::-]" + strings.Join(d.C.MsgStruct.Tags, " [::b]#[::-]")
		}
		parentTags := d.hGetParentTags(d.C, nil)
		if len(parentTags) > 0 {
			if tags != "" {
				tags += " ... "
			}
			tags += "[::b]#[::-]" + strings.Join(parentTags, " [::b]#[::-]")
		}
	}
	d.tagsBar.SetText(tags)
}

// hUpdateViews updates the contents of the currentl visible view.
func (d *Debugger) hUpdateViews(immediate bool) {
	if d.contentPanels == nil {
		return
	}
	switch d.Mach.Switch(states.DebuggerGroups.Views) {

	case ss.MatrixView:
		d.hUpdateMatrix()
		d.contentPanels.HidePanel("tree-log")
		d.contentPanels.HidePanel("tree-matrix")

		d.contentPanels.ShowPanel("matrix")

	case ss.TreeMatrixView:
		d.hUpdateMatrix()
		d.hUpdateSchemaTree()
		d.contentPanels.HidePanel("matrix")
		d.contentPanels.HidePanel("tree-log")

		d.contentPanels.ShowPanel("tree-matrix")

	case ss.TreeLogView:
		fallthrough
	default:
		d.hUpdateSchemaTree()
		if immediate {
			d.Mach.Add1(ss.UpdateLogScheduled, nil)
		} else {
			d.Mach.Add1(ss.UpdateLogScheduled, nil)
		}
		d.contentPanels.HidePanel("matrix")
		d.contentPanels.HidePanel("tree-matrix")

		d.contentPanels.ShowPanel("tree-log")
	}
}

// TODO remove?
// hMemorizeTxTime will memorize the current tx time
// func (d *Debugger) hMemorizeTxTime(c *Client) {
// 	if c.CursorTx1 > 0 && c.CursorTx1 <= len(c.MsgTxs) {
// 		d.lastScrolledTxTime = *c.MsgTxs[c.CursorTx1-1].Time
// 	}
// }

func (d *Debugger) hParseMsg(c *Client, idx int) {
	// TODO memorize state start, add API for state end, for traces view

	// TODO verify connId
	msgTx := c.MsgTxs[idx]

	// TODO confirm full inheritance of ssam.DisposedStates
	disposed := ssam.DisposedStates.Disposed
	if msgTx.ActiveStates(c.MsgStruct.StatesIndex).Has(disposed) {
		d.Mach.Add1(ss.DisconnectEvent, Pass(&types.A{
			ConnId: c.ConnId,
		}))
	}

	var sum uint64
	for _, v := range msgTx.Clocks {
		sum += v
	}
	index := c.MsgStruct.StatesIndex
	prevTx := &dbg.DbgMsgTx{}
	prevTxParsed := &types.MsgTxParsed{}
	if len(c.MsgTxs) > 1 && idx > 0 {
		prevTx = c.MsgTxs[idx-1]
		prevTxParsed = c.MsgTxsParsed[idx-1]
	}

	// cast to Transition
	fakeTx := &am.Transition{
		TimeBefore: prevTx.Clocks,
		TimeAfter:  msgTx.Clocks,
		Steps:      msgTx.Steps,
	}

	// err if TimeAfter < TimeBefore, fake the rest
	after := fakeTx.TimeAfter.Sum(nil)
	before := fakeTx.TimeBefore.Sum(nil)
	if after < before {
		d.Mach.AddErr(fmt.Errorf("time after < time before"), nil)
		c.MTimeSum = sum
		c.MsgTxsParsed = append(c.MsgTxsParsed, &types.MsgTxParsed{TimeSum: sum})
		c.LogMsgs = append(c.LogMsgs, make([]*am.LogEntry, 0))

		return
	}

	added, removed, touched := amhelp.GetTransitionStates(fakeTx, index)
	msgTxParsed := &types.MsgTxParsed{
		TimeSum: sum,
		// TODO use in tx info bars
		TimeDiff:      sum - prevTxParsed.TimeSum,
		StatesAdded:   c.StatesToIndexes(added),
		StatesRemoved: c.StatesToIndexes(removed),
		StatesTouched: c.StatesToIndexes(touched),
	}

	// optimize space
	if len(msgTx.CalledStates) > 0 {
		msgTx.CalledStatesIdxs = amhelp.StatesToIndexes(index,
			msgTx.CalledStates)
		// TODO optimize: ID registry
		// msgTx.MachineID = ""
		msgTx.CalledStates = nil
	}
	// TODO refac when dbg@v2 lands
	for _, step := range msgTx.Steps {
		if step.FromState != "" || step.ToState != "" {
			step.FromStateIdx = slices.Index(index, step.FromState)
			step.ToStateIdx = slices.Index(index, step.ToState)
			step.FromState = ""
			step.ToState = ""
		}

		// back compat
		if step.Data != nil {
			step.RelType, _ = step.Data.(am.Relation)
		}
	}

	// errors
	var isErr bool
	for _, name := range index {
		if strings.HasPrefix(name, am.PrefixErr) && msgTx.Is1(index, name) {
			isErr = true
			break
		}
	}
	if isErr || msgTx.Is1(index, am.StateException) {
		// prepend to errors
		c.Errors = append([]int{idx}, c.Errors...)
	}

	if msgTx.Tags != nil {
		c.MsgStruct.Tags = slices.Clone(msgTx.Tags)
	}

	// store the parsed msg
	c.MsgTxsParsed = append(c.MsgTxsParsed, msgTxParsed)
	c.MTimeSum = sum

	// logs and graph
	d.hParseMsgLog(c, msgTx, idx)
	if d.graph != nil {
		d.graph.ParseMsgDbg(c.Id, msgTx)
	}

	// rebuild the log to trim the head (unless importing)
	if d.Mach.Is1(ss.Start) {
		d.Mach.Add1(ss.BuildingLog, nil)
	}

	// DEBUG
	msgTx.CalledStates = amhelp.IndexesToStates(index, msgTx.CalledStatesIdxs)

	if d.params.OutputCallLog && len(msgTx.Steps) > 0 {
		if err := d.hAppendCallLog(c, msgTx, msgTxParsed); err != nil {
			d.Mach.AddErr(err, nil)
		}
	}
}

func (d *Debugger) hAppendCallLog(
	c *Client, msgTx *dbg.DbgMsgTx, msgTxParsed *types.MsgTxParsed,
) error {
	steps := ""
	stepsCount := 0
	// TODO config
	sepLines := 100
	// TODO config
	rotateCount := 5000

	// TODO parse from steps
	// for _, step := range msgTx.Steps {
	// 	if step.Type != am.StepHandler {
	// 		continue
	// 	}
	// 	// TODO negotiation, other // fields, previous
	// 	name, _ := strings.CutPrefix(strings.ReplaceAll(
	// 		step.StringFromIndex(c.MsgStruct.StatesIndex),
	// 		"*", ""), "handler ")
	// 	steps += P.Sprintf("\t%s(e) // t%v \n",
	// 		name,
	// 		msgTxParsed.TimeSum)
	// }

	negOpened := false
	indent := "\t"
	for _, entry := range msgTx.LogEntries {
		if !strings.HasPrefix(entry.Text, "[handler:") {
			continue
		}
		// get name from after first "]"
		idx := strings.Index(entry.Text, "]")
		if idx == -1 {
			continue
		}
		handlerIdx := entry.Text[len("[handler:"):idx]
		name := entry.Text[idx+2:]
		// skip globals and health
		if strings.HasPrefix(name, am.StateAny) ||
			strings.HasPrefix(name, am.StateHealthcheck) ||
			strings.HasPrefix(name, am.StateHeartbeat) {

			continue
		}
		// negotiation
		if (strings.HasSuffix(name, am.SuffixEnter) ||
			strings.HasSuffix(name, am.SuffixExit)) && !negOpened {
			negOpened = true

			steps += "\t{\n"
			indent += "\t"

			// final handlers
		} else if (strings.HasSuffix(name, am.SuffixState) ||
			strings.HasSuffix(name, am.SuffixEnd)) && negOpened {
			negOpened = false

			steps += "\t}\n"
			indent = "\t"
		}

		// canceled
		if negOpened && !msgTx.Accepted {
			steps += fmt.Sprintf("%sh%s.%s(e) // => am.Canceled\n",
				indent, handlerIdx, name)
		} else {
			// accepted
			steps += fmt.Sprintf("%sh%s.%s(e)\n", indent, handlerIdx, name)
		}
		stepsCount++
	}

	if negOpened {
		steps += "\t}\n"
	}
	if steps == "" {
		return nil
	}

	steps = utils.Fmt.Sprintf("\t// t%v\n%s", msgTxParsed.TimeSum, steps)
	dir := path.Join(d.params.OutputDir, "call-log", c.Id)

	// TODO paginate, filename suffix with mach time
	// first file
	if file, ok := d.callLogFiles[c.Id]; !ok {

		// init code file
		err := os.MkdirAll(dir, 0o755)
		if err != nil {
			return err
		}

		// clean up on start
		if err := d.hCallLogCleanup(dir); err != nil {
			return err
		}

		// create init.go
		if err := d.hCallLogBootstrap(dir); err != nil {
			return err
		}

		// first file
		file, err := os.Create(path.Join(dir, "0.go"))
		if err != nil {
			return err
		}
		d.callLogFiles[c.Id] = file
		content := callStepsToContent("0", steps)
		d.callLogFilesLen[c.Id] = int64(len(content))
		if _, err = file.Write(content); err != nil {
			return err
		}
		d.callLogCount[c.Id] = stepsCount

		// rotation
	} else if ok && d.callLogCount[c.Id] > rotateCount {
		name := strconv.FormatUint(msgTxParsed.TimeSum, 10)
		file, err := os.Create(path.Join(dir,
			name+".go"))
		if err != nil {
			return err
		}
		d.callLogFiles[c.Id] = file
		content := callStepsToContent(name, steps)
		d.callLogFilesLen[c.Id] = int64(len(content))
		if _, err = file.Write(content); err != nil {
			return err
		}
		d.callLogCount[c.Id] = stepsCount

		// append
	} else {

		// separator (active states)
		if d.callLogLastSep[c.Id] < d.callLogCount[c.Id]-sepLines {
			steps += "\n\tactive = am.S{"
			active := msgTx.ActiveStates(c.MsgStruct.StatesIndex)
			for i, name := range active {
				if i > 0 {
					steps += ", "
				}
				steps += "ss." + name
			}
			steps += "}\n"
			d.callLogLastSep[c.Id] = d.callLogCount[c.Id] + stepsCount
		}

		code := utils.Sp(`
				%s
				}
				`, steps)
		content := []byte(code)
		if _, err := file.WriteAt(content, d.callLogFilesLen[c.Id]-3); err != nil {
			return err
		}
		d.callLogFilesLen[c.Id] += int64(len(content) - 3)
		d.callLogCount[c.Id] += stepsCount
	}

	return nil
}

func callStepsToContent(name string, steps string) []byte {
	code := utils.Sp(`
		// Code generated by am-dbg, not for execution. Edit init.go for type defs.
		package main
		
		// Omitted: Any*(), Heartbeat*(), Healthcheck*()
		func callLog%s() {
		%s
		}
		`, name, steps)

	return []byte(code)
}

func (d *Debugger) hCallLogCleanup(dir string) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}

	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}

		fileName := entry.Name()
		if !strings.HasSuffix(fileName, "init.go") {
			fullPath := filepath.Join(dir, fileName)
			if err := os.Remove(fullPath); err != nil {
				return err
			}
		}
	}

	return nil
}

// hIsTxSkipped checks if the tx at the given index is skipped by toolbarItems
// idx is 0-based
func (d *Debugger) hIsTxSkipped(c *Client, idx int) bool {
	if !d.hFiltersActive() {
		return false
	}
	return slices.Index(c.MsgTxsFiltered, idx) == -1
}

// hFilterTxCursor1 fixes the current cursor according to toolbarItems
// by skipping filtered out txs. If none found, returns the current cursor.
func (d *Debugger) hFilterTxCursor1(c *Client, newCursor1 int, back bool) int {
	if !d.hFiltersActive() {
		return newCursor1
	}

	// skip filtered out txs
	for {
		if newCursor1 < 1 {
			return 0
		} else if newCursor1 > len(c.MsgTxs) {
			// not found
			if !d.hIsTxSkipped(c, c.CursorTx1-1) {
				return c.CursorTx1
			} else {
				return 0
			}
		}

		if d.hIsTxSkipped(c, newCursor1-1) {
			if back {
				newCursor1--
			} else {
				newCursor1++
			}
		} else {
			break
		}
	}

	return newCursor1
}

// hFastJumpCursor1 returns the cursor (1-based) after a fast jump of up to
// [fastJumpAmount] txs, skipping filtered out ones.
func (d *Debugger) hFastJumpCursor1(back bool) int {
	c := d.C
	target := c.CursorTx1
	for range fastJumpAmount {
		var next int
		if back {
			if target == 0 {
				break
			}
			next = d.hFilterTxCursor1(c, target-1, true)
			if next >= target {
				// no more visible txs
				break
			}
		} else {
			if target >= len(c.MsgTxs) {
				break
			}
			next = d.hFilterTxCursor1(c, target+1, false)
			if next <= target {
				// no more visible txs
				break
			}
		}
		target = next
	}

	return target
}

// TODO highlight selected state names, extract common logic
func (d *Debugger) hUpdateTxBars() {
	d.currTxBarLeft.Clear()
	d.currTxBarRight.Clear()
	d.nextTxBarLeft.Clear()
	d.nextTxBarRight.Clear()

	if d.Mach.Not(am.S{ss.SelectingClient, ss.ClientSelected}) {
		d.currTxBarLeft.SetText("Listening for connections on " + d.params.AddrRpc)
		return
	}

	c := d.C
	tx := d.hCurrentTx()
	if tx == nil {
		// c is nil when switching clients
		if c == nil || len(c.MsgTxs) == 0 {
			d.currTxBarLeft.SetText("No transitions yet...")
		} else {
			d.currTxBarLeft.SetText("Initial machine schema")
		}
	} else {

		var title string
		switch d.Mach.Switch(states.DebuggerGroups.Playing) {
		case ss.Playing:
			title = formatTxBarTitle("Playing")
		case ss.TailMode:
			title += formatTxBarTitle("Tail") + "   "
		default:
			title = formatTxBarTitle("Paused") + " "
		}

		left, right := d.hGetTxInfo(c.CursorTx1-1, title)
		d.currTxBarLeft.SetText(left)
		d.currTxBarRight.SetText(right)
	}

	nextTxIdx := d.hNextTxIdx()
	if nextTxIdx > 0 && c != nil {
		title := "Next   "
		left, right := d.hGetTxInfo(nextTxIdx, title)
		d.nextTxBarLeft.SetText(left)
		d.nextTxBarRight.SetText(right)
	}
}

func (d *Debugger) hUpdateTimelineTx() {
	// check for a ready client
	c := d.C
	if c == nil {
		return
	}

	txCount := len(c.MsgTxs)

	// progressbar cant be max==0
	d.timelineTxs.SetMax(max(txCount, 1))
	// progress <= max
	d.timelineTxs.SetProgress(c.CursorTx1)

	// title
	var title string
	if d.hFiltersActive() {
		pos := slices.Index(c.MsgTxsFiltered, c.CursorTx1-1) + 1
		if c.CursorTx1 == 0 {
			pos = 0
		}
		title = utils.Fmt.Sprintf(" Transition %d / %d [%s]%d / %d[-] ",
			pos, len(c.MsgTxsFiltered), theme.Grey, c.CursorTx1, txCount)
	} else {
		title = utils.Fmt.Sprintf(" Transition %d / %d ", c.CursorTx1, txCount)
	}
	d.timelineTxs.SetTitle(title)
	d.timelineTxs.SetEmptyRune(' ')
}

// hTimelineLinks returns mach:// links for up to amount visible txs before and
// after the current cursor. Cursor 0 points to the first transition.
func (d *Debugger) hTimelineLinks(amount int) ([]string, error) {
	c := d.C
	if c == nil {
		return nil, fmt.Errorf("no client selected")
	}
	if amount < 1 {
		return nil, fmt.Errorf("amount must be greater than 0")
	}
	if len(c.MsgTxs) == 0 {
		return nil, nil
	}

	cursor1 := c.CursorTx1
	if cursor1 == 0 {
		cursor1 = 1
	}
	if cursor1 > len(c.MsgTxs) {
		return nil, fmt.Errorf("cursor %d out of range 1..%d",
			cursor1, len(c.MsgTxs))
	}

	visible := c.MsgTxsFiltered
	if len(visible) == 0 {
		return nil, nil
	}

	// cursor 0 points to the first visible transition
	pos := 0
	if c.CursorTx1 > 0 {
		pos = slices.Index(visible, c.CursorTx1-1)
		if pos < 0 {
			return nil, nil
		}
	}

	lo := max(0, pos-amount)
	hi := min(len(visible), pos+amount+1)
	links := make([]string, 0, hi-lo)
	for _, idx := range visible[lo:hi] {
		tx := c.MsgTxs[idx]
		if tx == nil || tx.ID == "" {
			continue
		}
		links = append(links, (&types.MachAddress{
			MachId: c.Id,
			TxId:   tx.ID,
		}).StringBase())
	}

	return links, nil
}

// hUpdateTimelineMarker returns true when the toolbar changed.
func (d *Debugger) hUpdateTimelineMarker() bool {
	// markers timeline
	tx := d.hCurrentTx()
	totalMarkers := len(d.markers)
	txTime := d.lastScrolledTxTime
	if tx != nil && tx.Time != nil {
		txTime = *tx.Time
	}

	// binary search by time
	index, found := slices.BinarySearchFunc(d.markers, txTime,
		func(m *MarkerItem, target time.Time) int {
			return m.Time.Compare(target)
		})

	d.timelineMarkers.SetMax(max(totalMarkers-1, 1))
	d.timelineMarkers.SetProgress(index)
	if totalMarkers == 0 {
		d.timelineMarkers.SetProgress(0)
		d.timelineMarkers.SetTitle(" No markers ")
	} else if found {
		// exact marker
		d.timelineMarkers.SetTitle(fmt.Sprintf(
			" Marker %d / %d ", index+1, totalMarkers,
		))
	} else {
		// approximate marker
		d.timelineMarkers.SetTitle(fmt.Sprintf(
			// TODO closest marker (to either sides)
			" Previous Marker %d / %d ", index, totalMarkers,
		))
	}
	d.timelineMarkers.SetEmptyRune(' ')

	if d.C == nil || tx == nil {
		return false
	}

	isMarked := d.C.TxIsMarked(tx.ID)
	if d.cacheToolbarMarked != isMarked {
		d.cacheToolbarMarked = d.C.TxIsMarked(tx.ID)
		return true
	}

	return false
}

func (d *Debugger) hUpdateBorderColor() {
	colorStr := theme.Inactive
	if d.Mach.IsErr() {
		colorStr = theme.Err
	}
	color := tcell.GetColor(colorStr)
	for _, box := range d.focusable {
		box.SetBorderColorFocused(color)
	}
}

// TODO state: ExportingData, DataExported
// TODO remove log.
func (d *Debugger) hExportData(filename string, snapshot bool) {
	// validate the input
	if filename == "" {
		log.Printf("Error: export failed no filename")
		return
	}
	if len(d.Clients) == 0 {
		log.Printf("Error: export failed no clients")
		return
	}

	// create file
	gobPath := path.Join(d.params.OutputDir, filename+".gob.br")
	fw, err := os.Create(gobPath)
	if err != nil {
		log.Printf("Error: export failed %s", err)
		return
	}
	defer fw.Close()

	// prepare the format
	now := time.Now()
	if d.hPrevTx() != nil {
		now = *d.C.Tx(max(0, d.C.CursorTx1-1)).Time
	}
	data := make([]*server.Exportable, 0, len(d.Clients))
	i := 0
	for _, c := range d.Clients {
		// omit disconnected
		if d.Mach.Is1(ss.FilterDisconn) && !c.Connected.Load() {
			continue
		}
		// omit rpc & relay
		if d.Mach.Is1(ss.FilterRpcMachs) && machIsRpc(c.MsgStruct) {
			continue
		}

		data = append(data, &server.Exportable{
			MsgStruct: c.MsgStruct,
			MsgTxs:    c.MsgTxs,
			Markers:   c.Markers,
			Version:   utils.GetVersion(),
		})
		// snapshot limits to a single tx
		if snapshot {
			data[i].MsgTxs = []*dbg.DbgMsgTx{c.Tx(c.TxAtHTime(now))}
			data[i].Markers = map[string]struct{}{}
		}
		i++
	}

	// create a new brotli writer
	brCompress := brotli.NewWriter(fw)
	defer brCompress.Close()

	// encode
	encoder := gob.NewEncoder(brCompress)
	err = encoder.Encode(data)
	if err != nil {
		log.Printf("Error: export failed %s", err)
	}
}

func (d *Debugger) hGetTxInfo(txIdx int, title string) (string, string) {
	tx := d.C.MsgTxs[txIdx]
	parsed := d.C.MsgTxsParsed[txIdx]

	left := title
	right := " "
	if tx == nil {
		return left, right
	}

	// left side
	var prev *dbg.DbgMsgTx
	prevIdx := d.hFilterTxCursor1(d.C, txIdx, true) - 1
	if prevIdx >= 0 {
		prev = d.C.MsgTxs[prevIdx]
	}
	// TODO limit state names to a group when [2]group
	calledStates := tx.CalledStateNames(d.C.MsgStruct.StatesIndex)
	// partial txs display the initially called states, with rejected ones grayed
	// out
	calledStatesDisplay := calledStates
	if len(tx.IsPartial) > 0 {
		calledStatesDisplay = slices.Clone(tx.IsPartial)
		for i, state := range calledStatesDisplay {
			if !slices.Contains(calledStates, state) {
				calledStatesDisplay[i] = "[" + theme.Grey + "]" + state + "[-]"
			}
		}
	}

	left += utils.Fmt.Sprintf(" | tx: %d", txIdx)
	if parsed.TimeDiff == 0 {
		left += " | Time: [" + theme.Grey + "] 0[-]"
	} else {
		left += utils.Fmt.Sprintf(" | Time: +%d", parsed.TimeDiff)
	}
	left += " |"

	multi := ""
	if len(calledStates) == 1 && d.C.MsgStruct.States[calledStates[0]].Multi {
		multi += " multi"
	}

	if !tx.Accepted {
		left += "[" + theme.Grey + "]"
	}
	queued := ""
	if tx.IsQueued {
		queued = "q"
	}
	left += fmt.Sprintf(" %s%s%s: [::b]%s[::-]", queued, tx.Type, multi,
		strings.Join(calledStatesDisplay, ", "))

	if !tx.Accepted {
		left += "[-]"
	}

	// right side

	if tx.IsAuto {
		right += "auto | "
	}
	if len(tx.IsPartial) > 0 {
		right += "partial | "
	}
	if tx.IsCheck {
		right += "check | "
	}
	if !tx.Accepted {
		right += "[" + theme.Grey + "]canceled[-] | "
	}

	// format time
	tStamp := tx.Time.Format(timeFormat)
	if prev != nil {
		prevTStamp := prev.Time.Format(timeFormat)
		if idx := findFirstDiff(prevTStamp, tStamp); idx != -1 {
			tStamp = tStamp[:idx] + "[" + theme.White + "]" +
				tStamp[idx:idx+1] + "[" + theme.Grey + "]" + tStamp[idx+1:]
		}
	}

	right += fmt.Sprintf(
		"add: %d | rm: %d | touch: %3s | ["+theme.Grey+"]%s",
		len(parsed.StatesAdded), len(parsed.StatesRemoved),
		strconv.Itoa(len(parsed.StatesTouched)), tStamp,
	)

	return left, right
}

func (d *Debugger) hCleanOnConnect() bool {
	if len(d.Clients) == 0 {
		return false
	}
	var disconns []*Client
	for _, c := range d.Clients {
		if !c.Connected.Load() {
			disconns = append(disconns, c)
		}
	}

	// if all disconnected, clean up
	if len(disconns) == len(d.Clients) {
		for _, c := range d.Clients {
			d.hRemoveClient(c.Id)
		}
		if d.graph != nil {
			d.graph.Clear()
		}

		return true
	}

	return false
}

func (d *Debugger) hUpdateMatrix() {
	if !d.Mach.Any1(ss.MatrixView, ss.TreeMatrixView) {
		return
	}

	if d.Mach.Is1(ss.MatrixRain) {
		d.hUpdateMatrixRain()
	} else {
		d.hUpdateMatrixRelations()
	}
}

func (d *Debugger) hUpdateMatrixRelations() {
	// TODO optimize: re-use existing cells or gen txt
	d.matrix.Clear()
	d.matrix.SetTitle(" Matrix ")

	c := d.C
	if c == nil {
		return
	}

	index := d.hGroupStates(c)
	if len(index) == 0 {
		return
	}

	tx := d.hCurrentTx()
	var (
		matrix [][]int
		called am.S
		err    error
	)

	if tx == nil {
		matrix, err = amhelp.RelationsMatrixSchema(c.MsgStruct.States, index)
		if err != nil {
			return
		}
		d.matrix.SetTitle(" Relations ")
	} else {
		prevTx := d.hPrevTx()
		fullIndex := c.MsgStruct.StatesIndex

		timeBefore := make(am.Time, len(index))
		timeAfter := make(am.Time, len(index))
		for i, name := range index {
			if prevTx != nil {
				timeBefore[i] = prevTx.Clock(fullIndex, name)
			}
			timeAfter[i] = tx.Clock(fullIndex, name)
		}

		steps := make([]*am.Step, 0, len(tx.Steps))
		for _, step := range tx.Steps {
			if step == nil {
				continue
			}
			stepCopy := *step
			stepCopy.FromState = step.GetFromState(fullIndex)
			stepCopy.ToState = step.GetToState(fullIndex)
			stepCopy.FromStateIdx = -1
			stepCopy.ToStateIdx = -1
			steps = append(steps, &stepCopy)
		}

		fakeTx := &am.Transition{
			TimeBefore: timeBefore,
			TimeAfter:  timeAfter,
			Steps:      steps,
		}
		var fakePrev *am.Transition
		if prevTx != nil {
			fakePrev = &am.Transition{TimeAfter: timeBefore}
		}

		called = tx.CalledStateNames(fullIndex)
		matrix, err = amhelp.TransitionMatrix(
			fakeTx, fakePrev, index, called)
		if err != nil {
			return
		}
	}

	shiftRow := 2
	size := len(index)
	tickRow := shiftRow + size
	afterRow := tickRow + 1

	sepRow1 := shiftRow
	middleRow1 := sepRow1 + 1
	sepRow2 := middleRow1 + size
	footerRow := sepRow2 + 1

	sum := 0
	renderCell := func(renderRow, helperRow, col, v int) {
		if v == -1 {
			d.matrix.SetCellSimple(renderRow, col, "   ")
			return
		}

		d.matrix.SetCellSimple(renderRow, col,
			matrixCellVal(strconv.Itoa(v)))
		cell := d.matrix.GetCell(renderRow, col)

		isCalled := slices.Contains(called, index[col])
		isSelected := c.SelectedState == index[col]

		// selected state column
		if isSelected {
			cell.SetBackgroundColor(tcell.GetColor(theme.Highlight3))
		}

		switch {
		// currently set
		case helperRow == 0:
			if v == 0 {
				cell.SetTextColor(tcell.GetColor(theme.Grey))
			} else {
				cell.SetAttributes(tcell.AttrBold)
			}

		// called
		case helperRow == 1:
			if v == 0 {
				cell.SetTextColor(tcell.GetColor(theme.Grey))
			}
			if isCalled {
				cell.SetAttributes(
					tcell.AttrBold | tcell.AttrUnderline)
			}

		// steps / relations
		case helperRow >= shiftRow && helperRow < tickRow:
			target := index[helperRow-shiftRow]
			if c.SelectedState == target {
				cell.SetBackgroundColor(tcell.GetColor(theme.Highlight3))
			}
			if v == 0 {
				cell.SetTextColor(tcell.GetColor(theme.Grey))
				return
			}
			if isCalled || slices.Contains(called, target) {
				cell.SetAttributes(
					tcell.AttrBold | tcell.AttrUnderline)
			} else {
				cell.SetAttributes(tcell.AttrBold)
			}

		// tick changes
		case helperRow == tickRow:
			sum += v
			if v == 0 {
				cell.SetTextColor(tcell.GetColor(theme.Grey))
			}
			if isCalled {
				cell.SetAttributes(
					tcell.AttrBold | tcell.AttrUnderline)
			}

		// active after
		case helperRow == afterRow:
			if v == 0 {
				cell.SetTextColor(tcell.GetColor(theme.Grey))
			} else {
				cell.SetAttributes(tcell.AttrBold)
			}
		}
	}

	renderSeparator := func(row int) {
		for col := range index {
			d.matrix.SetCellSimple(row, col, "---")
			cell := d.matrix.GetCell(row, col)
			cell.SetTextColor(tcell.GetColor(theme.Grey))
			cell.SetSelectable(false)
		}
	}

	// header
	for row := range shiftRow {
		for col, v := range matrix[row] {
			renderCell(row, row, col, v)
		}
	}

	// header separator
	renderSeparator(sepRow1)

	// middle rows
	for helperRow := shiftRow; helperRow < tickRow; helperRow++ {
		for col, v := range matrix[helperRow] {
			renderCell(helperRow+1, helperRow, col, v)
		}
	}

	// footer separator
	renderSeparator(sepRow2)

	// footer
	for helperRow := tickRow; helperRow <= afterRow; helperRow++ {
		for col, v := range matrix[helperRow] {
			renderCell(footerRow+helperRow-tickRow, helperRow, col, v)
		}
	}

	if tx == nil {
		return
	}

	title := " Matrix:" + strconv.Itoa(sum) + " "
	if c.CursorTx1 > 0 && c.CursorTx1-1 < len(c.MsgTxsParsed) {
		t := strconv.Itoa(int(c.MsgTxsParsed[c.CursorTx1-1].TimeSum))
		title += "Time:t" + t + " "
	}
	d.matrix.SetTitle(title)
}

func (d *Debugger) hUpdateMatrixRain() {
	if d.Mach.Not1(ss.MatrixRain) {
		return
	}

	// TODO optimize: re-use existing cells?
	d.matrix.Clear()
	d.matrix.SetTitle(" Rain ")

	c := d.C
	if c == nil {
		return
	}

	currTxRow := -1
	d.matrix.SetSelectionChangedFunc(func(row, column int) {
		d.Mach.Add1(ss.MatrixRainSelected, Pass(&A{
			Row:       row,
			Column:    column,
			CurrTxRow: currTxRow,
		}))
	})
	d.matrix.SetSelectable(true, true)

	index := c.MsgStruct.StatesIndex
	states := d.hGroupStates(c)
	tx := d.hCurrentTx()
	prevTx := d.hPrevTx()
	_, _, _, height := d.matrix.GetInnerRect()
	height -= 1

	// collect tx to show, starting from the end (timeline 1-based index)
	// TODO renders rows 1 too many
	toShow := []int{}
	ahead := height / 2
	if d.Mach.Is1(ss.TailMode) {
		ahead = 0
	}

	// TODO collect rows-amount before and after (always) and display, then fill
	//  the missing rows from previously collected

	cur := c.FilterIndexByCursor1(c.CursorTx1)
	var curLast int

	// ahead
	aheadOk := func(i int, max int) bool {
		return i < len(c.MsgTxsFiltered) && len(toShow) <= max
	}
	for i := cur; aheadOk(i, ahead); i++ {
		toShow = append(toShow, c.MsgTxsFiltered[i])
		curLast = i
	}

	// behind
	behindOk := func(i int) bool {
		return i >= 0 && i < len(c.MsgTxsFiltered) && len(toShow) <= height
	}
	for i := cur - 1; behindOk(i); i-- {
		toShow = slices.Concat([]int{c.MsgTxsFiltered[i]}, toShow)
	}

	// ahead again
	for i := curLast + 1; aheadOk(i, height); i++ {
		toShow = append(toShow, c.MsgTxsFiltered[i])
	}

	for rowIdx, txIdx1 := range toShow {

		row := ""
		txIdx1 = txIdx1 + 1
		if txIdx1 == c.CursorTx1 {
			// TODO keep idx using cell.SetReference(...) for the 1st cell in each row
			currTxRow = rowIdx
		}
		tx := c.MsgTxs[txIdx1-1]
		txParsed := c.MsgTxsParsed[txIdx1-1]
		calledStates := tx.CalledStateNames(index)

		for ii, name := range states {
			idx := index.Index1(name)

			v := "."
			sIsErr := strings.HasPrefix(name, "Err")

			if tx.Is1(index, name) {
				v = "1"
				if slices.Contains(txParsed.StatesTouched, idx) {
					v = "2"
				}
			} else if slices.Contains(txParsed.StatesRemoved, idx) {
				v = "|"
			} else if !tx.Accepted && slices.Contains(calledStates, name) {
				// called but canceled
				v = "c"
			} else if slices.Contains(txParsed.StatesTouched, idx) {
				v = "*"
			}

			row += v

			// init table
			d.matrix.SetCellSimple(rowIdx, ii, v)
			cell := d.matrix.GetCell(rowIdx, ii)
			cell.SetSelectable(true)

			// gray out some
			if !tx.Accepted || v == "." || v == "|" || v == "c" || v == "*" {
				cell.SetTextColor(tcell.GetColor(theme.Highlight))
			}

			// mark called states
			if slices.Contains(calledStates, name) {
				cell.SetAttributes(tcell.AttrUnderline)
			}

			if txIdx1 == c.CursorTx1 {
				// current tx
				cell.SetBackgroundColor(tcell.GetColor(theme.Highlight3))
			} else if d.C.SelectedState == name {
				// mark selected state
				cell.SetBackgroundColor(tcell.GetColor(theme.Highlight3))
			}

			if (sIsErr || name == am.StateException) && tx.Is1(index, name) {
				// mark exceptions
				if tx.Accepted {
					cell.SetBackgroundColor(tcell.GetColor(theme.ErrBg))
				} else {
					cell.SetBackgroundColor(tcell.GetColor(theme.Highlight3))
				}
			}
		}

		// left side
		var prev *dbg.DbgMsgTx
		prevIdx := d.hFilterTxCursor1(d.C, txIdx1-1, true) - 1
		if prevIdx >= 0 {
			prev = d.C.MsgTxs[prevIdx]
		}

		// timestamp
		tStamp := tx.Time.Format(timeFormat)
		tStampFmt := tStamp
		// highlight first diff number since prev timestamp
		if prev != nil {
			prevTStamp := prev.Time.Format(timeFormat)
			if idx := findFirstDiff(prevTStamp, tStamp); idx != -1 {
				tStampFmt = tStamp[:idx] + "[" + theme.White + "]" +
					tStamp[idx:idx+1] + "[" + theme.Grey + "]" + tStamp[idx+1:]
			}
		}

		// tail cell
		d.matrix.SetCellSimple(rowIdx, len(states), fmt.Sprintf(
			"  ["+theme.Grey+"]%d | %s[-]", txIdx1, tStampFmt,
		))
		tailCell := d.matrix.GetCell(rowIdx, len(states))

		// current tx
		if txIdx1 == c.CursorTx1 {
			tailCell.SetBackgroundColor(tcell.GetColor(theme.Highlight3))
		}
	}

	diffT := 0
	if c.CursorTx1 > 0 {
		for _, name := range states {

			var pTick uint64
			if prevTx != nil {
				pTick = prevTx.Clock(states, name)
			}
			tick := tx.Clock(states, name)

			v := tick - pTick
			diffT += int(v)
		}
	}

	title := " Matrix:" + strconv.Itoa(diffT) + " "
	if c.CursorTx1 > 0 {
		t := strconv.Itoa(int(c.MsgTxsParsed[c.CursorTx1-1].TimeSum))
		title += "Time:t" + t + " "
	}
	d.matrix.SetTitle(title)

	if d.Mach.Is1(ss.TailMode) {
		// TODO restore column scroll
		d.matrix.ScrollToEnd()
	}
}

var spinnerFrames = []string{"⠋", "⠙", "⠹", "⠸", "⠼", "⠴", "⠦", "⠧", "⠇", "⠏"}

func (d *Debugger) hUpdateStatusBar() {
	d.statusBarLeft.SetText("")
	d.statusBarRight.SetText("")

	c := d.C
	if c == nil {
		return
	}
	tx := d.hCurrentTx()

	loading := " "
	if d.Mach.Is1(ss.Loading) {
		loading = spinnerFrames[d.loadingPos]
	}

	// left

	// current global mach time
	var graphMTime uint64
	var currHTime time.Time
	// current tx of the selected client
	currSelTx := d.hCurrentTx()
	if currSelTx != nil {
		currHTime = d.lastScrolledTxTime
		if currHTime.IsZero() {
			currHTime = *currSelTx.Time
		}
	}
	for _, client := range d.Clients {
		currTxIdx := client.TxAtHTime(currHTime)
		if currTxIdx != -1 {
			if parsed := client.TxParsed(currTxIdx); parsed != nil {
				graphMTime += parsed.TimeSum
			}
		}
	}
	left := []string{utils.Fmt.Sprintf("%sGraph:t%v", loading, graphMTime)}

	// selected state
	idx := slices.Index(c.MsgStruct.StatesIndex, c.SelectedState)
	if idx != -1 {
		left = append(left, "[::b]"+c.SelectedState+"[::-]",
			fmt.Sprintf("idx: %d", idx))
		if tx != nil && len(tx.Clocks) > idx {
			left = append(left, fmt.Sprintf("tick: %d", tx.Clocks[idx]))
		}
		// TODO show schema group / inheritance
	}
	d.statusBarLeft.SetText(strings.Join(left, " ["+theme.Grey+"]|[-] "))
	d.statusBarRight.SetText("")
}

func (d *Debugger) hGetSidebarCurrClientIdx() int {
	if d.C == nil {
		return -1
	}

	i := 0
	for _, item := range d.clientList.GetItems() {
		ref := item.GetReference().(*clientListRef)
		if ref.name == d.C.Id {
			return i
		}
		i++
	}

	return -1
}

// hFilterClientTxs filters client's txs according the selected
// toolbarItems. Called by toolbarItem states, not directly.
func (d *Debugger) hFilterClientTxs() {
	if d.C == nil || !d.hFiltersActive() {
		return
	}

	d.C.MsgTxsFiltered = nil
	for i := range d.C.MsgTxs {
		match := d.hFilterTx(d.C, i, d.hFiltersFromStates())
		if match {
			d.C.MsgTxsFiltered = append(d.C.MsgTxsFiltered, i)
		}
	}
}

func (d *Debugger) hFiltersFromStates() *types.Filters {
	is := d.Mach.Is1

	return &types.Filters{
		SkipCanceledTx:     is(ss.FilterCanceledTx),
		SkipAutoTx:         is(ss.FilterAutoTx),
		SkipAutoCanceledTx: is(ss.FilterAutoCanceledTx),
		SkipEmptyTx:        is(ss.FilterEmptyTx),
		SkipHealthTx:       is(ss.FilterHealth),
		SkipQueuedTx:       is(ss.FilterQueuedTx),
		SkipOutGroup:       is(ss.FilterOutGroup),
		SkipChecks:         is(ss.FilterChecks),
		SkipErrs:           is(ss.FilterErrs),
		SkipRpcMach:        is(ss.FilterRpcMachs),
	}
}

// hGroupStates returns the states of the selected group (or all states), minus
// the ones matching the "filter out" regexp. The filter acts as a dynamic
// group and applies to top-level state names only.
func (d *Debugger) hGroupStates(c *Client) am.S {
	if c == nil || c.MsgStruct == nil {
		return nil
	}

	states := c.MsgStruct.StatesIndex
	if c.SelectedGroup != "" && c.MsgSchemaParsed != nil {
		states = c.MsgSchemaParsed.Groups[c.SelectedGroup]
	}

	re := d.filterOut.Load()
	if re == nil {
		return states
	}

	ret := make(am.S, 0, len(states))
	for _, name := range states {
		if !re.MatchString(name) {
			ret = append(ret, name)
		}
	}

	return ret
}

func (d *Debugger) statesFromFilters(filters *types.Filters) {
	add := d.Mach.Add1
	rm := d.Mach.Remove1

	if filters.SkipCanceledTx {
		add(ss.FilterCanceledTx, nil)
	} else {
		rm(ss.FilterCanceledTx, nil)
	}
	if filters.SkipAutoTx {
		add(ss.FilterAutoTx, nil)
	} else {
		rm(ss.FilterAutoTx, nil)
	}
	if filters.SkipAutoCanceledTx {
		add(ss.FilterAutoCanceledTx, nil)
	} else {
		rm(ss.FilterAutoCanceledTx, nil)
	}
	if filters.SkipEmptyTx {
		add(ss.FilterEmptyTx, nil)
	} else {
		rm(ss.FilterEmptyTx, nil)
	}
	if filters.SkipHealthTx {
		add(ss.FilterHealth, nil)
	} else {
		rm(ss.FilterHealth, nil)
	}
	if filters.SkipQueuedTx {
		add(ss.FilterQueuedTx, nil)
	} else {
		rm(ss.FilterQueuedTx, nil)
	}
	if filters.SkipOutGroup {
		add(ss.FilterOutGroup, nil)
	} else {
		rm(ss.FilterOutGroup, nil)
	}
	if filters.SkipChecks {
		add(ss.FilterChecks, nil)
	} else {
		rm(ss.FilterChecks, nil)
	}
	if filters.SkipErrs {
		add(ss.FilterErrs, nil)
	} else {
		rm(ss.FilterErrs, nil)
	}
	if filters.SkipRpcMach {
		add(ss.FilterRpcMachs, nil)
	} else {
		rm(ss.FilterRpcMachs, nil)
	}
}

// hFiltersActive checks if any filters are active.
func (d *Debugger) hFiltersActive() bool {
	return d.Mach.Any1(states.DebuggerGroups.Filters...)
}

// hFilterTx returns true when a TX passes selected toolbarItems.
func (d *Debugger) hFilterTx(c *Client, idx int, filters *types.Filters) bool {
	tx := c.MsgTxs[idx]
	parsed := c.TxParsed(idx)
	if parsed == nil {
		return false
	}
	called := tx.CalledStateNames(c.MsgStruct.StatesIndex)
	group := c.SelectedGroup
	f := filters

	// basic filters
	if f.SkipAutoTx && tx.IsAuto {
		return false
	} else if f.SkipAutoCanceledTx && tx.IsAuto && !tx.Accepted {
		return false
	} else if f.SkipAutoCanceledTx && tx.IsAuto && tx.IsQueued {
		// check if this queued tx got canceled later
		executed := c.TxExecutedBy(idx)
		if executed != nil && !executed.Accepted {
			return false
		}
	}
	if f.SkipCanceledTx && !tx.Accepted {
		return false
	}
	if f.SkipQueuedTx && tx.IsQueued {
		return false
	}
	if f.SkipChecks && tx.IsCheck {
		return false
	}

	// filter out txs without called states from the group (dynamic group from
	// the "filter out" regexp)
	if f.SkipOutGroup && (group != "" || d.filterOut.Load() != nil) {
		groupStates := c.MsgStruct.StatesIndex
		if group != "" {
			groupStates = c.MsgSchemaParsed.Groups[group]
		}
		shared := am.StatesShared(called, groupStates)
		if re := d.filterOut.Load(); re != nil {
			shared = slices.DeleteFunc(shared, re.MatchString)
		}
		if len(shared) == 0 {
			return false
		}
	}

	// skip empty (except queued and canceled)
	if f.SkipEmptyTx && parsed.TimeDiff == 0 && !tx.IsQueued && tx.Accepted {
		return false
	}

	// healthcheck
	if f.SkipHealthTx {
		health := S{ssam.BasicStates.Healthcheck, ssam.BasicStates.Heartbeat}
		if len(called) == 1 && slices.Contains(health, called[0]) {
			return false
		}
	}

	// err txs
	if f.SkipErrs && (called.Has(am.StateException) ||
		// single state (eg log metrics)
		len(called) == 1 &&
			(strings.HasPrefix(called[0], am.PrefixErr) ||
				strings.HasPrefix(called[0], am.PrefixWarn))) {

		return false
	}

	return true
}

func (d *Debugger) hScrollToTime(
	e *am.Event, hTime time.Time, filter bool,
) bool {
	if d.C == nil {
		return false
	}
	latestTx := d.C.TxAtHTime(hTime)
	if latestTx == -1 {
		return false
	}

	if filter {
		latestTx = d.hFilterTxCursor1(d.C, latestTx, true)
	}
	d.hSetCursor1(e, &A{
		Cursor1:    latestTx,
		FilterBack: true,
	})

	return true
}

func (d *Debugger) hGetParentTags(c *Client, tags []string) []string {
	parent, ok := d.Clients[c.MsgStruct.Parent]
	if !ok {
		return tags
	}
	tags = slices.Concat(tags, parent.MsgStruct.Tags)

	return d.hGetParentTags(parent, tags)
}

func (d *Debugger) hSyncOptsTimelines() {
	switch d.params.ViewTimelines {
	case types.ParamsViewTimelinesNone:
		d.Mach.Add(S{ss.TimelineTxHidden, ss.TimelineMarkersHidden}, nil)
	case types.ParamsViewTimelinesOne:
		d.Mach.Add1(ss.TimelineMarkersHidden, nil)
		d.Mach.Remove1(ss.TimelineTxHidden, nil)
	case types.ParamsViewTimelinesTwo:
		d.Mach.Remove(S{ss.TimelineMarkersHidden, ss.TimelineTxHidden}, nil)
	}
}

func (d *Debugger) hGetFocusColor() tcell.Color {
	color := cview.Styles.MoreContrastBackgroundColor
	if d.Mach.IsErr() {
		color = tcell.GetColor(theme.Err)
	}

	return color
}

func (d *Debugger) LogReaderText() string {
	ctx := d.Mach.NewStateCtx(ss.LogReaderVisible)
	ret, _ := amhelp.EvalGetter(ctx, "LogReaderText", 3, d.Mach,
		func() (string, error) {
			return treeToText(d.logReader), nil
		})
	return ret
}

func (d *Debugger) hRemoveClient(id string) {
	// TODO cant be scheduled, as the client can connect in the meantime
	// d.Add1(ss.RemoveClient, am.A{"Client.id": c.id})
	delete(d.Clients, id)
	d.hRemoveHistory(id)
	delete(d.callLogLastSep, id)
	delete(d.callLogCount, id)
	delete(d.callLogFiles, id)
	delete(d.callLogFilesLen, id)
	// TODO remove from graph?
}

func (d *Debugger) hCallLogBootstrap(dir string) error {
	code := utils.Sp(`
		package main
		
		import (
			am "github.com/pancsta/asyncmachine-go/pkg/machine"
	
			// TODO edit these
			"Mach"
			"Mach/states"
		)
		
		var (
			e *am.Event
			active am.S
	
			// TODO import schema
			ss states.MachStatesDef
	
			// TODO import handlers
			h0 *MachHandlers
			// h1 *MachHandlers2
		)
		`)

	loc := filepath.Join(dir, "init.go")
	if _, err := os.Stat(loc); err != nil && os.IsNotExist(err) {
		return os.WriteFile(loc, []byte(code), 0o644)
	} else if err != nil {
		return err
	}

	return nil
}

// TxCount returns the number of transactions in the current client.
func (d *Debugger) TxCount() int {
	ctx := context.Background()
	ret, _ := amhelp.EvalGetter(ctx, "TxCount", 3, d.Mach,
		func() (int, error) {
			if d.C == nil {
				return 0, nil
			}
			return len(d.C.MsgTxs), nil
		})

	return ret
}

func (d *Debugger) MarkersCount() int {
	ctx := context.Background()
	ret, _ := amhelp.EvalGetter(ctx, "MarkersCount", 3, d.Mach,
		func() (int, error) {
			return len(d.markers), nil
		})

	return ret
}

func (d *Debugger) hIsCurrentTxMarked() bool {
	tx := d.hCurrentTx()
	if tx == nil {
		return false
	}
	return d.C.TxIsMarked(tx.ID)
}

func (d *Debugger) hBuildMarkersIndex() {
	// TODO optimize with binary search

	var markers []*MarkerItem
	for _, c := range d.Clients {
		for txId := range c.Markers {

			// mach filters

			// skip disconnected if filtering
			if d.Mach.Is1(ss.FilterDisconn) && !c.Connected.Load() {
				continue
			}
			// skip rpc if filtering
			if d.Mach.Is1(ss.FilterRpcMachs) && machIsRpc(c.MsgStruct) {
				continue
			}

			txIdx := c.TxIndex(txId)
			tx := c.Tx(txIdx)
			if tx == nil || tx.Time == nil {
				continue
			}

			// tx filters
			if d.hFiltersActive() && d.hIsTxSkipped(c, txIdx) {
				continue
			}

			item := MarkerItem{
				ClientId: c.Id,
				TxId:     txId,
				Time:     *tx.Time,
			}
			markers = append(markers, &item)
		}
	}
	slices.SortFunc(markers, func(a, b *MarkerItem) int {
		if a.Time.Before(b.Time) {
			return -1
		}
		return 1
	})

	d.markers = markers
}

func (d *Debugger) hFwdMarker(e *am.Event) {
	// binary search for by time
	index, found := slices.BinarySearchFunc(d.markers, d.lastScrolledTxTime,
		func(m *MarkerItem, target time.Time) int {
			return m.Time.Compare(target)
		})

	// advance on a match
	if found {
		index++
	} else if index == len(d.markers) {
		index--
	}

	// safety
	if index < 0 {
		index = 0
	} else if index >= len(d.markers) {
		index = len(d.markers) - 1
	}

	marker := d.markers[index]

	go d.GoToMachAddress(&types.MachAddress{
		MachId: marker.ClientId,
		TxId:   marker.TxId,
	}, false, true)
}

func (d *Debugger) hBackMarker(e *am.Event) {
	// binary search for by time
	index, found := slices.BinarySearchFunc(d.markers, d.lastScrolledTxTime,
		func(m *MarkerItem, target time.Time) int {
			return m.Time.Compare(target)
		})

	// advance on a match
	if found {
		index--
	}

	// safety
	if index < 0 {
		index = 0
	} else if index >= len(d.markers) {
		index = len(d.markers) - 1
	}

	marker := d.markers[index]
	go d.GoToMachAddress(&types.MachAddress{
		MachId: marker.ClientId,
		TxId:   marker.TxId,
	}, false, true)
}

func (d *Debugger) hUpdateTraces(ctx context.Context) {
	if d.tracePage == nil || d.tracePage.Clients() == 0 {
		return
	}

	var cur uint64
	if d.C != nil && d.C.CursorTx1 > 0 &&
		d.C.CursorTx1 <= len(d.C.MsgTxsParsed) {
		cur = d.C.MsgTxsParsed[d.C.CursorTx1-1].TimeSum
	}
	spans := d.hBuildTraceSpans(ctx)
	d.tracePage.Compo().SetCurrentTime(cur)
	d.tracePage.Compo().SetSelectedState(*d.selectedState.Load())
	d.tracePage.Compo().SetStateColors(d.hTraceStateColors())
	d.tracePage.Compo().SetSpans(spans)
	d.tracePage.HRefresh()
}

// hTraceStateColors maps states to the debugger legend colors for the current
// transaction: yellow active, greenyellow active multi, red active error, and
// limegreen inactive.
func (d *Debugger) hTraceStateColors() map[string]string {
	c := d.C
	if c == nil || len(c.MsgTxs) == 0 {
		return nil
	}

	cursor := int(math.Max(float64(c.CursorTx1-1), 0))
	index := c.MsgStruct.StatesIndex
	tx := c.MsgTxs[cursor]
	colors := make(map[string]string, len(index))
	for _, state := range index {
		color := theme.Inactive
		if tx.Is1(index, state) {
			color = theme.Active
			if state == am.StateException ||
				strings.HasPrefix(state, am.PrefixErr) {

				color = theme.Err
			} else if schema, ok := c.MsgStruct.States[state]; ok &&
				schema.Multi {

				color = theme.Active2
			}
		}
		colors[state] = color
	}
	return colors
}

// hBuildTraceSpans builds a flat state timeline around the current transition.
// It looks 100 machine-time ticks backwards and forwards and turns active state
// intervals into StateTrace spans. All states, or the selected group, are
// included; states that are never active in the window get an empty row.
// TODO unslop
func (d *Debugger) hBuildTraceSpans(ctx context.Context) []traces.StateTrace {
	c := d.C
	if c == nil || len(c.MsgTxs) == 0 {
		return nil
	}

	// Keep a fixed-width machine-time window. Near the beginning of history,
	// spend the missing past ticks on future transactions instead. Never go
	// past the machine's current time.
	cursor := int(math.Max(float64(c.CursorTx1-1), 0))
	window := uint64(5000 / d.tracePage.Compo().Zoom)
	currMTime := c.MsgTxsParsed[cursor].TimeSum
	lower := uint64(0)
	if currMTime > window {
		lower = currMTime - window
	}
	upper := lower + 2*window
	if upper < lower {
		upper = ^uint64(0)
	}
	machEnd := c.MTimeSum
	if last := c.MsgTxsParsed[len(c.MsgTxsParsed)-1].TimeSum; last > machEnd {
		machEnd = last
	}
	if upper > machEnd {
		upper = machEnd
	}
	if upper < currMTime {
		upper = currMTime
	}

	// Walk outwards from the cursor, like the log and matrix-rain builders,
	// instead of scanning the whole history.
	startIdx := cursor
	for startIdx > 0 && c.MsgTxsParsed[startIdx-1].TimeSum >= lower {
		startIdx--
	}
	endIdx := cursor
	for endIdx+1 < len(c.MsgTxsParsed) &&
		c.MsgTxsParsed[endIdx+1].TimeSum <= upper {
		endIdx++
	}

	index := c.MsgStruct.StatesIndex
	states := d.hGroupStates(c)
	if c.SelectedGroup != "" && c.MsgSchemaParsed != nil {
		// TODO extract group sorting
		states = slices.Clone(states)
		slices.SortStableFunc(states, func(a, b string) int {
			aIdx := slices.Index(index, a)
			bIdx := slices.Index(index, b)
			if aIdx < 0 {
				aIdx = len(index)
			}
			if bIdx < 0 {
				bIdx = len(index)
			}
			return aIdx - bIdx
		})
	}

	// Build one state at a time, preserving schema/group order.
	ret := make([]traces.StateTrace, len(states))
	for i, state := range states {
		idx := slices.Index(index, state)
		trace := traces.StateTrace{State: state}
		active := false
		var start uint64
		if startIdx > 0 && startIdx <= len(c.MsgTxs) {
			base := c.MsgTxs[startIdx-1]
			active = idx < len(base.Clocks) &&
				am.IsActiveTick(base.Clocks[idx])
			if active {
				start = lower
			}
		}

		for i := startIdx; i <= endIdx; i++ {
			if ctx.Err() != nil {
				return nil
			}
			parsed := c.MsgTxsParsed[i]
			if parsed.TimeSum < lower || parsed.TimeSum > upper {
				continue
			}
			if !active && slices.Contains(parsed.StatesAdded, idx) {
				active = true
				start = parsed.TimeSum
			}
			if active && slices.Contains(parsed.StatesRemoved, idx) {
				trace.Spans = append(trace.Spans, traces.TraceSpan{
					Start: start,
					End:   parsed.TimeSum,
				})
				active = false
			}
		}
		if active {
			trace.Spans = append(trace.Spans, traces.TraceSpan{
				Start: start,
				End:   upper,
			})
		}
		ret[i] = trace
	}

	return ret
}
