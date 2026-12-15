package machine

import (
	"context"
	"errors"
	"maps"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
)

// ///// ///// /////

// ///// TIME

// ///// ///// /////

// Time

// Time is machine time, an ordered list of state ticks. It's like Clock, but
// indexed by int, instead of string.
// TODO use math/big?
type Time []uint64

// NewTime returns a Time of the same len as [index] with active
// states marked by indexes in [activeStates].
func NewTime(index Time, activeStates []int) Time {
	ret := make(Time, len(index))
	for _, idx := range activeStates {
		ret[idx] = 1
	}

	return ret
}

// Increment adds 1 to a state's tick value
func (t Time) Increment(idx int) Time {
	ret := make(Time, len(t))
	copy(ret, t)
	if idx < len(ret) {
		ret[idx]++
	}
	return ret
}

// String returns an integer representation of the time slice.
func (t Time) String() string {
	ret := ""
	for _, tick := range t {
		if ret != "" {
			ret += " "
		}
		ret += strconv.Itoa(int(tick))
	}

	return ret
}

// Add sums 2 instances of Time and returns a new one.
func (t Time) Add(t2 Time) Time {
	ret := make(Time, len(t))
	if len(t) != len(t2) {
		return t
	}

	for i := range t2 {
		ret[i] = t[i] + t2[i]
	}

	return ret
}

// ToIndex returns a string-indexed version of Time.
func (t Time) ToIndex(index S) *TimeIndex {
	return &TimeIndex{
		Time:  t,
		Index: index,
	}
}

// Filter returns a subset of the Time slice for the given state indexes.
// It's not advised to slice an already sliced time slice.
func (t Time) Filter(idxs []int) Time {
	ret := make(Time, len(idxs))
	for i, idx := range idxs {
		if idx >= len(t) {
			continue
		}
		ret[i] = t[idx]
	}

	return ret
}

// Sum returns a sum of ticks for each state in Time, or narrowed down to
// [idxs].
func (t Time) Sum(idxs []int) uint64 {
	// total sum
	if idxs == nil {
		var sum uint64
		for _, idx := range t {
			sum += idx
		}
		return sum
	}

	// selective sum
	var sum uint64
	for _, idx := range idxs {
		if idx >= len(t) {
			continue
		}
		sum += t[idx]
	}

	return sum
}

// DiffSince returns the number of ticks for each state in Time since the
// passed machine time.
func (t Time) DiffSince(before Time) Time {
	ret := make(Time, len(t))
	if len(t) != len(before) {
		return ret
	}

	for i := range before {
		ret[i] = max(t[i], before[i]) - before[i]
	}

	return ret
}

// NonZeroStates returns a list of state indexes with non-zero ticks in this
// machine time slice.
func (t Time) NonZeroStates() []int {
	ret := make([]int, 0, len(t))

	for i, tick := range t {
		if tick != 0 {
			ret = append(ret, i)
		}
	}

	return ret
}

// After returns true if at least 1 tick in time1 is after time2, optionally
// accepting equal values for true. Requires a deterministic states
// order, eg by using [Machine.VerifyStates].
func (t Time) After(orEqual bool, time2 Time) bool {
	l2 := len(time2)
	for i, t1 := range t {
		// shorter time2 cant be after time1
		if l2 <= i {
			break
		}
		if t1 < time2[i] || (t1 == time2[i] && !orEqual) {
			return false
		}
	}

	return true
}

// Before returns true if at least 1 tick in time1 is before time2, optionally
// accepting equal values for true. Requires a deterministic states
// order, eg by using [Machine.VerifyStates].
func (t Time) Before(orEqual bool, time2 Time) bool {
	l2 := len(time2)
	for i, t1 := range t {
		// shorter time2 cant be after time1
		if l2 <= i {
			break
		}
		if t1 > time2[i] || (t1 == time2[i] && !orEqual) {
			return false
		}
	}

	return true
}

// Equal checks if time1 is equal to time2. Requires a deterministic states
// order, eg by using [Machine.VerifyStates].
func (t Time) Equal(strict bool, time2 Time) bool {
	if strict && len(t) != len(time2) {
		return false
	}

	for i, t1 := range t {
		if t1 != time2[i] {
			return false
		}
	}

	return true
}

// Time - state checking

// Tick is [Machine.Tick] but for an int-based time slice.
func (t Time) Tick(idx int) uint64 {
	// out of bound falls back to 0
	if len(t) <= idx {
		return 0
	}

	return t[idx]
}

// Is1 is [Machine.Is1] but for an int-based time slice.
func (t Time) Is1(idx int) bool {
	if idx == -1 || idx >= len(t) {
		return false
	}
	return IsActiveTick(t[idx])
}

// Is is [Machine.Is] but for an int-based time slice.
func (t Time) Is(idxs []int) bool {
	if len(idxs) == 0 {
		return false
	}

	for _, idx := range idxs {
		// -1 is not found or mach disposed
		if idx == -1 {
			return false
		}
		if !IsActiveTick(t[idx]) {
			return false
		}
	}

	return true
}

// Not is [Machine.Not] but for an int-based time slice.
func (t Time) Not(idxs []int) bool {
	if len(idxs) == 0 {
		return true
	}

	for _, idx := range idxs {
		// -1 is not found or mach disposed
		if idx != -1 && IsActiveTick(t[idx]) {
			return false
		}
	}

	return true
}

// Not1 is [Machine.Not1] but for an int-based time slice.
func (t Time) Not1(idx int) bool {
	if idx == -1 || idx >= len(t) {
		return false
	}

	return !IsActiveTick(t[idx])
}

// Any is [Machine.Any] but for an int-based time slice.
func (t Time) Any(idxs ...[]int) bool {
	for _, list := range idxs {
		if t.Is(list) {
			return true
		}
	}

	return false
}

// Any1 is [Machine.Any1] but for an int-based time slice.
func (t Time) Any1(idxs ...int) bool {
	for _, idx := range idxs {
		if t.Is1(idx) {
			return true
		}
	}

	return false
}

// ActiveStates returns a list of active state indexes in this machine time
// slice. When idxs isn't nil, only the passed indexes are considered.
func (t Time) ActiveStates(idxs []int) []int {
	ret := make([]int, 0, len(idxs))
	for i, tick := range t {
		if !IsActiveTick(tick) {
			continue
		}
		ret = append(ret, i)
	}

	return ret
}

// TimeIndex

// TimeIndex is [Time] with a bound state index (list of state names). It's not
// suitable for storage, use [Time] instead. See [Clock] for a simpler type with
// ticks indexes by state names.
type TimeIndex struct {
	Time
	Index S
}

// NewTimeIndex returns a TimeIndex of the same len as [index] with active
// states marked by indexes in [activeStates].
func NewTimeIndex(index S, activeStates []int) *TimeIndex {
	ret := &TimeIndex{
		Index: index,
		Time:  make(Time, len(index)),
	}
	for _, idx := range activeStates {
		ret.Time[idx] = 1
	}

	return ret
}

// String returns a string representation of the time slice.
func (t TimeIndex) String() string {
	return j(t.ActiveStates(nil))
}

// StateName returns the name of the state at the given index.
func (t TimeIndex) StateName(idx int) string {
	if idx >= len(t.Index) {
		return ""
	}

	return t.Index[idx]
}

// Sum is [Time.Sum] but for a string-based time slice.
func (t TimeIndex) Sum(states S) uint64 {
	return t.Time.Sum(StatesToIndex(t.Index, states))
}

// Filter is [Time.Filter] but for a string-based time slice.
func (t TimeIndex) Filter(states S) *TimeIndex {
	return t.Time.Filter(StatesToIndex(t.Index, states)).ToIndex(states)
}

// NonZeroStates is [Time.NonZeroStates] but for a string-based time slice.
func (t TimeIndex) NonZeroStates() S {
	return IndexToStates(t.Index, t.Time.NonZeroStates())
}

// TimeIndex - state checking

// Is is [Machine.Is] but for a string-based time slice.
func (t TimeIndex) Is(states S) bool {
	return t.Time.Is(StatesToIndex(t.Index, states))
}

// Is1 is [Machine.Is1] but for a string-based time slice.
func (t TimeIndex) Is1(state string) bool {
	return t.Time.Is(StatesToIndex(t.Index, S{state}))
}

// Not is [Machine.Not] but for a string-based time slice.
func (t TimeIndex) Not(states S) bool {
	return t.Time.Not(StatesToIndex(t.Index, states))
}

// Not1 is [Machine.Not1] but for a string-based time slice.
func (t TimeIndex) Not1(state string) bool {
	return t.Time.Not(StatesToIndex(t.Index, S{state}))
}

// Any is [Machine.Any] but for a string-based time slice.
func (t TimeIndex) Any(states ...string) bool {
	params := make([][]int, len(states))
	for i, state := range states {
		params[i] = StatesToIndex(t.Index, S{state})
	}

	return t.Time.Any(params...)
}

// Any1 is [Machine.Any1] but for a string-based time slice.
func (t TimeIndex) Any1(states ...string) bool {
	return t.Time.Any1(StatesToIndex(t.Index, states)...)
}

// ActiveStates is [Machine.ActiveStates] but for a string-based time slice.
func (t TimeIndex) ActiveStates(states S) S {
	ret := S{}
	for i, tick := range t.Time {
		if !IsActiveTick(tick) {
			continue
		}
		name := "unknown" + strconv.Itoa(i)
		if len(t.Index) > i {
			name = t.Index[i]
		}
		if states != nil && !slices.Contains(states, name) {
			continue
		}

		ret = append(ret, name)
	}

	return ret
}

// ///// ///// /////

// ///// LOGGING, TRACING

// ///// ///// /////

// Context

type (
	CtxKeyName struct{}
	CtxValue   struct {
		Id    string
		State string
		Tick  uint64
		Event *Event
		// MachTime is under env AM_DEBUG
		MachTime uint64
	}
)

func (c *CtxValue) String() string {
	return c.Url()
}

func (c *CtxValue) UrlTx(incTime bool) string {
	tx := c.TxId()
	if tx == "" {
		return ""
	}
	suf := ""
	if c.MachTime > 0 && incTime {
		suf = sprintf("?t=%d", c.MachTime)
	}

	return sprintf("mach://%s/%s%s", c.Id, tx, suf)
}

func (c *CtxValue) Url() string {
	return sprintf("ctx://%s/%s/%d", c.Id, c.State, c.Tick)
}

func (c *CtxValue) TxId() string {
	if c.Event != nil && c.Event.TransitionId != "" {
		return c.Event.TransitionId
	}
	return ""
}

var CtxKey = &CtxKeyName{}

func CtxToCtxValue(ctx context.Context) *CtxValue {
	v, _ := ctx.Value(CtxKey).(CtxValue)
	return &v
}

func CtxToEv(ctx context.Context) *Event {
	v := CtxToCtxValue(ctx)
	if v.Event == nil {
		return &Event{}
	}
	return v.Event
}

// CtxToUrl returns "mach_ctx" slog field value for context instances created
// by [Machine.NewStateCtx], or an empty string. "mach_ctx" fields are processed
// by `am-dbg --jsonl` into tmp/ctx.jsonl for the selected state.
func CtxToUrl(ctx context.Context) string {
	if val, ok := ctx.Value(CtxKey).(CtxValue); !ok {
		return ""
	} else {
		return val.Url()
	}
}

// EvToCtx will inject *Event into [ctx] under [CtxKey]. Useful for passing
// events for tracing, does not work with [Machine.Fork].
func EvToCtx(ctx context.Context, e *Event) context.Context {
	if e == nil {
		return ctx
	}

	v, _ := ctx.Value(CtxKey).(CtxValue)
	v.Event = e.Export()
	return context.WithValue(ctx, CtxKey, v)
}

// LoggerFn is a logging function for the machine.
type LoggerFn func(level LogLevel, msg string, args ...any)

// LogArgsMapperFn is a function that maps arguments to be logged. Useful for
// debugging. See NewLogArgsMapper.
type LogArgsMapperFn func(args A) map[string]string

type LogEntry struct {
	Level LogLevel
	Text  string
}

// LogLevel defines the level of details in the produced log (0-5).
type LogLevel int

const (
	// LogNothing means no logging, including external msgs.
	LogNothing LogLevel = iota
	// LogExternal will show ony external user msgs.
	LogExternal
	// LogChanges means logging state changes and external msgs.
	LogChanges
	// LogOps means LogChanges + logging all the operations.
	LogOps
	// LogDecisions means LogOps + logging all the decisions behind them.
	LogDecisions
	// LogEverything means LogDecisions + all event and handler names, and more.
	LogEverything
)

// String returns a human form of a log level.
func (l LogLevel) String() string {
	switch l {
	case LogNothing:
		fallthrough
	default:
		return "nothing"
	case LogExternal:
		return "external"
	case LogChanges:
		return "changes"
	case LogOps:
		return "ops"
	case LogDecisions:
		return "decisions"
	case LogEverything:
		return "everything"
	}
}

// Level returns a number form of a log level.
func (l LogLevel) Level() string {
	return strconv.Itoa(int(l))
}

// LogArgsMapperMerge returns a single log args mapper from many log arg
// mappers.
func LogArgsMapperMerge(mappers ...LogArgsMapperFn) LogArgsMapperFn {
	return func(args A) map[string]string {
		ret := make(map[string]string, 0)
		for _, m := range mappers {
			for k, v := range m(args) {
				ret[k] = v
			}
		}

		return ret
	}
}

// SemLogger is a semantic logger for structured events. It's consist of:
// - enable / enabled methods
// - text logger utils
// - setters for external semantics (eg pipes)
// It's WIP, and eventually it will replace (but not remove) the text logger.
type SemLogger interface {
	// graph

	// AddPipeOut informs that [sourceState] has been piped out into [targetMach].
	// The name of the target state is unknown.
	AddPipeOut(isAdd bool, sourceState, targetMach string)
	// AddPipeIn informs that [targetState] has been piped into this machine from
	// [sourceMach]. The name of the source state is unknown.
	AddPipeIn(isAdd bool, targetState, sourceMach string)
	// RemovePipes removes all pipes for the passed machine ID.
	RemovePipes(machId string)
	// Pipes return log entries for currently bound pipes. Useful for late
	// debugging.
	Pipes() []*LogEntry
	// SetTags marks a change of the machine's tags.
	SetTags()
	// TODO AddHandlerBinding
	// TODO RemoveHandlerBinding
	// TODO HandlerBindings

	// granular logging switches

	// IsCan return true when the machine is logging Can* methods.
	IsCan() bool
	// EnableCan enables / disables logging of Can* methods.
	EnableCan(enable bool)
	// IsSteps return true when the machine is logging transition steps.
	IsSteps() bool
	// EnableSteps enables / disables logging of transition steps.
	EnableSteps(enable bool)
	// IsGraph returns true when the machine is logging graph structures.
	IsGraph() bool
	// EnableGraph enables / disables logging of graph structures.
	EnableGraph(enable bool)
	// EnableId enables or disables the logging of the machine's ID in log
	// messages.
	EnableId(val bool)
	// IsId returns true when the machine is logging the machine's ID in log
	// messages.
	IsId() bool
	// EnableQueued enables or disables the logging of queued mutations.
	EnableQueued(val bool)
	// IsQueued returns true when the machine is logging queued mutations.
	IsQueued() bool
	// EnableStateCtx enables or disables the logging of active state contexts.
	EnableStateCtx(val bool)
	// IsStateCtx returns true when the machine is logging active state contexts.
	IsStateCtx() bool
	// EnableWhen enables or disables the logging of "when" methods.
	EnableWhen(val bool)
	// IsWhen returns true when the machine is logging "when" methods.
	IsWhen() bool
	// EnableArgs enables or disables the logging known args.
	EnableArgs(val bool)
	// IsArgs returns true when the machine is logging known args.
	IsArgs() bool

	// logger

	// SetLogger sets a custom logger function.
	SetLogger(logger LoggerFn)
	// Logger returns the current custom logger function or nil.
	Logger() LoggerFn
	// SetLevel sets the log level of the machine.
	SetLevel(lvl LogLevel)
	// Level returns the log level of the machine.
	Level() LogLevel
	// SetEmpty creates an empty logger that does nothing and sets the log
	// level in one call. Useful when combined with am-dbg. Requires LogChanges
	// log level to produce any output.
	SetEmpty(lvl LogLevel)
	// SetSimple takes log.Printf and sets the log level in one
	// call. Useful for testing. Requires LogChanges log level to produce any
	// output.
	SetSimple(logf func(format string, args ...any), level LogLevel)
	// SetArgsMapper accepts a function which decides which mutation arguments
	// to log. See NewLogArgsMapper or create one.
	SetArgsMapper(mapper LogArgsMapperFn)
	// SetArgsMapperDef binds and extends the default NewLogArgsMapper and LogArgs
	// with [additional] arguments to be logged.
	SetArgsMapperDef(additional ...string)
	// ArgsMapper returns the current log args mapper function.
	ArgsMapper() LogArgsMapperFn
}

// SemConfig defines a config for SemLogger.
type SemConfig struct {
	// TODO
	Full bool

	Steps    bool
	Graph    bool
	Can      bool
	Queued   bool
	Args     bool
	When     bool
	StateCtx bool
}

type semLogger struct {
	mach        *Machine
	steps       atomic.Bool
	graph       atomic.Bool
	queued      atomic.Bool
	args        atomic.Bool
	can         atomic.Bool
	pipes       []Pipe
	pipesMx     sync.Mutex
	tagMTimeSum atomic.Uint64
}

type Pipe struct {
	// Add or Remove mutation
	IsAdd bool

	// non-empty for outbound pipes
	SourceState string
	// non-empty for outbound pipes
	TargetMach string

	// non-empty for inbound pipes
	TargetState string
	// non-empty for inbound pipes
	SourceMach string
}

// implement [SemLogger]
var _ SemLogger = &semLogger{}

func (s *semLogger) SetArgsMapper(mapper LogArgsMapperFn) {
	s.mach.logArgs.Store(&mapper)
}

func (s *semLogger) SetArgsMapperDef(additional ...string) {
	logArgs := NewLogArgsMapper(0, slices.Concat(LogArgs, additional))
	s.SetArgsMapper(logArgs)
}

func (s *semLogger) ArgsMapper() LogArgsMapperFn {
	fn := s.mach.logArgs.Load()
	if fn == nil {
		return nil
	}
	return *fn
}

func (s *semLogger) EnableId(val bool) {
	s.mach.logId.Store(val)
}

func (s *semLogger) IsId() bool {
	return s.mach.logId.Load()
}

func (s *semLogger) SetLogger(fn LoggerFn) {
	if fn == nil {
		s.mach.logger.Store(nil)
		return
	}
	s.mach.logger.Store(&fn)
}

func (s *semLogger) Logger() LoggerFn {
	if l := s.mach.logger.Load(); l != nil {
		return *l
	}

	return nil
}

func (s *semLogger) SetLevel(lvl LogLevel) {
	s.mach.logLevel.Store(&lvl)
}

func (s *semLogger) Level() LogLevel {
	return *s.mach.logLevel.Load()
}

func (s *semLogger) SetEmpty(lvl LogLevel) {
	var logger LoggerFn = func(_ LogLevel, msg string, args ...any) {
		// no-op
	}
	s.mach.logger.Store(&logger)
	s.mach.logLevel.Store(&lvl)
}

func (s *semLogger) SetSimple(
	logf func(format string, args ...any), level LogLevel,
) {
	if logf == nil {
		panic("logf cannot be nil")
	}

	var logger LoggerFn = func(_ LogLevel, msg string, args ...any) {
		logf(msg, args...)
	}
	s.mach.logger.Store(&logger)
	s.mach.logLevel.Store(&level)
}

func (s *semLogger) AddPipeOut(isAdd bool, sourceState, targetMach string) {
	if !s.IsGraph() {
		return
	}

	kind := "remove"
	if isAdd {
		kind = "add"
	}
	s.mach.log(LogOps, "[pipe-out:%s] %s to %s", kind, sourceState,
		targetMach)

	// store
	s.pipesMx.Lock()
	defer s.pipesMx.Unlock()
	s.pipes = append(s.pipes, Pipe{
		IsAdd:       isAdd,
		SourceState: sourceState,
		TargetMach:  targetMach,
	})
}

func (s *semLogger) AddPipeIn(isAdd bool, targetState, sourceMach string) {
	if !s.IsGraph() {
		return
	}

	kind := "remove"
	if isAdd {
		kind = "add"
	}
	s.mach.log(LogOps, "[pipe-in:%s] %s from %s", kind, targetState,
		sourceMach)

	// store
	s.pipesMx.Lock()
	defer s.pipesMx.Unlock()
	s.pipes = append(s.pipes, Pipe{
		IsAdd:       isAdd,
		TargetState: targetState,
		SourceMach:  sourceMach,
	})
}

func (s *semLogger) RemovePipes(machId string) {
	if !s.IsGraph() {
		return
	}

	s.mach.log(LogOps, "[pipe:gc] %s", machId)

	s.pipesMx.Lock()
	defer s.pipesMx.Unlock()
	s.pipes = slices.DeleteFunc(s.pipes, func(p Pipe) bool {
		return p.SourceMach == machId || p.TargetMach == machId
	})
}

func (s *semLogger) Pipes() []*LogEntry {
	if !s.IsGraph() {
		return nil
	}

	s.pipesMx.Lock()
	defer s.pipesMx.Unlock()

	ret := make([]*LogEntry, len(s.pipes))
	for i, p := range s.pipes {
		kind := "remove"
		if p.IsAdd {
			kind = "add"
		}

		// outbound
		var text string
		if p.SourceState != "" {
			text = sprintf("[pipe-out:%s] %s to %s", kind, p.SourceState,
				p.TargetMach)
		} else {
			text = sprintf("[pipe-in:%s] %s from %s", kind, p.TargetState,
				p.SourceMach)
		}
		ret[i] = &LogEntry{
			Level: LogOps,
			Text:  text,
		}
	}

	return ret
}

func (s *semLogger) SetTags() {
	if !s.IsGraph() {
		return
	}

	s.mach.log(LogOps, "[tags] #%s", slices.Concat(s.mach.Tags()))
	s.tagMTimeSum.Store(s.mach.Time(nil).Sum(nil))
}

func (s *semLogger) IsSteps() bool {
	return s.steps.Load()
}

func (s *semLogger) EnableSteps(enable bool) {
	s.steps.Store(enable)
}

func (s *semLogger) IsCan() bool {
	return s.can.Load()
}

func (s *semLogger) EnableCan(enable bool) {
	s.can.Store(enable)
}

func (s *semLogger) IsGraph() bool {
	return s.graph.Load()
}

func (s *semLogger) EnableGraph(enable bool) {
	s.graph.Store(enable)
}

func (s *semLogger) IsQueued() bool {
	return s.queued.Load()
}

func (s *semLogger) EnableQueued(enable bool) {
	s.queued.Store(enable)
}

func (s *semLogger) IsArgs() bool {
	return s.args.Load()
}

func (s *semLogger) EnableArgs(enable bool) {
	s.args.Store(enable)
}

// TODO optimize: more data types to disable

func (s *semLogger) EnableStateCtx(enable bool) {
	// TODO
}

func (s *semLogger) IsStateCtx() bool {
	return false
}

func (s *semLogger) IsWhen() bool {
	return false
}

func (s *semLogger) EnableWhen(enable bool) {
	// TODO
}

// LogArgs is a list of common argument names to be logged. Useful for
// debugging.
var LogArgs = []string{
	"name", "id", "port", "addr", "err", "path", "url",
	"uri",
}

// LogArgsMaxLen is the default maximum length of the arg's string
// representation.
var LogArgsMaxLen = 20

// NewLogArgsMapper returns a mapper function for [Opts.LogArgs]. Useful for
// debugging untyped argument maps. Usually [names] extend defaults from
// [LogArgs].
//
// maxLen: maximum length of the arg's string representation). Defaults to
// LogArgsMaxLen,
func NewLogArgsMapper(
	maxLen int, names []string,
) func(args A) map[string]string {
	// TODO make it work with default Exception/err argument

	if maxLen == 0 {
		maxLen = LogArgsMaxLen
	}

	return func(args A) map[string]string {
		oks := make([]bool, len(names))
		found := 0
		for i, name := range names {
			_, ok := args[name]
			oks[i] = ok
			found++
		}
		if found == 0 {
			return nil
		}
		ret := make(map[string]string)
		for i, name := range names {
			if !oks[i] {
				continue
			}
			ret[name] = truncateStr(sprintf("%v", args[name]), maxLen)
		}

		return ret
	}
}

func MutationFormatArgs(matched map[string]string) string {
	if len(matched) == 0 {
		return ""
	}

	// sort by name
	var ret []string
	names := slices.Collect(maps.Keys(matched))
	slices.Sort(names)
	for _, k := range names {
		v := matched[k]
		ret = append(ret, k+"="+v)
	}

	return " (" + strings.Join(ret, " ") + ")"
}

// Tracer is an interface for logging machine transitions and events, used by
// Opts.Tracers and Machine.BindTracer.
type Tracer interface {
	// TODO godoc

	TracerId() string
	TransitionInit(transition *Transition)
	TransitionStart(transition *Transition)
	TransitionFinals(transition *Transition)
	TransitionEnd(transition *Transition)
	MutationQueued(machine Api, mutation *Mutation)
	HandlerStart(transition *Transition, emitter string, handler string)
	HandlerEnd(transition *Transition, emitter string, handler string)
	// MachineInit is called only for machines with tracers added via
	// Opts.Tracers.
	MachineInit(machine Api) context.Context
	MachineDispose(machID string)
	NewSubmachine(parent, machine Api)
	Inheritable() bool
	QueueEnd(machine Api)
	SchemaChange(machine Api, old Schema)
	// TODO v0.20 TagChange
	VerifyStates(machine Api)
}

// TracerNoOp is a no-op implementation of Tracer, used for embedding.
type TracerNoOp struct {
	Id string
}

func (t *TracerNoOp) TracerId() string {
	if t.Id == "" {
		panic("tracer ID required")
	}

	return t.Id
}

func (t *TracerNoOp) TransitionInit(transition *Transition)          {}
func (t *TracerNoOp) TransitionStart(transition *Transition)         {}
func (t *TracerNoOp) TransitionFinals(transition *Transition)        {}
func (t *TracerNoOp) TransitionEnd(transition *Transition)           {}
func (t *TracerNoOp) MutationQueued(machine Api, mutation *Mutation) {}
func (t *TracerNoOp) HandlerStart(
	transition *Transition, emitter string, handler string) {
}

func (t *TracerNoOp) HandlerEnd(
	transition *Transition, emitter string, handler string) {
}

func (t *TracerNoOp) MachineInit(machine Api) context.Context {
	return nil
}
func (t *TracerNoOp) MachineDispose(machID string)      {}
func (t *TracerNoOp) NewSubmachine(parent, machine Api) {}
func (t *TracerNoOp) QueueEnd(machine Api)              {}

func (t *TracerNoOp) SchemaChange(machine Api, old Schema) {}
func (t *TracerNoOp) VerifyStates(machine Api)             {}
func (t *TracerNoOp) Inheritable() bool                    { return false }

var _ Tracer = &TracerNoOp{}

// ///// ///// /////

// ///// EVENT

// ///// ///// /////

// Event struct represents a single event of a Mutation within a Transition.
// One event can have 0-n handlers.
type Event struct {
	// Ctx is an optional context this event is constrained by.
	Ctx context.Context
	// Name of the handler method (eg FooState).
	Name string
	// MachineId is the ID of the parent machine.
	MachineId string
	// TransitionId is the ID of the parent transition.
	TransitionId string
	// Args is a map of named arguments for a Mutation.
	Args A
	// IsCheck is true if this event is a check event, fired by one of Can*()
	// methods. Useful for avoiding flooding the log with errors.
	IsCheck bool

	// Machine is the machine that the event belongs to. It can be used to access
	// the current Transition and Mutation.
	machine *Machine
	machApi Api

	// rejected holds implied states rejected via AcceptWithout during the
	// current handler call. Collected by processHandlers for partial acceptance.
	rejected S
}

// NewEvent creates a new Event struct with private fields initialized.
func NewEvent(mach *Machine, machApi Api) *Event {
	return &Event{
		machine: mach,
		machApi: machApi,
	}
}

// Mutation returns the Mutation of an Event.
func (e *Event) Mutation() *Mutation {
	t := e.Machine().Transition()
	if t == nil {
		return nil
	}
	return t.Mutation
}

func (e *Event) Machine() *Machine {
	return e.machine
}

// Transition returns the Transition of an Event.
func (e *Event) Transition() *Transition {
	if e.machApi == nil {
		return nil
	}

	return e.machApi.Transition()
}

// IsValid confirm this event should still be processed. Useful for negotiation
// handlers, which can't use state context.
func (e *Event) IsValid() bool {
	tx := e.Transition()
	if tx == nil {
		return false
	}
	// optional ctx
	if e.Ctx != nil && e.Ctx.Err() != nil {
		return false
	}

	return e.TransitionId == tx.Id && !tx.IsCompleted.Load() &&
		tx.IsAccepted.Load()
}

// StateCalled returns true if the state of this event has been explicitly
// called (requested) in the current transition. Useful as a guard for partial
// acceptance. Returns false for events not bound to a single state, eg
// AnyEnter.
func (e *Event) StateCalled() bool {
	tx := e.Transition()
	if tx == nil {
		return false
	}

	state := e.StateName()
	return state != "" && tx.CalledStates().Has(state)
}

// StateImplied returns true if the state of this event is about to be
// activated, but wasn't explicitly called (requested) in the current
// transition. Such states are implied by relations of the called states.
// Useful as a guard for partial acceptance, together with [Event.StateCalled].
// Returns false for events not bound to a single state, eg AnyEnter.
func (e *Event) StateImplied() bool {
	tx := e.Transition()
	if tx == nil {
		return false
	}

	state := e.StateName()
	return state != "" && tx.ImpliedStates().Has(state)
}

// Accept returns all called states of the transition, effectively accepting
// the whole transition. Meant to be returned from a negotiation handler.
func (e *Event) Accept() S {
	tx := e.Transition()
	if tx == nil {
		return nil
	}

	return tx.CalledStates()
}

// AcceptWithout1 returns all called states of the transition, except for the
// passed state. See [Event.AcceptWithout].
func (e *Event) AcceptWithout1(state string) S {
	return e.AcceptWithout(S{state})
}

// AcceptWithout returns all called states of the transition, except for the
// passed states. Both called and implied states can be rejected this way;
// rejected implied states will be excluded from the relation resolution. An
// empty result means a full rejection of the transition.
func (e *Event) AcceptWithout(states S) S {
	tx := e.Transition()
	if tx == nil {
		return e.Cancel()
	}

	called := tx.CalledStates()
	implied := tx.ImpliedStates()
	rejected := tx.RejectedStates()

	// only states taking part in the transition can be rejected
	for _, s := range states {
		if called.Has(s) || implied.Has(s) || rejected.Has(s) {
			continue
		}
		return e.Cancel()
	}

	// collect implied states to be injected into the resolver
	for _, s := range states {
		if !called.Has(s) && !rejected.Has(s) && !e.rejected.Has(s) {
			e.rejected = append(e.rejected, s)
		}
	}

	return called.Delete(states)
}

// AcceptWithoutThis returns all called states of the transition, except for
// the state of this event. Works for both called and implied states. For
// events not bound to a single state (eg AnyEnter), or states not taking part
// in the transition, it cancels the whole transition.
func (e *Event) AcceptWithoutThis() S {
	state := e.StateName()
	if state == "" {
		return e.Cancel()
	}

	return e.AcceptWithout1(state)
}

// Cancel cancels the whole transition, the same way as returning false from a
// negotiation handler. Meant to be returned from a negotiation handler.
func (e *Event) Cancel() S {
	return nil
}

// StateName returns the state this event is bound to, based on the
// handler name. Returns empty for Any state global handlers.
func (e *Event) StateName() string {
	switch {
	case strings.HasSuffix(e.Name, SuffixEnter):
		state := strings.TrimSuffix(e.Name, SuffixEnter)
		if state != StateAny {
			return state
		}

	case strings.HasSuffix(e.Name, SuffixExit):
		return strings.TrimSuffix(e.Name, SuffixExit)

	case strings.HasSuffix(e.Name, SuffixState):
		state := strings.TrimSuffix(e.Name, SuffixState)
		if state != StateAny {
			return state
		}

	case strings.HasSuffix(e.Name, SuffixEnd):
		return strings.TrimSuffix(e.Name, SuffixEnd)
	}

	return ""
}

// Export clones only the essential data of the Event. Useful for tracing vs GC.
func (e *Event) Export() *Event {
	id := e.MachineId
	if e.Machine() != nil {
		id = e.Machine().Id()
	}

	return &Event{
		MachineId:    id,
		Name:         e.Name,
		TransitionId: e.TransitionId,
		IsCheck:      e.IsCheck,
	}
}

// Clone clones the event struct, making it writable.
func (e *Event) Clone() *Event {
	e2 := e.Export()

	// non-exportable fields
	e2.Args = e.Args
	e2.Ctx = e.Ctx

	return e2
}

// SwapArgs clone the event and assign new args.
func (e *Event) SwapArgs(args A) *Event {
	e2 := e.Clone()
	e2.Args = args

	return e2
}

func (e *Event) String() string {
	mach := e.Machine()
	if mach == nil {
		return e.Mutation().String()
	}

	return e.Mutation().StringFromIndex(mach.StateNames())
}

// ///// ///// /////

// ///// ERROR HANDLING

// ///// ///// /////

// ExceptionHandler provide a basic StateException state support, as should be
// embedded into handler structs in most of the cases. Because ExceptionState
// will be called after [Machine.HandlerDeadline], it should handle locks
// on its own (to not race with itself).
//
// The default ExceptionHandler doesn't have to be initialized
// (_ nil-compatible).
type ExceptionHandler struct{}

type recoveryData struct {
	err   any
	stack string
	event *Event
}

// ExceptionState is a final entry handler for the StateException state.
// ArgsBase:
// - err error: The error that caused the StateException state.
// - panic *ExceptionArgsPanic: Optional details about the panic.
func (_ *ExceptionHandler) ExceptionState(e *Event) {
	// TODO handle ErrHandlerTimeout to ErrHandlerTimeoutState (if present)

	args := ParseArgs[AException](e.Args)
	err := args.Err
	trace := args.ErrTrace
	mach := e.Machine()

	// err
	if err == nil {
		err = errors.New("missing error in args to ExceptionState")
	}
	if args.Panic == nil {
		errMsg := strings.TrimSpace(err.Error())

		// TODO more mutation info
		if mach.LogStackTrace && trace != "" {
			mach.log(LogChanges, "[error] %s\n%s", errMsg, trace)
		} else {
			mach.log(LogChanges, "[error] %s", errMsg)
		}

		return
	}

	// handler panic info
	mutType := args.Panic.Transition.Mutation.Type
	if mach.LogStackTrace && trace != "" {
		// stack trace
		mach.log(LogChanges, "[error:%s] %s (%s)\n%s", mutType,
			j(args.Panic.CalledStates), err, trace)
	} else {
		// no stack trace
		mach.log(LogChanges, "[error:%s] %s (%s)", mutType,
			j(args.Panic.CalledStates), err)
	}
}

// ExceptionHandlerFinals returns a finals map for [ExceptionHandler], useful
// with [Machine.HandlersBindMaps] in no-reflection builds.
func ExceptionHandlerFinals(h *ExceptionHandler) map[string]HandlerFinal {
	return map[string]HandlerFinal{
		StateException + SuffixState: h.ExceptionState,
	}
}

// NewLastTxTracer returns a Tracer that logs the last transition.
func NewLastTxTracer() *LastTxTracer {
	return &LastTxTracer{}
}

// TODO add TTL, ctx
type LastTxTracer struct {
	*TracerNoOp
	lastTx atomic.Pointer[Transition]
}

func (t *LastTxTracer) TracerId() string {
	return "lasttx"
}

func (t *LastTxTracer) TransitionEnd(transition *Transition) {
	t.lastTx.Store(transition)
}

// Load returns the last transition.
func (t *LastTxTracer) Load() *Transition {
	return t.lastTx.Load()
}

func (t *LastTxTracer) String() string {
	tx := t.lastTx.Load()
	if tx == nil {
		return ""
	}

	return tx.String()
}
