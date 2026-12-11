package types

import (
	"context"
	"encoding/gob"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"runtime/pprof"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/PuerkitoBio/goquery"
	"github.com/coder/websocket"
	"github.com/gdamore/tcell/v2"
	"github.com/orsinium-labs/enum"
	am "github.com/pancsta/asyncmachine-go/pkg/machine"
	"github.com/pancsta/asyncmachine-go/pkg/telemetry/dbg"
	ssdbg "github.com/pancsta/asyncmachine-go/tools/debugger/states"
	"github.com/pancsta/cview"
)

var ss = ssdbg.DebuggerStates

// ///// ///// /////

// ///// PARAMS

// ///// ///// /////

// Params are CLI params for am-dbg, also used as internal state via Debugger.Params.
//
//nolint:lll
type Params struct {
	// line args

	MachUrl string `arg:"positional" help:"Machine URL to connect to"`

	// main params

	ListenAddr      string   `arg:"-l,--listen-addr" default:"localhost:6831" help:"Host and port for the debugger to listen on"`
	OutputDir       string   `arg:"-d,--dir" default:"am-dbg" help:"Output directory for generated files"`
	CleanOnConnect  bool     `arg:"--clean-on-connect" default:"true" help:"Clean up disconnected clients on the 1st connection"`
	ImportData      string   `arg:"-i,--import-data" help:"Import an exported gob.br file"`
	FwdData         []string `arg:"-f,--fwd-data,separate" help:"Forward incoming data to other instances (repeatable)"`
	FwdReplayMax    int      `arg:"--fwd-replay-max" default:"100" help:"Max number of recent tx msgs kept for replay to (re)connected fwd targets"`
	SelectConnected bool     `arg:"-c,--select-connected" help:"Select the newly connected machine, if no other is connected"`

	// minor params

	EnableClipboard      bool        `arg:"--enable-clipboard" default:"true" help:"Enable clipboard support"`
	EnableMouse          bool        `arg:"--enable-mouse" default:"true" help:"Enable mouse support"`
	JsonlFile            string      `arg:"--jsonl" help:"JSONL log file to match against a selected state via the mach_ctx field, creates ctx.jsonl inside --dir (EXPERIMENTAL)"`
	JsonlLines           int         `arg:"--jsonl-lines" default:"100" help:"Number of mach_ctx lines around the selected tick to write to ctx.jsonl"`
	FilterAutoTx         bool        `arg:"--filter-auto" help:"Filter automatic transitions"`
	FilterAutoCanceledTx bool        `arg:"--filter-auto-canceled" help:"Filter automatic canceled transitions"`
	FilterCanceledTx     bool        `arg:"--filter-canceled" help:"Filter canceled transitions"`
	FilterChecks         bool        `arg:"--filter-checks" help:"Filter check (read-only) transitions"`
	FilterDisconn        bool        `arg:"--filter-disconn" help:"Filter disconnected machines"`
	FilterEmptyTx        bool        `arg:"--filter-empty" help:"Filter empty transitions"`
	FilterErrs           bool        `arg:"--filter-errs" help:"Filter error and warning transitions (Err*, Warn*)"`
	FilterGroup          bool        `arg:"--filter-group" default:"true" help:"Filter transitions by a selected group"`
	FilterHealthTx       bool        `arg:"--filter-health" help:"Filter health-check transitions"`
	FilterLogLevel       am.LogLevel `arg:"--filter-log-level" default:"2" help:"Filter transitions up to this log level, 0-5 (silent-everything)"`
	FilterOutStates      string      `arg:"--filter-out-states" help:"Filter out top-level states matching this regexp"`
	FilterReaderGroup    bool        `arg:"--filter-reader-group" help:"Narrow down the log reader to the selected group"`
	FilterRpcMachs       bool        `arg:"--filter-rpc-machs" help:"Filter RPC machines"`
	FilterQueuedTx       bool        `arg:"--filter-queued" help:"Filter queued transitions"`

	OutputCallLog         bool                 `arg:"--output-call-log" help:"Write called handlers as Go code into call-log/{mach-id}/{mtime}.go inside --dir (EXPERIMENTAL)"`
	OutputClients         bool                 `arg:"--output-clients" help:"Write a detailed client list into clients.md inside --dir"`
	OutputDiagrams        ParamsOutputDiagrams `arg:"--output-diagrams" help:"Enable graph diagrams and set the level of detail for machine diagrams in --dir (0 off, 1-3 on) (EXPERIMENTAL)"`
	OutputDiagConcurrency int                  `arg:"--output-diag-concurrency" default:"3" help:"Max number of state-zoom diagram renders (0 = no limit)"`
	OutputDiagGroup       ParamsOutDiagGroup   `arg:"--output-diag-group" help:"Only show states from the selected group (valid: hide, skip)" default:"hide"`
	OutputDiagLayout      ParamsDiagLayout     `arg:"--output-diag-layout" help:"D2 layout engine for state and graph diagrams (valid: tala, elk, dagre)" default:"tala"`
	OutputDiagTx          ParamsOutDiagTx      `arg:"--output-diag-tx" help:"Dim states and rels unrelated to a transition (valid: called, changed, touched, relations)"`
	OutputGraph           bool                 `arg:"--output-graph" help:"Write the current network graph as graph.(md|mgml) inside --dir (EXPERIMENTAL)"`
	OutputLog             bool                 `arg:"--output-log" help:"Write the current log buffer to log.md inside --dir"`
	OutputMach            bool                 `arg:"--output-mach" default:"true" help:"Write the serialized machine state into mach.yml and schema.yml inside --dir"`
	OutputStackTrace      bool                 `arg:"--output-stacktrace" help:"Write the stack trace of the current queued mutation to stacktrace.md inside --dir (empty when none)"`
	OutputTx              bool                 `arg:"--output-tx" default:"true" help:"Write the current transition with steps into tx.md / d2 / mermaid / txt inside --dir"`

	// ui

	UiMcp      bool `arg:"--ui-mcp" help:"Enable MCP server on port --listen-addr +1 (requires --ui-web) (EXPERIMENTAL)" default:"true"`
	UiPty      bool `arg:"--ui-pty" default:"true" help:"Enable the local PTY UI (disable for a headless 80x25 sim screen, eg for MCP or SSH)"`
	UiSsh      bool `arg:"--ui-ssh" help:"Enable the SSH UI on port --listen-addr +2 (EXPERIMENTAL)"`
	UiLivepage bool `arg:"--ui-livepage" help:"Enable headless livepage HTML mode at /livepage on --listen-addr +1 (requires --ui-web) (EXPERIMENTAL)" default:"true"`
	UiWeb      bool `arg:"--ui-web" default:"true" help:"Start a web server for --dir and diagrams on --listen-addr +1"`
	// TracesNetDiff enables livepage HTML diffing for /traces.
	TracesNetDiff bool `arg:"--traces-netdiff" help:"Send HTML diffs instead of full documents for /traces (EXPERIMENTAL)"`

	// view

	PrintVersion    bool                `arg:"--version" help:"Print version and exit"`
	StartupView     string              `arg:"-v,--view" default:"tree-log" help:"Initial view (tree-log, tree-matrix, matrix)"`
	ViewExpandLinks bool                `arg:"--view-expand-links" help:"Expand all tree links" default:"true"`
	ViewLogWrap     bool                `arg:"--view-log-wrap" help:"Wrap log lines"`
	ViewNarrow      bool                `arg:"--view-narrow" help:"Force a narrow view, independently of the viewport size"`
	ViewRain        bool                `arg:"--view-rain" help:"Show the rain view"`
	ViewReader      bool                `arg:"-r,--view-reader" help:"Show the log reader pane" default:"true"`
	TailMode        bool                `arg:"--view-tail" default:"true" help:"Show the most recent transition"`
	ViewTheme       string              `arg:"--view-theme" default:"dark" help:"Color theme (dark, light)"`
	ViewTimelines   ParamsViewTimelines `arg:"--view-timelines" default:"1" help:"Number of timelines to show (0-2)"`

	// optimization

	LogOpsTtl time.Duration `arg:"--log-ops-ttl" default:"1h" help:"Max time to live for logs level LogOps"`
	MaxMemMb  int           `arg:"--max-mem" default:"1000" help:"Max memory usage (in MB) to flush old transitions"`

	// self-dbg

	DebugAddr    string `arg:"--dbg-am-dbg-addr" help:"Debug this instance of am-dbg with another one"`
	RaceDetector bool   `arg:"--dbg-go-race" help:"Go race detector is enabled"`
	// Id is the ID of this asyncmachine (for debugging).
	Id string `arg:"--dbg-id" default:"am-dbg" help:"ID of this instance"`
	// LogLevel is the log level of this instance (for debugging).
	LogLevel am.LogLevel `arg:"--dbg-log-level" default:"0" help:"Log level produced by this instance, 0-5 (silent-everything)"`
	DbgOtel  bool        `arg:"--dbg-otel" help:"Enable OpenTelemetry tracing for this instance"`
	ProfSrv  string      `arg:"--dbg-prof-srv" help:"Start pprof server"`
	Repl     bool        `arg:"--dbg-repl" help:"Start a REPL server in --dir"`

	// internal params

	// AddrHttp is the computed HTTP server address (ListenAddr port+1).
	AddrHttp string `arg:"-"`
	// AddrRpc is the RPC listen address (same as ListenAddr).
	AddrRpc string `arg:"-"`
	// AddrSsh is the computed SSH server address (ListenAddr port+2).
	AddrSsh string `arg:"-"`
	// DbgLogger is the file logger for this instance.
	DbgLogger *log.Logger `arg:"-"`
	// Filters is the active set of transition filters.
	Filters *Filters `arg:"-"`
	// Print is the output function for status messages
	Print   func(txt string, args ...any) `arg:"-"`
	ProfCpu bool                          `arg:"-"`
	ProfMem bool                          `arg:"-"`
	// Screen is an optional tcell screen projected as an extra UI (tests).
	Screen tcell.Screen `arg:"-"`
	// Version is the computed build version string.
	Version string `arg:"-"`
}

// -----

// ParamsOutputDiagrams is an enum for --output-diagrams
type ParamsOutputDiagrams enum.Member[int]

// 0, 1, 2, 3
var (
	ParamsOutputDiagramsNone  = ParamsOutputDiagrams{0}
	ParamsOutputDiagramsOne   = ParamsOutputDiagrams{1}
	ParamsOutputDiagramsTwo   = ParamsOutputDiagrams{2}
	ParamsOutputDiagramsThree = ParamsOutputDiagrams{3}

	ParamsOutputDiagramsEnum = enum.New(
		ParamsOutputDiagramsNone,
		ParamsOutputDiagramsOne,
		ParamsOutputDiagramsTwo,
		ParamsOutputDiagramsThree,
	)
)

func (p *ParamsOutputDiagrams) UnmarshalText(b []byte) error {
	value, err := strconv.Atoi(string(b))
	if err != nil {
		return fmt.Errorf("invalid value: %s", b)
	}
	res := ParamsOutputDiagramsEnum.Parse(value)
	if res == nil {
		return fmt.Errorf("invalid value: %s", b)
	}
	*p = *res
	return nil
}

// -----

// ParamsOutDiagTx is an enum for --output-diagrams-group
type ParamsOutDiagTx enum.Member[string]

// "", "called", "changed", "touched"
var (
	ParamsOutDiagTxNone      = ParamsOutDiagTx{""}
	ParamsOutDiagTxCalled    = ParamsOutDiagTx{"called"}
	ParamsOutDiagTxMutated   = ParamsOutDiagTx{"mutated"}
	ParamsOutDiagTxTouched   = ParamsOutDiagTx{"touched"}
	ParamsOutDiagTxRelations = ParamsOutDiagTx{"relations"}

	ParamsOutDiagTxEnum = enum.New(ParamsOutDiagTxNone, ParamsOutDiagTxCalled,
		ParamsOutDiagTxMutated, ParamsOutDiagTxTouched, ParamsOutDiagTxRelations)
)

func (p *ParamsOutDiagTx) UnmarshalText(b []byte) error {
	res := ParamsOutDiagTxEnum.Parse(string(b))
	if res == nil {
		return fmt.Errorf("invalid value: %s", b)
	}
	*p = *res
	return nil
}

// -----

// ParamsOutDiagGroup is an enum for --output-diagrams-group
type ParamsOutDiagGroup enum.Member[string]

// "", "hide", "skip"
var (
	ParamsOutDiagGroupNone = ParamsOutDiagGroup{""}
	ParamsOutDiagGroupHide = ParamsOutDiagGroup{"hide"}
	ParamsOutDiagGroupSkip = ParamsOutDiagGroup{"skip"}

	ParamsOutDiagGroupEnum = enum.New(ParamsOutDiagGroupNone,
		ParamsOutDiagGroupHide, ParamsOutDiagGroupSkip)
)

func (p *ParamsOutDiagGroup) UnmarshalText(b []byte) error {
	res := ParamsOutDiagGroupEnum.Parse(string(b))
	if res == nil {
		return fmt.Errorf("invalid value: %s", b)
	}
	*p = *res
	return nil
}

// -----

// ParamsDiagLayout is an enum for --output-diag-layout
type ParamsDiagLayout enum.Member[string]

// "", "tala", "elk", "dagre"
var (
	ParamsDiagLayoutNone  = ParamsDiagLayout{""}
	ParamsDiagLayoutTala  = ParamsDiagLayout{"tala"}
	ParamsDiagLayoutElk   = ParamsDiagLayout{"elk"}
	ParamsDiagLayoutDagre = ParamsDiagLayout{"dagre"}

	ParamsDiagLayoutEnum = enum.New(ParamsDiagLayoutNone, ParamsDiagLayoutTala,
		ParamsDiagLayoutElk, ParamsDiagLayoutDagre)
)

func (p *ParamsDiagLayout) UnmarshalText(b []byte) error {
	res := ParamsDiagLayoutEnum.Parse(string(b))
	if res == nil {
		return fmt.Errorf("invalid value: %s", b)
	}
	*p = *res
	return nil
}

// -----

// ParamsViewTimelines is an enum for --view-timelines
type ParamsViewTimelines enum.Member[int]

// 0, 1, 2
var (
	ParamsViewTimelinesNone = ParamsViewTimelines{0}
	ParamsViewTimelinesOne  = ParamsViewTimelines{1}
	ParamsViewTimelinesTwo  = ParamsViewTimelines{2}

	ParamsViewTimelinesEnum = enum.New(
		ParamsViewTimelinesNone,
		ParamsViewTimelinesOne,
		ParamsViewTimelinesTwo,
	)
)

func (p *ParamsViewTimelines) UnmarshalText(b []byte) error {
	value, err := strconv.Atoi(string(b))
	if err != nil {
		return fmt.Errorf("invalid value: %s", b)
	}
	res := ParamsViewTimelinesEnum.Parse(value)
	if res == nil {
		return fmt.Errorf("invalid value: %s", b)
	}
	*p = *res
	return nil
}

// ///// ///// /////

// ///// FILTERS

// ///// ///// /////

// Filters controls which transitions and log entries are shown.
type Filters struct {
	SkipCanceledTx     bool
	SkipAutoTx         bool
	SkipAutoCanceledTx bool
	SkipEmptyTx        bool
	SkipHealthTx       bool
	SkipQueuedTx       bool
	SkipOutGroup       bool
	SkipChecks         bool
	SkipErrs           bool
	LogLevel           am.LogLevel
	SkipRpcMach        bool
}

func (f *Filters) Equal(filters *Filters) bool {
	if filters == nil || f == nil {
		return false
	}

	return f.SkipCanceledTx == filters.SkipCanceledTx &&
		f.SkipAutoTx == filters.SkipAutoTx &&
		f.SkipAutoCanceledTx == filters.SkipAutoCanceledTx &&
		f.SkipEmptyTx == filters.SkipEmptyTx &&
		f.SkipHealthTx == filters.SkipHealthTx &&
		f.SkipQueuedTx == filters.SkipQueuedTx &&
		f.SkipOutGroup == filters.SkipOutGroup &&
		f.SkipChecks == filters.SkipChecks &&
		f.SkipErrs == filters.SkipErrs &&
		f.LogLevel == filters.LogLevel &&
		f.SkipRpcMach == filters.SkipRpcMach
}

// ///// ///// /////

// ///// PROFILING

// ///// ///// /////

// GetLogger returns a file logger, according to params.
func GetLogger(params *Params, dir string) *log.Logger {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		panic(err)
	}

	if params.LogLevel <= 0 {
		return log.Default()
	}
	name := filepath.Join(dir, "am-dbg.log")

	// file logging
	_ = os.Remove(name)
	file, err := os.OpenFile(name, os.O_CREATE|os.O_WRONLY, 0o666)
	if err != nil {
		panic(err)
	}

	return log.New(file, "", log.LstdFlags)
}

func HandleProfMem(logger *log.Logger, p *Params) {
	if !p.ProfMem {
		return
	}

	f, err := os.Create("mem.prof")
	if err != nil {
		logger.Fatal("could not create memory profile: ", err)
	}
	defer f.Close() // error handling omitted for example

	runtime.GC() // get up-to-date statistics
	if err := pprof.WriteHeapProfile(f); err != nil {
		logger.Fatal("could not write memory profile: ", err)
	}
}

func StartCpuProfile(logger *log.Logger, p *Params) func() {
	if !p.ProfCpu {
		return nil
	}

	f, err := os.Create("cpu.prof")
	if err != nil {
		logger.Fatal("could not create CPU profile: ", err)
	}
	if err := pprof.StartCPUProfile(f); err != nil {
		logger.Fatal("could not start CPU profile: ", err)
	}

	return func() {
		pprof.StopCPUProfile()
		f.Close()
	}
}

func StartCpuProfileSrv(ctx context.Context, logger *log.Logger, p *Params) {
	if p.ProfSrv == "" {
		return
	}
	go func() {
		logger.Println("Starting pprof server on " + p.ProfSrv)
		// TODO support ctx cancel
		if err := http.ListenAndServe(p.ProfSrv, nil); err != nil {
			logger.Fatalf("could not start pprof server: %v", err)
		}
	}()
}

type MachAddress struct {
	MachId string
	TxId   string
	Step   int

	// GET param

	MachTime  uint64
	QueueTick uint64
	HumanTime time.Time

	// selected group
	Group string
	// selected state
	State string

	// ctx:// URL, generated by [am.CtxValue.Url]
	IsCtx     bool
	StateTick uint64
}

type MachTime struct {
	Id   string
	Time uint64
}

func (a *MachAddress) Clone() *MachAddress {
	return &MachAddress{
		MachId:    a.MachId,
		TxId:      a.TxId,
		Step:      a.Step,
		MachTime:  a.MachTime,
		IsCtx:     a.IsCtx,
		StateTick: a.StateTick,
	}
}

// StringBase returns a mach URL without GET params (unless no tx ID). Empty
// string ret if no link.
func (a *MachAddress) StringBase() string {
	if a == nil || a.MachId == "" {
		return ""
	}
	if a.IsCtx {
		return fmt.Sprintf("ctx://%s/%s/%d", a.MachId, a.State, a.StateTick)
	}
	ret := "mach://" + a.MachId

	if a.TxId != "" {
		ret += "/" + a.TxId
		if a.Step != 0 {
			ret += fmt.Sprintf("/%d", a.Step)
		}
	} else if a.MachTime != 0 {
		return ret + fmt.Sprintf("/?t=%d", a.MachTime)
	} else if a.QueueTick != 0 {
		return ret + fmt.Sprintf("/?q=%d", a.QueueTick)
	} else if !a.HumanTime.IsZero() {
		return ret + fmt.Sprintf("/?q=%s", a.HumanTime)
	} else {
		return ""
	}

	return ret
}

// String returns a full mach URL.
func (a *MachAddress) String() string {
	if a.IsCtx {
		return a.StringBase()
	}
	ret := a.StringBase()
	get := []string{}
	if a.MachTime != 0 {
		get = append(get, fmt.Sprintf("t=%d", a.MachTime))
	}
	if a.QueueTick != 0 {
		get = append(get, fmt.Sprintf("q=%d", a.QueueTick))
	}
	if !a.HumanTime.IsZero() {
		get = append(get, fmt.Sprintf("ht=%s", a.HumanTime))
	}
	if a.Group != "" {
		get = append(get, fmt.Sprintf("group=%s", NormalizeGroupName(a.Group)))
	}
	if a.State != "" {
		get = append(get, fmt.Sprintf("state=%s", a.State))
	}

	if len(get) == 0 {
		return ret
	}

	slices.Sort(get)
	return ret + "?" + strings.Join(get, "&")
}

// ParseMachUrl parses mach:// and ctx:// URLs into a [MachAddress]. ctx://
// URLs are generated by [am.CtxValue.Url] and point to a state clock tick
// instead of a transition ID.
func ParseMachUrl(u string) (*MachAddress, error) {
	// TODO merge parsing with addr bar

	parsed, err := url.Parse(u)
	if err != nil {
		return nil, err
	} else if parsed.Host == "" {
		return nil, fmt.Errorf("mach ID missing in: %s", u)
	}

	if parsed.Scheme == "ctx" {
		return parseCtxUrl(u, parsed)
	}

	addr := &MachAddress{
		MachId: parsed.Host,
	}
	p := strings.Split(parsed.Path, "/")
	if len(p) > 1 {
		addr.TxId = p[1]
	}
	if len(p) > 2 {
		if s, err := strconv.Atoi(p[2]); err == nil {
			addr.Step = s
		}
	}

	// get params
	q, err := url.ParseQuery(parsed.RawQuery)
	if err != nil {
		return nil, err
	}
	if v := q.Get("t"); v != "" {
		if s, err := strconv.ParseUint(v, 10, 64); err == nil {
			addr.MachTime = s
		}
	}
	if v := q.Get("q"); v != "" {
		if s, err := strconv.ParseUint(v, 10, 64); err == nil {
			addr.QueueTick = s
		}
	}
	if v := q.Get("ht"); v != "" {
		if t, err := time.Parse(time.RFC3339, v); err == nil {
			addr.HumanTime = t
		}
	}
	addr.State = q.Get("state")
	addr.Group = q.Get("group")

	return addr, nil
}

// parseCtxUrl parses ctx://<mach-id>/<state>/<tick>.
func parseCtxUrl(u string, parsed *url.URL) (*MachAddress, error) {
	p := strings.Split(strings.TrimPrefix(parsed.Path, "/"), "/")
	if len(p) != 2 || p[0] == "" || p[1] == "" {
		return nil, fmt.Errorf(
			"invalid ctx URL, expected ctx://<mach-id>/<state>/<tick>: %s", u)
	}
	tick, err := strconv.ParseUint(p[1], 10, 64)
	if err != nil {
		return nil, fmt.Errorf("invalid state tick in ctx URL %s: %w", u, err)
	}

	return &MachAddress{
		MachId:    parsed.Host,
		State:     p[0],
		StateTick: tick,
		IsCtx:     true,
	}, nil
}

type MsgTxParsed struct {
	StatesAdded   []int
	StatesRemoved []int
	StatesTouched []int
	// TimeSum is machine time after this transition.
	TimeSum       uint64
	TimeDiff      uint64
	ReaderEntries []*LogReaderEntryPtr
	// Transitions which reported this one as their source
	Forks       []MachAddress
	ForksLabels []string
	// QueueTick when this tx should be executed
	ResultTick uint64
}

type MsgSchemaParsed struct {
	// TODO split to group ID, labels
	Groups      map[string]am.S
	GroupsOrder []string
	Hash        string
}

type LogReaderEntry struct {
	Kind LogReaderKind
	// states are empty for logReaderWhenQueue
	States []int
	// CreatedAt is machine time when this entry was created
	CreatedAt uint64
	// ClosedAt is human time when this entry was closed, so it can be disposed.
	ClosedAt time.Time

	// per-type fields

	// Pipe is for logReaderPipeIn, logReaderPipeOut
	Pipe am.MutationType
	// Mach is for logReaderPipeIn, logReaderPipeOut, logReaderMention
	Mach string
	// Ticks is for logReaderWhenTime only
	Ticks am.Time
	// Args is for logReaderWhenArgs only
	Args string
	// QueueTick is for logReaderWhenQueue only
	QueueTick int
}

type LogReaderEntryPtr struct {
	TxId     string
	EntryIdx int
}

type LogReaderKind int

const (
	LogReaderCtx LogReaderKind = iota + 1
	LogReaderWhen
	LogReaderWhenNot
	LogReaderWhenTime
	LogReaderWhenArgs
	LogReaderWhenQueue
	LogReaderPipeIn
	LogReaderPipeOut
	// TODO mentions of machine IDs
	// logReaderMention
)

// ///// ///// /////

// ///// TOOLS

// ///// ///// /////

// ToolName is a debugger's toolbar button.
type ToolName enum.Member[string]

var (
	ToolFilterCanceledTx = ToolName{"skip-canceled"}
	ToolFilterQueuedTx   = ToolName{"skip-queued"}
	ToolFilterAutoTx     = ToolName{"skip-auto"}
	ToolFilterEmptyTx    = ToolName{"skip-empty"}
	ToolFilterHealth     = ToolName{"skip-health"}
	ToolFilterOutGroup   = ToolName{"skip-outgroup"}
	ToolFilterChecks     = ToolName{"skip-checks"}
	ToolFilterErrs       = ToolName{"skip-errs"}
	ToolFilterRpcMachs   = ToolName{"skip-rpc-machs"}
	ToolFilterDisconn    = ToolName{"skip-disconn"}
	ToolLogTimestamps    = ToolName{"hide-timestamps"}
	ToolFilterTraces     = ToolName{"hide-traces"}
	ToolNarrowLayout     = ToolName{"narrow-layout"}
	ToolLog              = ToolName{"log"}
	ToolDiagrams         = ToolName{"diagrams"}
	ToolDiagramsTx       = ToolName{"diag-tx"}
	ToolDiagramsGroup    = ToolName{"diag-group"}
	ToolOutputTx         = ToolName{"out-tx"}
	ToolOutputMach       = ToolName{"out-mach"}
	ToolOutputLog        = ToolName{"out-log"}
	ToolCallLog          = ToolName{"call-log"}
	ToolTimelines        = ToolName{"timelines"}
	ToolReader           = ToolName{"reader"}
	ToolReaderGroup      = ToolName{"reader-group"}
	ToolRain             = ToolName{"rain"}
	ToolLogWrap          = ToolName{"log-wrap"}
	ToolWeb              = ToolName{"web"}
	ToolHelp             = ToolName{"help"}
	ToolPlay             = ToolName{"play"}
	ToolTail             = ToolName{"tail"}
	ToolPrev             = ToolName{"prev"}
	ToolNext             = ToolName{"next"}
	ToolJumpNext         = ToolName{"jump-next"}
	ToolJumpPrev         = ToolName{"jump-prev"}
	ToolFirst            = ToolName{"first"}
	ToolLast             = ToolName{"last"}
	ToolExpand           = ToolName{"expand"}
	ToolMatrix           = ToolName{"matrix"}
	ToolExport           = ToolName{"export"}
	ToolMark             = ToolName{"mark"}
	ToolNextMarker       = ToolName{"next-mark"}
	ToolPrevMarker       = ToolName{"prev-mark"}
	ToolPrevClient       = ToolName{"prev-client"}
	ToolNextClient       = ToolName{"next-client"}

	ToolNames = enum.New(
		ToolFilterCanceledTx,
		ToolFilterQueuedTx,
		ToolFilterAutoTx,
		ToolFilterEmptyTx,
		ToolFilterHealth,
		ToolFilterOutGroup,
		ToolFilterChecks,
		ToolFilterErrs,
		ToolFilterDisconn,
		ToolLogTimestamps,
		ToolFilterTraces,
		ToolNarrowLayout,
		ToolLog,
		ToolDiagrams,
		ToolDiagramsTx,
		ToolDiagramsGroup,
		ToolOutputTx,
		ToolOutputMach,
		ToolOutputLog,
		ToolCallLog,
		ToolTimelines,
		ToolReader,
		ToolReaderGroup,
		ToolRain,
		ToolLogWrap,
		ToolWeb,
		ToolHelp,
		ToolPlay,
		ToolTail,
		ToolPrev,
		ToolNext,
		ToolJumpNext,
		ToolJumpPrev,
		ToolFirst,
		ToolLast,
		ToolExpand,
		ToolMatrix,
		ToolExport,
		ToolMark,
		ToolNextMarker,
		ToolPrevMarker,
		ToolPrevClient,
		ToolNextClient,
	)
)

// ///// ///// /////

// ///// ARGS TODO split per state

// ///// ///// /////

const APrefix = "dbg"

type Args struct {
	am.ArgsBase `json:"-"`
}

func (Args) ArgsPrefix() string {
	return APrefix
}

// A is a struct for debugger arguments. It's a typesafe alternative to [am.A].
type A struct {
	Args `json:"-"`

	// client identification

	ClientId string `log:"client_id"`
	TxId     string `log:"tx_id"`
	ConnId   string `log:"conn_id"`
	ConnIds  []string

	// cursor positioning (1-based)

	Cursor1       int `log:"cursor1" json:",string"`
	CursorMarker1 int `log:"cursor_marker1" json:",string"`
	// TODO merge with Cursor1
	CursorTx1 int `log:"cursor_tx1" json:",string"`

	// navigation

	Amount int  `log:"amount" json:",string"`
	Fwd    bool `log:"fwd" json:",string"`

	// state / group selection

	State string `log:"state"`
	Group string
	// FilterOut is a case-insensitive regexp removing top-level state names.
	FilterOut string `log:"filter_out"`

	// tool toggling

	ToolName ToolName `log:"tool_name"`

	// client init

	Id string `log:"id"`

	// log building

	// 1-based index
	LogRebuildEnd int `json:",string"`
	LogBuffer     string
	LogLevel      am.LogLevel `json:",string"`

	// cursor history / filtering

	SkipHistory bool
	TrimHistory bool
	FilterBack  bool

	// filter / update flags

	FilterTxs       bool
	BuildClientList bool
	Immediate       bool
	FromConnected   bool
	FromPlaying     bool
	MouseFocus      bool

	// display / text

	Text string `log:"text"`
	Uri  string `log:"uri"`
	Addr string `log:"addr"`

	// matrix rain

	Row       int `json:",string"`
	Column    int `json:",string"`
	CurrTxRow int `json:",string"`

	// FocusPrimitive is the UI element receiving focus.
	FocusPrimitive cview.Primitive
	// HttpRequest is for web server route handlers.
	HttpRequest *http.Request
	// HttpResponseWriter is for web server route handlers.
	HttpResponseWriter http.ResponseWriter
	// DoneChan signals completion of a web handler.
	DoneChan chan struct{}
	// WebSocketConn is for WebSocket handlers.
	WebSocketConn *websocket.Conn
	// MsgStruct is the schema message from am-dbg protocol.
	MsgStruct *dbg.DbgMsgStruct
	// MsgsTx is a batch of transaction messages.
	MsgsTx []*dbg.DbgMsgTx

	// DiagDom is parsed HTML for diagram generation.
	DiagDom *goquery.Document
	// DiagName is the name of the diagram being generated.
	DiagName string
	DiagType DiagramType `log:"diag_type"`
}

// ARpc is a subset of A, that can be passed over RPC.
type ARpc struct {
	Args `json:"-"`

	// client identification

	ClientId string `log:"client_id"`
	TxId     string `log:"tx_id"`
	ConnId   string `log:"conn_id"`
	ConnIds  []string

	// cursor positioning (1-based)

	Cursor1       int `log:"cursor1" json:",string"`
	CursorMarker1 int `log:"cursor_marker1" json:",string"`
	// TODO merge with Cursor1
	CursorTx1 int `log:"cursor_tx1" json:",string"`

	// navigation

	Amount int  `log:"amount" json:",string"`
	Fwd    bool `log:"fwd" json:",string"`

	// state / group selection

	State string `log:"state"`
	Group string
	// FilterOut is a case-insensitive regexp removing top-level state names.
	FilterOut string `log:"filter_out"`

	// tool toggling

	ToolName ToolName `log:"tool_name"`

	// client init

	Id string `log:"id"`

	// log building

	LogRebuildEnd int `json:",string"`
	LogBuffer     string
	LogLevel      am.LogLevel `json:",string"`

	// cursor history / filtering

	SkipHistory bool
	TrimHistory bool
	FilterBack  bool

	// filter / update flags

	FilterTxs       bool
	BuildClientList bool
	Immediate       bool
	FromConnected   bool
	FromPlaying     bool
	MouseFocus      bool

	// display / text

	Text string `log:"text"`
	Uri  string `log:"uri"`
	Addr string `log:"addr"`

	// matrix rain

	Row       int `json:",string"`
	Column    int `json:",string"`
	CurrTxRow int `json:",string"`
}

func init() {
	for _, arg := range ArgsRpc {
		gob.Register(arg)
	}
}

// ArgsRpc will be available in the REPL.
var ArgsRpc = []am.ArgsApi{ARpc{}}

// StateCalls is a list binding args to state names.
var StateCalls = []am.CallSignature{
	{States: am.S{ss.StateNameSelected}, Needed: []string{"State"}},
	{States: am.S{ss.Redraw}, Optional: []string{"Immediate"}},
	{States: am.S{ss.Fwd}, Optional: []string{"Amount"}},
	{States: am.S{ss.Back}, Optional: []string{"Amount"}},
	{
		States:   am.S{ss.FwdMarker},
		Desc:     "Go to the next marker.",
		Optional: []string{"Amount"},
	},
	{
		States:   am.S{ss.BackMarker},
		Desc:     "Go to the previous marker.",
		Optional: []string{"Amount"},
	},
	{States: am.S{ss.ConnectEvent}, Needed: []string{"MsgStruct", "ConnId"}},
	{States: am.S{ss.DisconnectEvent}, Needed: []string{"ConnId"}},
	{
		States: am.S{ss.ClientMsg},
		Needed: []string{"MsgsTx", "ConnIds"},
	},
	{
		States: am.S{ss.RemoveClient},
		Needed: []string{"ClientId"},
	},
	{
		States: am.S{ss.SetGroup},
		Needed: []string{"Group"},
	},
	{
		States: am.S{ss.SetFilterOut},
		Needed: []string{"FilterOut"},
	},
	{
		States:   am.S{ss.SelectingClient},
		Needed:   []string{"ClientId"},
		Optional: []string{"Group", "FromConnected"},
	},
	{
		States:   am.S{ss.ClientSelected},
		Optional: []string{"FromConnected", "FromPlaying"},
	},
	{
		States:   am.S{ss.ScrollToTx},
		Optional: []string{"CursorTx1", "TxId", "TrimHistory"},
	},
	{
		States: am.S{ss.ScrollToMarker},
		Needed: []string{"CursorMarker1"},
	},
	{
		States: am.S{ss.ToggleMark},
	},
	{
		States: am.S{ss.ToggleTool},
		Needed: []string{"ToolName"},
		Values: map[string][]string{
			"ToolName": ToolNames.Values(),
		},
	},
	{
		States:   am.S{ss.ToolToggled},
		Optional: []string{"FilterTxs", "BuildClientList"},
	},
	{
		States: am.S{ss.SwitchingClientTx},
		Desc:   "Go to N-th transition of a client.",
		Needed: []string{"ClientId", "CursorTx1"},
	},
	{
		States: am.S{ss.ScrollToMutTx},
		Desc: "ScrollToMutTxState scrolls to a transition which mutated the " +
			"passed state, If fwd is true, it scrolls forward, otherwise backwards.",
		Needed:   []string{"State"},
		Optional: []string{"Fwd"},
	},
	{
		States:   am.S{ss.AfterFocus},
		Needed:   []string{"FocusPrimitive"},
		Optional: []string{"MouseFocus"},
	},
	{
		States:   am.S{ss.Resized},
		Optional: []string{"LogRebuildEnd"},
	},
	{
		States:   am.S{ss.WebReqDiag},
		Needed:   []string{"HttpRequest", "HttpResponseWriter", "DoneChan"},
		Optional: []string{"Uri", "Addr"},
	},
	{
		States: am.S{ss.WebSocketDiag},
		Needed: []string{
			"WebSocketConn", "HttpRequest", "HttpResponseWriter",
			"DoneChan",
		},
		Optional: []string{"Addr"},
	},
	{
		States: am.S{ss.MatrixRainSelected},
		Needed: []string{"Row", "Column", "CurrTxRow"},
	},
}

// ///// ///// /////

// ///// UTILS

// ///// ///// /////

// TODO
func NormalizeGroupName(name string) string {
	name, _, _ = strings.Cut(name, ":")
	return strings.TrimSuffix(strings.ReplaceAll(strings.ReplaceAll(name,
		"-", ""),
		" ", ""),
		"StatesDef")
}

type StateTraceItem struct {
	Label      string
	Source     *MachAddress
	StateNames am.S
}

// DiagramType is a type of a diagram.
type DiagramType enum.Member[string]

var (
	DiagramTypeState = DiagramType{"state"}
	DiagramTypeMach  = DiagramType{"mach"}
	DiagramTypeSteps = DiagramType{"steps"}
	DiagramTypeGraph = DiagramType{"graph"}
)

func (d DiagramType) String() string {
	return d.Value
}

type WsDiagMsg struct {
	// ID of this event (eg refresh)
	Event string
	// ID of this diagram (eg mach ID, state name...)
	Id    string
	Group string
}
