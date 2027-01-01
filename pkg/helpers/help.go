// Package helpers is a set of useful functions when working with async state
// machines.
package helpers

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log/slog"
	"maps"
	"math"
	"os"
	"reflect"
	"regexp"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/alitto/pond/v2"
	cql2 "github.com/exergy-dev/go-cql2"
	_ "github.com/exergy-dev/go-cql2/codecs"
	"github.com/failsafe-go/failsafe-go"
	"github.com/failsafe-go/failsafe-go/retrypolicy"

	"github.com/pancsta/asyncmachine-go/internal/nofmt"
	"github.com/pancsta/asyncmachine-go/internal/utils"
	am "github.com/pancsta/asyncmachine-go/pkg/machine"
	ssam "github.com/pancsta/asyncmachine-go/pkg/states"
	ampipe "github.com/pancsta/asyncmachine-go/pkg/states/pipes"
	"github.com/pancsta/asyncmachine-go/pkg/telemetry/dbg"
)

const (
	// EnvAmLogPrint prints machine log to stdout.
	EnvAmLogPrint = "AM_LOG_PRINT"
	// EnvAmHealthcheck enables a healthcheck ticker for every debugged machine.
	EnvAmHealthcheck = "AM_HEALTHCHECK"
	// EnvAmTestRunner indicates the main test tunner, disables any telemetry.
	EnvAmTestRunner = "AM_TEST_RUNNER"
	// EnvAmLogFull enables all the features of [am.SemLogger].
	EnvAmLogFull = "AM_LOG_FULL"
	// EnvAmLogSteps logs transition steps.
	// See [am.SemLogger.EnableSteps].
	// "1" | "" (default)
	EnvAmLogSteps = "AM_LOG_STEPS"
	// EnvAmLogGraph logs the graph structure (pipes and tags).
	// See [am.SemLogger.EnableGraph].
	// "1" | "" (default)
	EnvAmLogGraph = "AM_LOG_GRAPH"
	// EnvAmLogChecks logs Can methods. See [am.SemLogger.EnableCan].
	// "1" | "" (default)
	EnvAmLogChecks = "AM_LOG_CHECKS"
	// EnvAmLogQueued logs queued mutations. See [am.SemLogger.EnableQueued].
	// "1" | "" (default)
	EnvAmLogQueued = "AM_LOG_QUEUED"
	// EnvAmLogArgs logs mutation args. See [am.SemLogger.EnableArgs].
	// "1" | "" (default)
	EnvAmLogArgs = "AM_LOG_ARGS"
	// EnvAmLogWhen logs When methods. See [am.SemLogger.EnableWhen].
	// "1" | "" (default)
	EnvAmLogWhen = "AM_LOG_WHEN"
	// EnvAmLogStateCtx logs state ctxs. See [am.SemLogger.EnableStateCtx].
	// "1" | "" (default)
	EnvAmLogStateCtx = "AM_LOG_STATE_CTX"
	// EnvAmLogFile enables file logging (using machine ID as the name).
	// "1" | "" (default)
	EnvAmLogFile = "AM_LOG_FILE"

	healthcheckInterval = 30 * time.Second
)

type (
	S      = am.S
	A      = am.A
	Schema = am.Schema
)

// sync add

// Add1Sync is [AddSync] for a single state.
// TODO extract e from ctx
func Add1Sync(
	ctx context.Context, mach am.Api, state string, args ...am.A,
) bool {
	return EvAddSync(ctx, nil, mach, S{state}, args...)
}

// AddSync activates a state and waits until it becomes activate, or canceled.
// Supports queued rejections, expiration ctx and returns as [am.Canceled].
func AddSync(
	ctx context.Context, mach am.Api, states S, args ...am.A,
) bool {
	return EvAddSync(ctx, nil, mach, states, args...)
}

// EvAdd1Sync is [Add1Sync] with an [am.Event] trace.
func EvAdd1Sync(
	ctx context.Context, e *am.Event, mach am.Api, state string, args ...am.A,
) bool {
	return EvAddSync(ctx, e, mach, S{state}, args...)
}

// EvAddSync is [AddSync] with an [am.Event] trace.
func EvAddSync(
	ctx context.Context, e *am.Event, mach am.Api, states S, args ...am.A,
) bool {
	res := mach.EvAdd(e, states, am.OptArgs(args))
	// fmt.Printf("wait on %d\n", res)
	switch res {
	case am.Executed:
		return true
	case am.Canceled:
		return false
	default:
		// wait
		select {
		case <-ctx.Done():
			return false
		case <-mach.WhenQueue(res):
			if mach.Is(states) {
				return true
			}
			return false
		}
	}
}

// Add1Async is [AddAsync] for a single state.
func Add1Async(
	ctx context.Context, mach am.Api, waitState string,
	addState string, args ...am.A,
) bool {
	return EvAddAsync(ctx, nil, mach, waitState, S{addState}, am.OptArgs(args))
}

// async add

// AddAsync add initial states from an async op and waits for the final state
// to become active (can be a Multi state).
func AddAsync(
	ctx context.Context, mach am.Api, waitState string,
	addStates S, args ...am.A,
) bool {
	return EvAddAsync(ctx, nil, mach, waitState, addStates, am.OptArgs(args))
}

func EvAdd1Async(
	ctx context.Context, e *am.Event, mach am.Api, waitState string,
	addState string, args ...am.A,
) bool {
	return EvAddAsync(ctx, e, mach, waitState, S{addState}, am.OptArgs(args))
}

func EvAddAsync(
	ctx context.Context, e *am.Event, mach am.Api, waitState string,
	addStates S, args ...am.A,
) bool {
	ctxWhen, cancel := context.WithCancel(ctx)
	defer cancel()

	tickBefore := mach.Tick(waitState)
	ticks := am.NextActiveIn(tickBefore)
	when := mach.WhenTicks(waitState, ticks, ctxWhen)
	if mach.EvAdd(e, addStates, am.OptArgs(args)) == am.Canceled {
		return false
	}

	// wait
	select {
	case <-when:
		return true
	case <-ctx.Done():
		return false
	}
}

// sync remove

// Remove1Sync is [RemoveSync] for a single state.
func Remove1Sync(
	ctx context.Context, mach am.Api, state string, args ...am.A,
) bool {
	return EvRemoveSync(ctx, nil, mach, S{state}, args...)
}

// RemoveSync activates a state and waits until it becomes activate, or
// canceled. Supports queued rejections, expiration ctx and returns as
// [am.Canceled].
func RemoveSync(
	ctx context.Context, mach am.Api, states S, args ...am.A,
) bool {
	return EvRemoveSync(ctx, nil, mach, states, args...)
}

// EvRemove1Sync is [Remove1Sync] with an [am.Event] trace.
func EvRemove1Sync(
	ctx context.Context, e *am.Event, mach am.Api, state string, args ...am.A,
) bool {
	return EvRemoveSync(ctx, e, mach, S{state}, args...)
}

// EvRemoveSync is [RemoveSync] with an [am.Event] trace.
func EvRemoveSync(
	ctx context.Context, e *am.Event, mach am.Api, states S, args ...am.A,
) bool {
	res := mach.EvRemove(e, states, am.OptArgs(args))
	switch res {
	case am.Executed:
		return true
	case am.Canceled:
		return false
	default:
		// wait
		select {
		case <-ctx.Done():
			return false
		case <-mach.WhenQueue(res):
			if mach.Not(states) {
				return true
			}
			return true
		}
	}
}

// IsMulti returns true if a state is a multi state.
func IsMulti(mach am.Api, state string) bool {
	// TODO safeguard
	return mach.Schema()[state].Multi
}

// StatesToIndexes converts a list of state names to a list of state indexes,
// for the given machine. It returns -1 for unknown states.
// Deprecated, use [am.S.Index].
func StatesToIndexes(allStates am.S, states am.S) []int {
	indexes := make([]int, len(states))
	for i, state := range states {
		indexes[i] = slices.Index(allStates, state)
	}

	return indexes
}

// IndexesToStates converts a list of state indexes to a list of state names,
// for a given machine.
// Deprecated, use [am.S.FilterIndex].
func IndexesToStates(allStates am.S, indexes []int) am.S {
	states := make(am.S, len(indexes))
	for i, idx := range indexes {
		if idx == -1 || idx >= len(allStates) {
			states[i] = "unknown" + strconv.Itoa(i)
			continue
		}
		states[i] = allStates[idx]
	}

	return states
}

// MachDebug exports transition telemetry to an am-dbg instance listening at
// [amDbgAddr].
func MachDebug(
	mach am.Api, amDbgAddr string, logLvl am.LogLevel, stdout bool,
	semConfig *am.SemConfig,
) error {
	// expand the default addr to TCP port
	if amDbgAddr == "1" {
		amDbgAddr = dbg.DbgAddr
	}

	// no debug for CI
	if IsTestRunner() {
		return nil
	}

	err, done := semLogInit(mach.SemLogger(), amDbgAddr, logLvl, stdout,
		semConfig)
	if done {
		return err
	}

	err = dbg.TransitionsToDbg(mach, amDbgAddr)
	if err != nil {
		return err
	}

	if os.Getenv(EnvAmHealthcheck) != "" {
		Healthcheck(mach)
	}

	return nil
}

// MachDebugWs exports transition telemetry to an am-dbg instance
// listening on a WebSicjet at [amDbgAddr]. Useful for WASM.
func MachDebugWs(
	mach am.Api, amDbgAddr string, logLvl am.LogLevel, stdout bool,
	semConfig *am.SemConfig,
) error {
	// expand the default addr to HTTP port
	if amDbgAddr == "1" {
		amDbgAddr = dbg.DbgAddrWeb
	}

	// no debug for CI
	if IsTestRunner() {
		return nil
	}

	err, done := semLogInit(mach.SemLogger(), amDbgAddr, logLvl, stdout,
		semConfig)
	if done {
		return err
	}

	// tracer for telemetry
	err = dbg.TransitionsToDbg(mach, amDbgAddr, &dbg.Opts{
		WebSocket: true,
	})
	if err != nil {
		return err
	}

	if os.Getenv(EnvAmHealthcheck) != "" {
		Healthcheck(mach)
	}

	return nil
}

func semLogInit(
	semlog am.SemLogger, amDbgAddr string, logLvl am.LogLevel, stdout bool,
	semConfig *am.SemConfig,
) (error, bool) {
	if stdout {
		semlog.SetLevel(logLvl)
	} else {
		semlog.SetEmpty(logLvl)
	}

	if amDbgAddr == "" {
		return nil, true
	}

	// semantic logging
	if semConfig.Steps {
		semlog.EnableSteps(true)
	}
	if semConfig.Graph {
		semlog.EnableGraph(true)
	}
	if semConfig.Can {
		semlog.EnableCan(true)
	}
	if semConfig.Queued {
		semlog.EnableQueued(true)
	}
	if semConfig.StateCtx {
		semlog.EnableStateCtx(true)
	}
	if semConfig.Can {
		semlog.EnableCan(true)
	}
	if semConfig.When {
		semlog.EnableWhen(true)
	}
	if semConfig.Args {
		semlog.EnableArgs(true)
	}
	return nil, false
}

// SemConfigEnv returns a SemConfigEnv based on env vars, or the [forceFull]
// flag.
func SemConfigEnv(forceFull bool) *am.SemConfig {
	// TODO rename to SemConfigEnv

	// full override
	if os.Getenv(EnvAmLogFull) != "" || forceFull {
		return &am.SemConfig{
			Steps:    true,
			Graph:    true,
			Can:      true,
			Queued:   true,
			StateCtx: true,
			When:     true,
			Args:     true,
		}
	}

	// selective logging
	return &am.SemConfig{
		Steps:    os.Getenv(EnvAmLogSteps) != "",
		Graph:    os.Getenv(EnvAmLogGraph) != "",
		Can:      os.Getenv(EnvAmLogChecks) != "",
		Queued:   os.Getenv(EnvAmLogQueued) != "",
		StateCtx: os.Getenv(EnvAmLogStateCtx) != "",
		When:     os.Getenv(EnvAmLogWhen) != "",
		Args:     os.Getenv(EnvAmLogArgs) != "",
	}
}

// MachDebugEnv sets up a machine for debugging, based on env vars only:
// AM_DBG_ADDR, AM_LOG, AM_LOG_*, and AM_DEBUG. This function should be called
// right after the machine is created (to catch all the log entries).
func MachDebugEnv(mach am.Api) error {
	amDbgAddr := os.Getenv(dbg.EnvAmDbgAddr)
	logLvl := am.EnvLogLevel("")
	stdout := os.Getenv(EnvAmLogPrint) != ""

	if IsWasm() {
		return MachDebugWs(mach, amDbgAddr, logLvl, stdout, SemConfigEnv(false))
	}

	return MachDebug(mach, amDbgAddr, logLvl, stdout, SemConfigEnv(false))
}

// Healthcheck adds a state to a machine every 5 seconds, until the context is
// done. This makes sure all the logs are pushed to the telemetry server.
// TODO use machine scheduler (once available))
func Healthcheck(mach am.Api) {
	if !mach.Has1(ssam.BasicStates.Healthcheck) {
		return
	}

	go func() {
		for {
			// static delay
			if !Wait(mach.Context(), healthcheckInterval) {
				break
			}

			// ping
			mach.Add1(ssam.BasicStates.Healthcheck, nil)
		}
	}()
}

// TODO StableWhen(dur, states, ctx) - like When, but makes sure the state is
//  stable for the duration.

// NewReqAdd creates a new failsafe request to add states to a machine. See
// See MutRequest for more info and NewMutRequest for the defaults.
func NewReqAdd(mach am.Api, states am.S, args am.A) *MutRequest {
	return NewMutRequest(mach, am.MutationAdd, states, args)
}

// NewReqAdd1 creates a new failsafe request to add a single state to a machine.
// See MutRequest for more info and NewMutRequest for the defaults.
func NewReqAdd1(mach am.Api, state string, args am.A) *MutRequest {
	return NewReqAdd(mach, am.S{state}, args)
}

// NewReqRemove creates a new failsafe request to remove states from a machine.
// See MutRequest for more info and NewMutRequest for the defaults.
func NewReqRemove(mach am.Api, states am.S, args am.A) *MutRequest {
	return NewMutRequest(mach, am.MutationRemove, states, args)
}

// NewReqRemove1 creates a new failsafe request to remove a single state from a
// machine. See MutRequest for more info and NewMutRequest for the defaults.
func NewReqRemove1(mach am.Api, state string, args am.A) *MutRequest {
	return NewReqRemove(mach, am.S{state}, args)
}

// MutRequest is a failsafe request for a machine mutation. It supports retries,
// backoff, max duration, delay, and timeout policies. It will try to mutate
// the machine until the context is done, or the max duration is reached. Queued
// mutations are considered supported a success.
type MutRequest struct {
	Mach    am.Api
	MutType am.MutationType
	States  am.S
	Args    am.A
	Event   *am.Event

	// PolicyRetries is the max number of retries.
	PolicyRetries int
	// PolicyDelay is the delay before the first retry, then doubles.
	PolicyDelay time.Duration
	// PolicyBackoff is the max time to wait between retries.
	PolicyBackoff time.Duration
	// PolicyMaxDuration is the max time to wait for the mutation to be accepted.
	PolicyMaxDuration time.Duration
}

// NewMutRequest creates a new MutRequest with defaults - 10 retries, 100ms
// delay, 5s backoff, and 5s max duration.
func NewMutRequest(
	mach am.Api, mutType am.MutationType, states am.S, args am.A,
) *MutRequest {
	// TODO increase duration for AM_DEBUG

	return &MutRequest{
		Mach:    mach,
		MutType: mutType,
		States:  states,
		Args:    args,

		// defaults

		PolicyRetries:     10,
		PolicyDelay:       100 * time.Millisecond,
		PolicyBackoff:     5 * time.Second,
		PolicyMaxDuration: 5 * time.Second,
	}
}

func (r *MutRequest) Clone(
	mach am.Api, mutType am.MutationType, states am.S, args am.A,
) *MutRequest {
	return &MutRequest{
		Mach:    mach,
		MutType: mutType,
		States:  states,
		Args:    args,

		PolicyRetries:     r.PolicyRetries,
		PolicyBackoff:     r.PolicyBackoff,
		PolicyMaxDuration: r.PolicyMaxDuration,
		PolicyDelay:       r.PolicyDelay,
	}
}

func (r *MutRequest) Retries(retries int) *MutRequest {
	r.PolicyRetries = retries
	return r
}

func (r *MutRequest) Backoff(backoff time.Duration) *MutRequest {
	r.PolicyBackoff = backoff
	return r
}

func (r *MutRequest) MaxDuration(maxDuration time.Duration) *MutRequest {
	r.PolicyMaxDuration = maxDuration
	return r
}

func (r *MutRequest) Delay(delay time.Duration) *MutRequest {
	r.PolicyDelay = delay
	return r
}

// Run blocks and executes the request. Returns when the transition wasn't
// [am.Canceled], or until too many errors.
func (r *MutRequest) Run(ctx context.Context) (am.Result, error) {
	// policies
	retry := retrypolicy.NewBuilder[am.Result]().
		WithMaxDuration(r.PolicyMaxDuration).
		WithMaxRetries(r.PolicyRetries)

	if r.PolicyBackoff != 0 {
		retry = retry.WithBackoff(r.PolicyDelay, r.PolicyBackoff)
	} else {
		retry = retry.WithDelay(r.PolicyDelay)
	}

	res, err := failsafe.With[am.Result](retry.Build()).WithContext(ctx).
		Get(r.get)

	return res, err
}

func (r *MutRequest) get() (am.Result, error) {
	var res am.Result
	if r.MutType == am.MutationAdd {
		res = r.Mach.EvAdd(r.Event, r.States, r.Args)
	} else {
		res = r.Mach.EvRemove(r.Event, r.States, r.Args)
	}

	return res, ResultToErr(res)
}

// Wait waits for a duration, or until the context is done. Returns true if the
// duration has passed, or false if ctx is done.
func Wait(ctx context.Context, length time.Duration) bool {
	t := time.After(length)

	select {
	case <-ctx.Done():
		return false
	case <-t:
		return true
	}
}

// WaitCh is like [Wait], but returns a channel.
func WaitCh(ctx context.Context, length time.Duration) <-chan struct{} {
	return WhenFunc(func() {
		Wait(ctx, length)
	})
}

// Interval runs a function at a given interval, for a given duration, or until
// the context is done. Returns nil if the duration has passed, or err is ctx is
// done. The function should return false to stop the interval.
func Interval(
	ctx context.Context, length time.Duration, interval time.Duration,
	fn func() bool,
) error {
	end := time.Now().Add(length)
	t := time.NewTicker(interval)
	defer t.Stop()

	for {
		select {

		case <-ctx.Done():
			return ctx.Err()

		case <-t.C:
			if time.Now().After(end) {
				return nil
			}

			if !fn() {
				return nil
			}
		}
	}
}

// WaitForAll waits for a list of channels to close, or until the context is
// done, or until the timeout is reached. Returns nil if all channels are
// closed, or ErrTimeout, or ctx.Err().
//
// It's advised to check the state ctx after this call, as it usually means
// expiration and not a timeout.
func WaitForAll(
	ctx context.Context, timeout time.Duration, chans ...<-chan struct{},
) error {
	// TODO test
	// TODO support mach disposal via am.ErrDisposed

	// exit early
	if len(chans) == 0 {
		return nil
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}

	// timeout
	if IsDebug() {
		timeout = 100 * timeout
	}
	t := time.After(timeout)

	// wait on all chans
	for _, ch := range chans {
		select {
		case <-ctx.Done():
			// TODO check and log state ctx name
			return ctx.Err()
		case <-t:
			return am.ErrTimeout
		case <-ch:
			// pass
		}
	}

	return nil
}

// WaitForErrAll is like WaitForAll, but also waits on WhenErr of a passed
// machine. For state machines with error handling (like retry) it's recommended
// to use [WaitForAll] and measure ticks of [am.StateException] instead.
func WaitForErrAll(
	ctx context.Context, timeout time.Duration, mach am.Api,
	chans ...<-chan struct{},
) error {
	// TODO test

	// exit early
	if len(chans) == 0 {
		return nil
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}

	// timeout
	if IsDebug() {
		timeout = 100 * timeout
	}
	t := time.After(timeout)
	whenErr := mach.WhenErr(ctx)

	// wait on all chans
	for _, ch := range chans {
		select {
		case <-ctx.Done():
			// TODO check and log state ctx name
			return ctx.Err()
		case <-whenErr:
			return nofmt.Errorf("%s: %w", am.StateException, mach.Err())
		case <-t:
			return am.ErrTimeout
		case <-ch:
			// pass
		}
	}

	return nil
}

// WaitForErrStateAll

// TODO WaitForErrStateAny

// Activations return the number of state activations from the number of ticks
// passed.
func Activations(u uint64) int {
	return int((u + 1) / 2)
}

// ExecAndClose closes the chan when the function ends.
func ExecAndClose(fn func()) <-chan struct{} {
	ch := make(chan struct{})
	go func() {
		fn()
		close(ch)
	}()

	return ch
}

// EnableDebugging sets env vars for debugging tested machines with am-dbg on
// port 6831.
func EnableDebugging(stdout bool) {
	// skip for test runner
	if os.Getenv(am.EnvAmTestRunner) != "" {
		return
	}

	_ = os.Setenv(am.EnvAmDebug, "1")
	if stdout {
		_ = os.Setenv(EnvAmLogPrint, "1")
	}
	_ = os.Setenv(dbg.EnvAmDbgAddr, "1")
	_ = os.Setenv(EnvAmLogFull, "1")
	SetEnvLogLevel(am.LogOps)
	// _ = os.Setenv(EnvAmHealthcheck, "1")
}

// SetEnvLogLevel sets AM_LOG env var to the passed log level. It will affect
// all future state machines using MachDebugEnv.
func SetEnvLogLevel(level am.LogLevel) {
	_ = os.Setenv(am.EnvAmLog, strconv.Itoa(int(level)))
}

// Implements checks is statesChecked implement statesNeeded. It's an equivalent
// of Machine.Has(), but for slices of state names, and with better error msgs.
func Implements(statesChecked, statesNeeded am.S) error {
	// TODO v0.20 use S.Has
	for _, state := range statesNeeded {
		if !slices.Contains(statesChecked, state) {
			return errors.New("missing state: " + state)
		}
	}

	return nil
}

// LogArgs runs [ArgsToLogMap] on each [am.A] entry and returns a full log arg
// map. Useful for logging typed arguments.
func LogArgs(args am.A, maxLen int) map[string]string {
	ret := map[string]string{}
	for _, arg := range args {
		for k, v := range ArgsToLogMap(arg, maxLen) {
			ret[k] = v
		}
	}

	return ret
}

// LogArgsMapper is [LogArgs] implementing [am.LogArgsMapperFn], so it fits into
// [am.SemLogger]. Typed args only.
func LogArgsMapper(args am.A) map[string]string {
	return LogArgs(args, 0)
}

// ArgsToLogMap converts a typed arguments struct to a map of strings using
// `log` tags as keys, and their casted string values.
func ArgsToLogMap(args any, maxLen int) map[string]string {
	if maxLen == 0 {
		maxLen = max(4, am.LogArgsMaxLen)
	}
	skipMaxLen := false
	result := make(map[string]string)

	// ptr or value
	val := reflect.ValueOf(args)
	if val.Kind() == reflect.Pointer {
		val = val.Elem()
	}
	if !val.IsValid() || val.Kind() != reflect.Struct {
		return result
	}
	typ := val.Type()

	for i := 0; i < val.NumField(); i++ {
		field := val.Field(i)
		key := typ.Field(i).Tag.Get("log")
		if key == "" {
			continue
		}

		// check if the field is of a known type
		switch v := field.Interface().(type) {
		// strings
		case string:
			if v == "" {
				continue
			}
			result[key] = v
		case []string:
			// combine []string into a single comma-separated string
			if len(v) == 0 {
				continue
			}
			skipMaxLen = true
			txt := ""

			ii := 0
			for _, el := range v {
				// check nil ptr
				val := reflect.ValueOf(v)
				if val.Kind() == reflect.Pointer && val.IsNil() {
					continue
				}

				if txt != "" {
					txt += ", "
				}

				txt += `"` + utils.TruncateStr(el, maxLen/2) + `"`
				if ii >= maxLen/2 {
					txt += nofmt.Sprintf(" ... (%d more)", len(v)-ii)
					break
				}

				ii++
			}
			if txt == "" {
				continue
			}
			result[key] = txt

		case bool:
			// skip default
			if !v {
				continue
			}
			result[key] = nofmt.Sprintf("%v", v)
		case []bool:
			// combine []bool into a single comma-separated string
			if len(v) == 0 {
				continue
			}
			result[key] = nofmt.Sprintf("%v", v)
			// TODO fix highlighting issues in am-dbg
			result[key] = strings.Trim(result[key], "[]")

		// ints

		case int:
			// skip default
			if v == 0 {
				continue
			}
			result[key] = nofmt.Sprintf("%d", v)
		case uint:
			// skip default
			if v == 0 {
				continue
			}
			result[key] = nofmt.Sprintf("%d", v)
		case int64:
			// skip default
			if v == 0 {
				continue
			}
			result[key] = nofmt.Sprintf("%d", v)
		case uint64:
			// skip default
			if v == 0 {
				continue
			}
			result[key] = nofmt.Sprintf("%d", v)

		// int slices

		case []int:
			// combine []int into a single comma-separated string
			if len(v) == 0 {
				continue
			}
			result[key] = nofmt.Sprintf("%d", v)
			// TODO fix highlighting issues in am-dbg
			result[key] = strings.Trim(result[key], "[]")
		case []uint:
			// combine []int into a single comma-separated string
			if len(v) == 0 {
				continue
			}
			result[key] = nofmt.Sprintf("%d", v)
			// TODO fix highlighting issues in am-dbg
			result[key] = strings.Trim(result[key], "[]")
		case []int64:
			// combine []int into a single comma-separated string
			if len(v) == 0 {
				continue
			}
			result[key] = nofmt.Sprintf("%d", v)
			// TODO fix highlighting issues in am-dbg
			result[key] = strings.Trim(result[key], "[]")
		case []uint64:
			// combine []int into a single comma-separated string
			if len(v) == 0 {
				continue
			}
			result[key] = nofmt.Sprintf("%d", v)
			// TODO fix highlighting issues in am-dbg
			result[key] = strings.Trim(result[key], "[]")

			// duration
		case time.Duration:
			if v.Seconds() == 0 {
				continue
			}
			result[key] = v.String()

			// MutString() method
		case nofmt.Stringer:
			// check nil ptr
			val := reflect.ValueOf(v)
			if val.Kind() == reflect.Pointer && val.IsNil() {
				continue
			}

			// string
			txt := v.String()
			if txt == "" {
				continue
			}
			result[key] = txt

			// skip unknown types, besides []fmt.Stringer
		default:
			if field.Kind() != reflect.Slice {
				continue
			}

			valLen := field.Len()
			skipMaxLen = true
			txt := ""
			ii := 0

			for i := 0; i < valLen; i++ {
				el := field.Index(i).Interface()
				s, ok := el.(nofmt.Stringer)
				if ok && s.String() != "" {
					if txt != "" {
						txt += ", "
					}
					txt += `"` + utils.TruncateStr(s.String(), maxLen/2) + `"`
					if i >= maxLen/2 {
						txt += nofmt.Sprintf(" ... (%d more)", valLen-ii)
						break
					}
				}

				ii++
			}

			if txt == "" {
				continue
			}
			result[key] = txt
		}

		result[key] = strings.ReplaceAll(result[key], "\n", " ")
		if !skipMaxLen && len(result[key]) > maxLen {
			result[key] = utils.TruncateStr(result[key], maxLen)
		}
	}

	return result
}

type ArgsUnmarshallerFn func(args am.A) am.A

// ArgsUnmarshal deserializes JSON [args] into an instance of [def] under
// a "State.Arg" index. Useful for REPLs.
func ArgsUnmarshal[G am.ArgsApi](args am.A, def G) am.A {
	ret := am.A{}
	// for all registered types
	coll := map[string]string{}
	// find all prefix matches for state, eg "State.Arg"
	for key, val := range args {
		arg, ok := strings.CutPrefix(key, def.ArgsState()+".")
		if !ok {
			continue
		}
		valS, ok := val.(string)
		if !ok {
			continue
		}
		coll[arg] = valS
	}

	// decode string-json-byte-struct
	clone := def
	valB, err := json.Marshal(coll)
	if err != nil {
		return ret
	}
	err = json.Unmarshal(valB, &clone)
	if err != nil {
		return ret
	}

	// proper form
	ret[am.ArgIndex(def)] = &clone

	return ret
}

// ArgsNames collect a flat list of names from a slice of typesafe arguments.
// Uses JSON encoding, useful for REPLs.
func ArgsNames(args []am.ArgsApi) ([]string, error) {
	var ret []string
	for _, arg := range args {
		// TODO optimize: custom func, json optional
		argB, err := json.Marshal(arg)
		if err != nil {
			return nil, err
		}
		names := map[string]any{}
		if err := json.Unmarshal(argB, &names); err != nil {
			return nil, err
		}

		// all arg names for this state
		for name := range names {
			// TODO better encoding
			ret = append(ret, arg.ArgsState()+"."+name)
		}
	}

	return ret, nil
}

// NewArgsUnmarshaller creates a new unmarshalling function for the
// provided argument
// [defs].
func NewArgsUnmarshaller(defs []am.ArgsApi) ArgsUnmarshallerFn {
	return func(args am.A) am.A {
		merge := make([]am.A, len(defs))
		for i, def := range defs {
			merge[i] = ArgsUnmarshal(args, def)
		}

		// return combined args
		return am.PassMerge(merge...)
	}
}

// IsDebug returns true if the process is in a "simple debug mode" via AM_DEBUG.
func IsDebug() bool {
	return os.Getenv(am.EnvAmDebug) != "" && !IsTestRunner()
}

// IsWasm is true for browser WASM.
func IsWasm() bool {
	return runtime.GOARCH == "wasm" && runtime.GOOS == "js"
}

// IsWasi is true for WASI envs.
func IsWasi() bool {
	return runtime.GOARCH == "wasm" &&
		(runtime.GOOS == "wasip1" || runtime.GOOS == "wasip2")
}

// IsTelemetry returns true if the process is in telemetry debug mode.
func IsTelemetry() bool {
	return os.Getenv(dbg.EnvAmDbgAddr) != "" && !IsTestRunner()
}

func IsTestRunner() bool {
	return os.Getenv(EnvAmTestRunner) != ""
}

// GroupWhen1 will create wait channels for the same state in a group of
// machines, or return a [am.ErrStateMissing].
func GroupWhen1(
	machs []am.Api, state string, ctx context.Context,
) ([]<-chan struct{}, error) {
	// validate states
	for _, mach := range machs {
		if !mach.Has1(state) {
			return nil, nofmt.Errorf(
				"%w: %s in machine %s", am.ErrStateMissing, state, mach.Id(),
			)
		}
	}

	// create chans
	var chans []<-chan struct{}
	for _, mach := range machs {
		chans = append(chans, mach.When1(state, ctx))
	}

	return chans, nil
}

// TODO func WhenAny1(mach am.Api, states am.S, ctx context.Context)
//  []<-chan struct{}

// RemoveMulti creates a final handler which removes a multi state from a
// machine. Useful to avoid FooState-Remove1-Foo repetition.
func RemoveMulti(mach am.Api, state string) am.HandlerFinal {
	return func(_ *am.Event) {
		mach.Remove1(state, nil)
	}
}

// GetTransitionStates will extract added, removed, and touched states from
// transition's clock values and steps. Requires a state names index.
// Collecting touched states requires transition steps.
//
// See also [am.Transition.TimeIndexDiff] and
// [am.Transition.TimeIndexTouched].
func GetTransitionStates(
	tx *am.Transition, index am.S,
) (added am.S, removed am.S, touched am.S) {
	before := tx.TimeBefore
	after := tx.TimeAfter

	is := func(time am.Time, i int) bool {
		return time != nil && am.IsActiveTick(time.Tick(i))
	}

	for i, name := range index {
		if is(before, i) && !is(after, i) {
			removed = append(removed, name)
		} else if !is(before, i) && is(after, i) {
			added = append(added, name)
		} else if before != nil && before.Tick(i) != after.Tick(i) {
			// treat multi states as added
			added = append(added, name)
		}
	}

	// touched
	touched = am.S{}
	for _, step := range tx.Steps {
		if s := step.GetFromState(index); s != "" {
			touched = append(touched, s)
		}
		if s := step.GetToState(index); s != "" {
			touched = append(touched, s)
		}
	}

	return added, removed, utils.SlicesUniq(touched)
}

// Batch batches items added via [Batch.Add] and flushes them using
// [Batch.Flush] after [Batch.Window] elapses or [Batch.MaxSize] is reached.
// Add is safe for concurrent use, but the config fields must be set before the
// first Add. Flush must not block: it's called from a background goroutine, or
// from Add once MaxSize is reached.
type Batch[T any] struct {
	// Window is the time to collect items before flushing them.
	Window time.Duration
	// MaxSize flushes the batch early once it reaches this size. 0 disables it.
	MaxSize int
	// Flush receives a non-empty batch of items.
	Flush func(items []T)

	mx        sync.Mutex
	items     []T
	scheduled bool
}

// Add appends an item to the batch and schedules a flush.
func (b *Batch[T]) Add(item T) {
	b.mx.Lock()
	b.items = append(b.items, item)

	// flush early on a full batch
	if b.MaxSize > 0 && len(b.items) >= b.MaxSize {
		items := b.items
		b.items = nil
		b.mx.Unlock()
		b.Flush(items)
		return
	}

	if b.scheduled {
		b.mx.Unlock()
		return
	}
	b.scheduled = true
	b.mx.Unlock()

	go func() {
		time.Sleep(b.Window)

		b.mx.Lock()
		items := b.items
		b.items = nil
		b.scheduled = false
		b.mx.Unlock()

		if len(items) > 0 {
			b.Flush(items)
		}
	}()
}

func ResultToErr(result am.Result) error {
	switch result {
	case am.Canceled:
		return am.ErrCanceled
	// case am.Queued:
	// 	return am.ErrQueued
	default:
		return nil
	}
}

// Pool creates a highly configurable pond pool. Use SubmitErr or Submit on the
// result.
func Pool(ctx context.Context, limit int) pond.Pool {
	return pond.NewPool(limit, pond.WithContext(ctx))
}

// CloseSafe closes a channel if it is not already closed.
func CloseSafe[T any](ch chan T) {
	select {
	case <-ch:
	default:
		close(ch)
	}
}

// ///// ///// /////

// ///// MACH GROUP

// ///// ///// /////

type MachGroup []am.Api

// Filter returns machines from the group passing [MachGroupFilter.Matches],
// honoring StartIdx and Limit.
func (g MachGroup) Filter(f *MachGroupFilter) MachGroup {
	ret := make(MachGroup, 0, len(g))
	for i, mach := range g {
		if f.StartIdx > 0 && i < f.StartIdx {
			continue
		}
		if f.Limit > 0 && len(ret) >= f.Limit {
			break
		}
		if f.Matches(mach) {
			ret = append(ret, mach)
		}
	}

	return ret
}

// ///// ///// /////

// ///// CONDITIONS

// ///// ///// /////

// Cond is a set of state conditions, which when all met make the condition
// true.
type Cond struct {
	// Only if all these states are active.
	Is S
	// Only if any of these groups of states are active.
	Any []S
	// Only if any of these states is active.
	Any1 S
	// Only if none of these states are active.
	Not S
	// Only if all these state name regexps match at least one active state.
	IsMatch S
	// Only if any of these state name regexps matches an active state.
	AnyMatch S
	// Only if none of these state name regexps match an active state.
	NotMatch S
	// Only if the clock is equal or higher then.
	Clock am.Clock

	// Only if all these clock queries match.
	Query []func(clock am.Clock) bool
	// Only if any of these clock queries matches.
	AnyQuery []func(clock am.Clock) bool
	// Only if none of these clock queries match.
	NotQuery []func(clock am.Clock) bool
}

func (c Cond) String() string {
	return nofmt.Sprintf(
		"is: %s, any: %s, not: %s, isMatch: %s, anyMatch: %s, notMatch: %s, "+
			"clock: %v, queries: %d/%d/%d",
		c.Is, c.Any1, c.Not, c.IsMatch, c.AnyMatch, c.NotMatch, c.Clock,
		len(c.Query), len(c.AnyQuery), len(c.NotQuery))
}

// Check compares the specified conditions against the passed machine. When mach
// is nil, Check returns false.
func (c Cond) Check(mach am.Api) bool {
	if mach == nil {
		return false
	}

	if !mach.Is(c.Is) {
		return false
	}
	if mach.Any1(c.Not...) {
		return false
	}
	if len(c.Any1) > 0 && !mach.Any1(c.Any1...) {
		return false
	}
	if len(c.Any) > 0 && !mach.Any(c.Any...) {
		return false
	}

	// state name regexps
	if len(c.IsMatch)+len(c.AnyMatch)+len(c.NotMatch) > 0 {
		active := mach.ActiveStates(nil)

		// all patterns must match
		for _, pattern := range c.IsMatch {
			if !matchStates(active, S{pattern}) {
				return false
			}
		}
		// any pattern must match
		if len(c.AnyMatch) > 0 && !matchStates(active, c.AnyMatch) {
			return false
		}
		// no pattern can match
		if matchStates(active, c.NotMatch) {
			return false
		}
	}

	// clock queries
	if len(c.Query)+len(c.AnyQuery)+len(c.NotQuery) > 0 {
		clock := mach.Clock(nil)

		for _, query := range c.Query {
			if query != nil && !query(clock) {
				return false
			}
		}
		if len(c.AnyQuery) > 0 {
			matched := false
			for _, query := range c.AnyQuery {
				if query != nil && query(clock) {
					matched = true
					break
				}
			}
			if !matched {
				return false
			}
		}
		for _, query := range c.NotQuery {
			if query != nil && query(clock) {
				return false
			}
		}
	}

	if !mach.WasClock(c.Clock) {
		return false
	}

	return true
}

// matchStates reports whether any of the states matches any of the regexps.
// Invalid regexps don't match.
func matchStates(states S, patterns S) bool {
	for _, state := range states {
		for _, pattern := range patterns {
			if ok, err := regexp.MatchString(pattern, state); err == nil && ok {
				return true
			}
		}
	}

	return false
}

// IsEmpty returns false if no condition is defined.
func (c Cond) IsEmpty() bool {
	return c.Is == nil && c.Any1 == nil && c.Not == nil && c.Clock == nil &&
		len(c.Any) == 0 &&
		len(c.IsMatch) == 0 && len(c.AnyMatch) == 0 && len(c.NotMatch) == 0 &&
		len(c.Query) == 0 && len(c.AnyQuery) == 0 && len(c.NotQuery) == 0
}

// MachGroupFilter filters a group of machines by ID, hierarchy, machine time,
// and states. The zero value matches all machines. Pagination is applied by
// [MachGroup.Filter].
type MachGroupFilter struct {
	// ID and hierarchy

	IdExact  string
	IdSubstr string
	IdRegexp *regexp.Regexp
	IdPrefix string
	IdSuffix string
	Parent   string

	// mtime

	MtimeMin    uint64
	MtimeMax    uint64
	MtimeStates am.S

	// states

	StatesActive   am.S
	StatesInactive am.S

	// TODO conditions which have to match
	Conds []Cond
	// TODO conditions which cant match
	CondsNot []Cond

	// pagination

	Limit    int
	StartIdx int
}

// Matches reports whether mach passes all filters. Pagination is not applied.
// For machines exposing RemoteId (eg rpc.NetworkMachine), the remote ID is
// matched instead of the local one.
func (f *MachGroupFilter) Matches(mach am.Api) bool {
	if mach == nil {
		return false
	}

	// ID
	id := mach.Id()

	if f.IdExact != "" && id != f.IdExact {
		return false
	}
	if f.IdRegexp != nil && !f.IdRegexp.MatchString(id) {
		return false
	}
	if f.IdSubstr != "" && !strings.Contains(id, f.IdSubstr) {
		return false
	}
	if f.IdPrefix != "" && !strings.HasPrefix(id, f.IdPrefix) {
		return false
	}
	if f.IdSuffix != "" && !strings.HasSuffix(id, f.IdSuffix) {
		return false
	}

	// hierarchy
	if f.Parent != "" && mach.ParentId() != f.Parent {
		return false
	}

	// mtime
	mtime := mach.Time(f.MtimeStates).Sum(nil)
	if f.MtimeMin > 0 && f.MtimeMin > mtime {
		return false
	}
	if f.MtimeMax > 0 && f.MtimeMax < mtime {
		return false
	}

	// states
	names := mach.StateNames()
	if len(f.StatesActive) > 0 {
		// missing states
		if Implements(names, f.StatesActive) != nil {
			return false
		}
		if !mach.Is(f.StatesActive) {
			return false
		}
	}
	if len(f.StatesInactive) > 0 {
		// missing states
		if Implements(names, f.StatesInactive) != nil {
			return false
		}
		if !mach.Not(f.StatesInactive) {
			return false
		}
	}

	return true
}

// ///// ///// /////

// ///// STATE LOOP

// ///// ///// /////

// StateLoop is for a single state and it's context states. See [NewStateLoop].
type StateLoop struct {
	ResetInterval time.Duration
	// Threshold is the max number of ticks (for both the loop state and context
	// states) withing the interval window.
	Threshold int

	// mutable

	// last seen machine time
	lastMTime atomic.Uint64
	lastHTime atomic.Int64
	ended     atomic.Bool

	// read-only

	loopState string
	ctxStates am.S
	mach      am.Api
	check     func() bool
	// machine time of [ctxStates] when started
	startMTime uint64
	// Start Human Time
	startHTime time.Time
}

func (l *StateLoop) String() string {
	ok := "ok"
	if l.ended.Load() {
		ok = "ended"
	}

	return nofmt.Sprintf("StateLoop: %s for %s/%s", ok, l.mach.Id(), l.loopState)
}

// Break breaks the loop.
func (l *StateLoop) Break() {
	l.ended.Store(true)
	l.mach.Log(l.String())
}

// Sum returns a sum of state time from all context states.
func (l *StateLoop) Sum() uint64 {
	return l.mach.Time(l.ctxStates).Sum(nil)
}

// Ok returns true if the loop should continue.
func (l *StateLoop) Ok(ctx context.Context) bool {
	if l.ended.Load() {
		return false
	} else if ctx != nil && ctx.Err() != nil {
		l.mach.Log("loop: arg ctx expired for %s/%s", l.mach.Id(), l.loopState)
		l.ended.Store(true)

		return false

	} else if l.mach.Not1(l.loopState) {
		err := nofmt.Errorf("loop: state ctx expired for %s/%s", l.mach.Id(),
			l.loopState)
		l.mach.AddErr(err, nil)
		l.ended.Store(true)

		return false
	}

	// stop on a function check
	if l.check != nil && !l.check() {
		l.ended.Store(true)

		return false
	}

	// reset counters on a new interval window
	sum := l.mach.Time(l.ctxStates).Sum(nil)
	lastH := l.lastHTime.Load()
	if lastH == 0 || time.Since(time.Unix(0, lastH)) > l.ResetInterval {
		l.lastHTime.Store(time.Now().UnixNano())
		l.lastMTime.Store(sum)

		return true

		// check the current interval window
	} else if int(sum) > l.Threshold {
		err := nofmt.Errorf("loop: threshold exceeded for %s/%s", l.mach.Id(),
			l.loopState)
		l.mach.AddErr(err, nil)
		l.ended.Store(true)

		return false
	}

	l.lastMTime.Store(sum)

	return true
}

// Ended returns the ended flag, but does not any context. Useful for
// negotiation handles which don't have state context yet.
func (l *StateLoop) Ended() bool {
	return l.ended.Load()
}

// NewStateLoop helper creates a state loop guard bound to a specific state
// (eg Heartbeat), preventing infinite loops. It monitors context, off states,
// ticks of related "context states", and an optional check function. We can
// adjust [StateLoop.Threshold] and [StateLoop.ResetInterval].
// Not thread safe ATM.
func NewStateLoop(
	mach *am.Machine, loopState string, optCheck func() bool,
) *StateLoop {
	schema := mach.Schema()
	if !mach.Has1(loopState) {
		l := &StateLoop{}
		l.ended.Store(true)
		return l
	}

	// collect related states
	ctxStates := S{loopState}

	// collect dependencies of the loopState
	ctxStates = append(ctxStates, schema[loopState].Require...)

	// collect states adding the loop state TODO auto states from the tx?
	resolver := mach.Resolver()
	inbound, _ := resolver.InboundRelationsOf(loopState)
	for _, name := range inbound {
		rels, _ := resolver.RelationsBetween(name, loopState)
		if len(rels) > 0 {
			ctxStates = append(ctxStates, name)
		}
	}

	l := &StateLoop{
		ResetInterval: time.Second,
		Threshold:     500,

		loopState:  loopState,
		mach:       mach,
		ctxStates:  ctxStates,
		startHTime: time.Now(),
		startMTime: mach.Time(ctxStates).Sum(nil),
		check:      optCheck,
	}
	mach.Log(l.String())

	return l
}

// ///// ///// /////

// ///// LOGGING

// ///// ///// /////

// SlogToMachLogOpts complements SlogToMachLog.
var SlogToMachLogOpts = &slog.HandlerOptions{
	ReplaceAttr: func(groups []string, a slog.Attr) slog.Attr {
		// omit these
		if a.Key == slog.TimeKey || a.Key == slog.LevelKey {
			return slog.Attr{}
		}
		return a
	},
}

// SlogToMachLog allows to use the machine logger as a slog sink.
//
//	a.loggerMach = slog.New(slog.NewTextHandler(
//		amhelp.SlogToMachLog{Mach: mach}, amhelp.SlogToMachLogOpts))
type SlogToMachLog struct {
	Mach am.Api
}

func (l SlogToMachLog) Write(p []byte) (n int, err error) {
	s, _ := strings.CutPrefix(string(p), "msg=")
	l.Mach.Log(s)
	return len(p), nil
}

// MachToSlog exposes machine logger as [slog.Logger].
func MachToSlog(mach am.Api) *slog.Logger {
	return slog.New(slog.NewTextHandler(
		SlogToMachLog{Mach: mach}, SlogToMachLogOpts,
	))
}

type IoWriterToMachLog struct {
	Mach   am.Api
	Prefix string
}

func NewIoWriterToMachLog(mach am.Api, prefix string) *IoWriterToMachLog {
	return &IoWriterToMachLog{Mach: mach, Prefix: prefix}
}

func (l IoWriterToMachLog) Write(p []byte) (n int, err error) {
	l.Mach.Log(l.Prefix + string(p))
	return len(p), nil
}

// ///// ///// /////

// ///// STATE UTILS

// ///// ///// /////

// TagSetValue returns a copy of tags with key set to value. The input slice is
// not modified.
func TagSetValue(tags []string, key string, value string) ([]string, bool) {
	ret := slices.Clone(tags)
	prefix := key + ":"
	newTag := prefix + value
	for i, tag := range ret {
		if tag == key || strings.HasPrefix(tag, prefix) {
			if tag == newTag {
				return ret, false
			}
			ret[i] = newTag
			return ret, true
		}
	}
	return append(ret, newTag), true
}

// TagSetOnMach sets a "key:value" tag on mach, replacing any previous value of
// the key. Returns true if the tags changed.
func TagSetOnMach(mach am.Api, key string, value string) bool {
	tags, changed := TagSetValue(mach.Tags(), key, value)
	if changed {
		mach.SetTags(tags)
	}

	return changed
}

// TagValue returns the value part from a text tag "key:value" or empty string.
func TagValue(tags []string, key string) string {
	// TODO move to a dedicated Schema struct
	for _, t := range tags {
		// no value
		if t == key {
			return key
		}

		// check value
		p := key + ":"
		if !strings.HasPrefix(t, p) {
			continue
		}

		val, _ := strings.CutPrefix(t, p)
		return val
	}

	return ""
}

// TagValueInt is like TagValue, but returns a formatted int.
func TagValueInt(tags []string, key string) int {
	v := TagValue(tags, key)
	if v == "" {
		return -1
	}
	i, _ := strconv.Atoi(v)
	return i
}

// CountRelations will count all referenced states in all relations of the
// given state.
func CountRelations(state *am.State) int {
	// TODO move to a dedicated Schema struct
	return len(state.Remove) + len(state.Add) + len(state.Require) +
		len(state.After)
}

// NewMirror creates a submachine which mirrors the given source machine. If
// [flat] is true, only mutations changing the state will be propagated, along
// with the currently active states.
//
// At this point, the handlers' struct needs to be defined manually with fields
// of type `am.HandlerFinal`.
//
// [id] is optional.
func NewMirror(
	id string, flat bool, source *am.Machine, handlers any, states am.S,
) (*am.Machine, error) {
	// TODO create handlers
	// TODO dont create a new machine, add to an existing one

	v := reflect.ValueOf(handlers)
	if v.Kind() != reflect.Pointer || v.Elem().Kind() != reflect.Struct {
		return nil, errors.New("BindHandlers expects a pointer to a struct")
	}
	vElem := v.Elem()

	// detect methods
	var methodNames []string
	methodNames, err := ListHandlers(handlers, states)
	if err != nil {
		return nil, nofmt.Errorf("listing handlers: %w", err)
	}

	// TODO support am.Api
	if id == "" {
		id = "mirror-" + source.Id()
	}
	sourceSchema := source.Schema()
	names := am.S{am.StateException}
	schema := am.Schema{}
	for _, name := range states {
		schema[name] = am.State{
			Multi: sourceSchema[name].Multi,
		}
		names = append(names, name)
	}
	mirror := am.New(source.Context(), schema, &am.Opts{
		Id:     id,
		Parent: source,
	})

	// set up pipes TODO loop over handlers
	for _, method := range methodNames {
		var state string
		var isAdd bool
		field := vElem.FieldByName(method)

		// check handler method
		if strings.HasSuffix(method, am.SuffixState) {
			state = method[:len(method)-len(am.SuffixState)]
			isAdd = true
		} else if strings.HasSuffix(method, am.SuffixEnd) {
			state = method[:len(method)-len(am.SuffixEnd)]
		} else {
			return nil, nofmt.Errorf("unsupported handler %s for %s", method, id)
		}

		// pipe
		var p am.HandlerFinal
		if flat {
			// sync active for flats
			if source.Is1(state) {
				mirror.Add1(state, nil)
			}
			if isAdd {
				p = ampipe.AddFlat(source, mirror, state, "")
			} else {
				p = ampipe.RemoveFlat(source, mirror, state, "")
			}

		} else {
			if isAdd {
				p = ampipe.Add(source, mirror, state, "")
			} else {
				p = ampipe.Remove(source, mirror, state, "")
			}
		}

		field.Set(reflect.ValueOf(p))
	}

	// bind pipe handlers
	if _, err := source.HandlersBind(handlers); err != nil {
		return nil, err
	}

	return mirror, nil
}

// ListHandlers returns a list of handler method names from a handler struct,
// limited to [states].
func ListHandlers(handlers any, states S) ([]string, error) {
	var methodNames []string
	var errs []error

	check := func(method string) {
		s1, s2 := am.IsHandler(states, method)
		if s1 != "" && !slices.Contains(states, s1) {
			errs = append(errs, nofmt.Errorf(
				"%w: %s from handler %s", am.ErrStateMissing, s1, method,
			))
		}
		if s2 != "" && !slices.Contains(states, s2) {
			errs = append(errs, nofmt.Errorf(
				"%w: %s from handler %s", am.ErrStateMissing, s2, method,
			))
		}

		if s1 != "" || method == am.StateAny+am.SuffixEnter ||
			method == am.StateAny+am.SuffixState {

			methodNames = append(methodNames, method)
			// TODO verify method signatures early (returns and params)
		}
	}

	// methods
	t := reflect.TypeOf(handlers)
	for i := 0; i < t.NumMethod(); i++ {
		method := t.Method(i).Name
		check(method)
	}

	// fields
	val := reflect.ValueOf(handlers).Elem()
	typ := val.Type()
	for i := 0; i < val.NumField(); i++ {
		kind := typ.Field(i).Type.Kind()
		if kind != reflect.Func {
			continue
		}
		method := typ.Field(i).Name
		check(method)
	}

	return methodNames, errors.Join(errs...)
}

// CopySchema copies states from the source to target schema, from the passed
// list of states. Returns a list of copied states, and an error. CopySchema
// verifies states.
func CopySchema(source am.Schema, target *am.Machine, states am.S) error {
	// TODO group as amhelp.Schema

	if len(states) == 0 {
		return nil
	}

	newSchema := target.Schema()
	for _, name := range states {
		if _, ok := source[name]; !ok {
			return nofmt.Errorf("%w: state %s in source schema",
				am.ErrStateMissing, name)
		}

		newSchema[name] = source[name]
	}
	newStates := utils.SlicesUniq(slices.Concat(target.StateNames(), states))

	return target.SetSchema(newSchema, newStates)
}

// SchemaHash computes an MD5 hash of the passed schema. The order of states
// is not important.
func SchemaHash(schema am.Schema) string {
	// TODO group as amhelp.Schema

	ret := ""
	if schema == nil {
		return ""
	}

	keys := slices.Collect(maps.Keys(schema))
	sort.Strings(keys)

	for _, k := range keys {
		ret += k + ":"

		// properties
		if schema[k].Auto {
			ret += "a,"
		}
		if schema[k].Multi {
			ret += "m,"
		}

		// relations
		after := slices.Clone(schema[k].After)
		sort.Strings(after)
		for _, r := range after {
			ret += r + ","
		}
		ret += ";"

		remove := slices.Clone(schema[k].Remove)
		sort.Strings(remove)
		for _, r := range remove {
			ret += r + ","
		}
		ret += ";"

		add := slices.Clone(schema[k].Add)
		sort.Strings(add)
		for _, r := range add {
			ret += r + ","
		}
		ret += ";"

		require := slices.Clone(schema[k].Require)
		sort.Strings(require)
		for _, r := range require {
			ret += r + ","
		}
		ret += ";"
	}

	return am.Hash(ret, 6)
}

// TODO MachHash(...)

// EvalGetter is a syntax sugar for creating getters via Eval functions. Like
// any eval, it can end with ErrEvalTimeout. Getting values via channels passed
// to mutations is recommended and allows for a custom timeout.
func EvalGetter[T any](
	ctx context.Context, source string, maxTries int, mach *am.Machine,
	eval func() (T, error),
) (T, error) {
	//

	var ret T
	var retErr error
	evalOuter := func() {
		// getter err
		ret, retErr = eval()
	}

	// try at least once
	for range min(maxTries, 1) {
		if !mach.Eval("Get/"+source, evalOuter, ctx) {
			// eval err
			retErr = nofmt.Errorf("%w: EvalGet/%s", am.ErrEvalTimeout, source)
		} else {
			break
		}
	}

	return ret, retErr
}

func EvalSetter(
	ctx context.Context, source string, maxTries int, mach *am.Machine,
	eval func() error,
) error {
	//

	var retErr error
	evalOuter := func() {
		// setter err
		retErr = eval()
	}

	// try at least once
	for range min(maxTries, 1) {
		if !mach.Eval("Set/"+source, evalOuter, ctx) {
			// eval err
			retErr = nofmt.Errorf("%w: EvalSet/%s", am.ErrEvalTimeout, source)
		} else {
			break
		}
	}

	return retErr
}

// TODO ChanGetter

// TODO SchemaFull

// ///// ///// /////

// ///// CAN

// ///// ///// /////

// CantAdd will confirm that the mutation is impossible. Blocks.
func CantAdd(mach am.Api, states am.S, args am.A) bool {
	// TODO optimize: poll atomics instead of alloc chans (bench first)
	args2 := &am.ACheck{
		CheckDone: make(chan struct{}),
	}
	mach.CanAdd(states, am.PassMerge(args, am.Pass(args2)))
	<-args2.CheckDone

	return !args2.Canceled
}

// CantAdd1 is a single-state version of [CantAdd].
func CantAdd1(mach am.Api, state string, args am.A) bool {
	return mach.CanAdd(am.S{state}, args) == am.Canceled
}

// CantRemove will confirm that the mutation is impossible. Blocks.
func CantRemove(mach am.Api, states am.S, args am.A) bool {
	args2 := &am.ACheck{
		CheckDone: make(chan struct{}),
	}
	mach.CanRemove(states, am.PassMerge(args, am.Pass(args2)))
	<-args2.CheckDone

	return args2.Canceled
}

// CantRemove1 is a single-state version of [CantRemove].
func CantRemove1(mach am.Api, state string, args am.A) bool {
	return mach.CanRemove(am.S{state}, args) == am.Canceled
}

// AskAdd will first check if a mutation isn't impossible and only then try
// to mutate the state machine. Causes the negotiation phase to execute twice.
// AskAdd BLOCKS. Useful to avoid canceled transitions.
//
// See also [am.Machine.CanAdd] and [CantAdd].
func AskAdd(mach am.Api, states am.S, args am.A) am.Result {
	return AskEvAdd(nil, mach, states, args)
}

// AskEvAdd is a traced version of [AskAdd].
func AskEvAdd(e *am.Event, mach am.Api, states am.S, args am.A) am.Result {
	// only if not impossible
	if !CantAdd(mach, states, args) {
		return mach.EvAdd(e, states, args)
	}

	return am.Canceled
}

// AskAdd1 is a single-state version of [AskAdd].
func AskAdd1(mach am.Api, state string, args am.A) am.Result {
	return AskAdd(mach, S{state}, args)
}

// AskEvAdd1 is a traced version of [AskAdd] for a single state.
func AskEvAdd1(e *am.Event, mach am.Api, state string, args am.A) am.Result {
	return AskEvAdd(e, mach, S{state}, args)
}

// AskRemove will first check if a mutation isn't impossible and only then try
// to mutate the state machine. Causes the negotiation phase to execute twice.
// AskRemove BLOCKS. Useful to avoid canceled transitions.
//
// See also [am.Machine.CanRemove] and [CantRemove].
func AskRemove(mach am.Api, states am.S, args am.A) am.Result {
	return AskEvRemove(nil, mach, states, args)
}

// AskEvRemove is a traced version of [AskRemove].
func AskEvRemove(e *am.Event, mach am.Api, states am.S, args am.A) am.Result {
	// only if not impossible
	if !CantRemove(mach, states, args) {
		return mach.EvRemove(e, states, args)
	}

	return am.Canceled
}

// AskRemove1 is a single-state version of [AskRemove].
func AskRemove1(mach am.Api, state string, args am.A) am.Result {
	return AskRemove(mach, S{state}, args)
}

// AskEvRemove1 is a traced version of [AskRemove] for a single state.
func AskEvRemove1(e *am.Event, mach am.Api, state string, args am.A) am.Result {
	return AskEvRemove(e, mach, S{state}, args)
}

// Promise is a streamlined version of [am.NextMut].
type Promise struct {
	Mach am.Api

	called atomic.Bool
	mut    func() am.Result
}

// Now calls only once.
func (p *Promise) Now() am.Result {
	if !p.called.CompareAndSwap(false, true) {
		return am.Canceled
	}
	return p.mut()
}

// Again always calls.
func (p *Promise) Again() am.Result {
	return p.mut()
}

// Called returns true for when the promise has been called.
func (p *Promise) Called() bool {
	return p.called.Load()
}

// PromiseAdd returns a closure that executes [am.Machine.Add].
func PromiseAdd(mach am.Api, states am.S, args am.A) *Promise {
	return &Promise{
		Mach: mach,
		mut: func() am.Result {
			return mach.Add(states, args)
		},
	}
}

// PromiseEvAdd returns a closure that executes [am.Machine.EvAdd].
func PromiseEvAdd(e *am.Event, mach am.Api, states am.S, args am.A) *Promise {
	return &Promise{
		Mach: mach,
		mut: func() am.Result {
			return mach.EvAdd(e, states, args)
		},
	}
}

// PromiseAdd1 returns a closure that executes [am.Machine.Add1].
func PromiseAdd1(mach am.Api, state string, args am.A) *Promise {
	return &Promise{
		Mach: mach,
		mut: func() am.Result {
			return mach.Add1(state, args)
		},
	}
}

// PromiseEvAdd1 returns a closure that executes [am.Machine.EvAdd1].
func PromiseEvAdd1(e *am.Event, mach am.Api, state string, args am.A) *Promise {
	return &Promise{
		Mach: mach,
		mut: func() am.Result {
			return mach.EvAdd1(e, state, args)
		},
	}
}

// PromiseRemove returns a closure that executes [am.Machine.Remove].
func PromiseRemove(mach am.Api, states am.S, args am.A) *Promise {
	return &Promise{
		Mach: mach,
		mut: func() am.Result {
			return mach.Remove(states, args)
		},
	}
}

// PromiseEvRemove returns a closure that executes [am.Machine.EvRemove].
func PromiseEvRemove(
	e *am.Event, mach am.Api, states am.S, args am.A,
) *Promise {
	return &Promise{
		Mach: mach,
		mut: func() am.Result {
			return mach.EvRemove(e, states, args)
		},
	}
}

// PromiseRemove1 returns a closure that executes [am.Machine.Remove1].
func PromiseRemove1(mach am.Api, state string, args am.A) *Promise {
	return &Promise{
		Mach: mach,
		mut: func() am.Result {
			return mach.Remove1(state, args)
		},
	}
}

// PromiseEvRemove1 returns a closure that executes [am.Machine.EvRemove1].
func PromiseEvRemove1(
	e *am.Event, mach am.Api, state string, args am.A,
) *Promise {
	return &Promise{
		Mach: mach,
		mut: func() am.Result {
			return mach.EvRemove1(e, state, args)
		},
	}
}

// DisposeBind registers a disposal handler, using either the dedicated state
// set or the machine directly.
func DisposeBind(mach am.Api, handler am.HandlerDispose) {
	// via DisposedStates
	state := ssam.DisposedStates.RegisterDisposal
	if mach.Has1(state) {
		mach.Add1(state, am.A{
			ssam.DisposedArgHandler: handler,
		})

		return
	}

	// directly
	mach.OnDispose(handler)
}

// Dispose triggers a machine disposal, using either the dedicated state set
// or the machine directly.
func Dispose(mach am.Api) {
	// via DisposedStates
	state := ssam.DisposedStates.Disposing
	if mach.Has1(state) {
		mach.Add1(state, nil)

		return
	}

	// directly
	mach.Dispose()
}

// DisposeEv is like [DisposeEv], but accepts a source event.
func DisposeEv(mach am.Api, e *am.Event) {
	// via DisposedStates
	state := ssam.DisposedStates.Disposing
	if mach.Has1(state) {
		mach.EvAdd1(e, state, nil)

		return
	}

	// directly
	mach.Dispose()
}

// SchemaImplements checks if a given schema implements a certain set of states.
// Deprecated: use [Schema.HasStates] instead.
func SchemaImplements(schema am.Schema, states am.S) error {
	return Implements(schema.Names(), states)
}

// HandlerToState returns a state name from a handler name.
func HandlerToState(handler string) string {
	return strings.TrimSuffix(
		strings.TrimSuffix(
			strings.TrimSuffix(
				strings.TrimSuffix(handler,
					am.SuffixState), am.SuffixEnter,
			), am.SuffixEnd,
		), am.SuffixExit,
	)
}

// RandId generates a random ID of the given length (defaults to 8).
func RandId(strLen int) string {
	if strLen == 0 {
		strLen = 16
	}
	strLen++
	strLen = strLen / 2

	id := make([]byte, strLen)
	_, err := rand.Read(id)
	if err != nil {
		return "error"
	}

	return hex.EncodeToString(id)
}

// WhenFunc converts a blocking call to a broadcast channel, which can be used
// in `select`.
func WhenFunc(fn func()) <-chan struct{} {
	resChan := make(chan struct{})

	go func() {
		fn()
		close(resChan)
	}()

	return resChan
}

// WhenFuncErr is sugar for WhenFunc accepting funcs returning errors. The
// returned error is ignored.
func WhenFuncErr(fn func() error) <-chan struct{} {
	return WhenFunc(func() {
		_ = fn()
	})
}

// WhenFuncOk converts a blocking call to a bool send channel, which can be used
// in `select`.
func WhenFuncOk(fn func() bool) <-chan bool {
	resChan := make(chan bool)

	go func() {
		if fn() {
			select {
			case resChan <- true:
			default:
				// no wait
			}
		}
		close(resChan)
	}()

	return resChan
}

// ValidateDynQuery validates a CQL2 query expression without a machine.
//
// Property names refer to state names and values to cumulative tick counts.
// Supported operators: AND, OR, NOT, =, <>, <, <=, >, >=, BETWEEN, IN,
// IS [NOT] NULL, and arithmetic (including `%`). Supported functions:
// ACTIVE(state) and INACTIVE(state), checking odd/even clock ticks.
// Unsupported CQL2 features and non-boolean queries return an error.
func ValidateDynQuery(query string) error {
	_, err := compileDynQuery(query)
	return err
}

// EvalDynQuery evaluates a CQL2 query against the passed clock without a
// machine. Supports `%`, ACTIVE(state), and INACTIVE(state). Missing properties
// evaluate to 0.
func EvalDynQuery(query string, clock am.Clock) (bool, error) {
	fn, err := compileDynQuery(query)
	if err != nil {
		return false, err
	}

	return fn(clock), nil
}

// WhenDynQuery waits until the passed CQL2 query evaluates to true against the
// machine's clock. The query can be CQL2-Text or CQL2-JSON.
//
// Property names refer to state names and values to cumulative tick counts.
// Supported operators: AND, OR, NOT, =, <>, <, <=, >, >=, BETWEEN, IN,
// IS [NOT] NULL, and arithmetic (including `%`). Supported functions:
// ACTIVE(state) and INACTIVE(state), checking odd/even clock ticks.
// Missing properties evaluate to 0.
//
// Panics on an invalid query. Use [ValidateDynQuery] for dynamic input.
//
// ctx: optional context that will close the channel early.
//
// # Example
//
//	<-WhenDynQuery(mach, "Foo >= 5 AND Bar > Foo", nil)
func WhenDynQuery(
	mach am.Api, query string, ctx context.Context,
) <-chan struct{} {
	fn, err := compileDynQuery(query)
	if err != nil {
		panic(err)
	}

	return mach.WhenQuery(fn, ctx)
}

// WhenDynQueryAst is like [WhenDynQuery], but accepts a go-cql2 AST node
// instead of parsing a query string. The AST can come from [cql2.Parse] or
// from an expression builder via [cql2.Expr.Node].
//
// Panics on an invalid AST or unsupported operator.
func WhenDynQueryAst(
	mach am.Api, node cql2.Node, ctx context.Context,
) <-chan struct{} {
	fn, err := compileDynAst(node)
	if err != nil {
		panic(err)
	}

	return mach.WhenQuery(fn, ctx)
}

func compileDynQuery(query string) (am.QueryFn, error) {
	node, err := cql2.Parse([]byte(query), cql2.WithConformance(
		cql2.ConfBasic|cql2.ConfAdvancedComparison|cql2.ConfArithmetic|
			cql2.ConfPropertyProperty|cql2.ConfFunctions,
	))
	if err != nil {
		return nil, err
	}
	return compileDynAst(node)
}

func compileDynAst(node cql2.Node) (am.QueryFn, error) {
	if err := cql2.Validate(node); err != nil {
		return nil, err
	}
	return compileDynBool(node)
}

func compileDynBool(
	node cql2.Node,
) (am.QueryFn, error) {
	switch n := node.(type) {
	case *cql2.BoolLit:
		val := n.Value
		return func(am.Clock) bool { return val }, nil

	case *cql2.Op:
		switch n.Op {
		case cql2.OpAnd, cql2.OpOr:
			args := make([]func(am.Clock) bool, len(n.Args))
			for i, arg := range n.Args {
				fn, err := compileDynBool(arg)
				if err != nil {
					return nil, err
				}
				args[i] = fn
			}
			if n.Op == cql2.OpAnd {
				return func(c am.Clock) bool {
					for _, fn := range args {
						if !fn(c) {
							return false
						}
					}
					return true
				}, nil
			}
			return func(c am.Clock) bool {
				for _, fn := range args {
					if fn(c) {
						return true
					}
				}
				return false
			}, nil

		case cql2.OpNot:
			if len(n.Args) != 1 {
				return nil, nofmt.Errorf("CQL2 NOT requires 1 argument")
			}
			fn, err := compileDynBool(n.Args[0])
			if err != nil {
				return nil, err
			}
			return func(c am.Clock) bool { return !fn(c) }, nil

		case cql2.OpEq, cql2.OpNeq, cql2.OpLt, cql2.OpLte, cql2.OpGt,
			cql2.OpGte:
			if len(n.Args) != 2 {
				return nil, nofmt.Errorf("CQL2 %s requires 2 arguments", n.Op)
			}
			left, err := compileDynNum(n.Args[0])
			if err != nil {
				return nil, err
			}
			right, err := compileDynNum(n.Args[1])
			if err != nil {
				return nil, err
			}
			op := n.Op
			return func(c am.Clock) bool {
				l, r := left(c), right(c)
				switch op {
				case cql2.OpEq:
					return l == r
				case cql2.OpNeq:
					return l != r
				case cql2.OpLt:
					return l < r
				case cql2.OpLte:
					return l <= r
				case cql2.OpGt:
					return l > r
				default:
					return l >= r
				}
			}, nil

		case cql2.OpBetween:
			if len(n.Args) != 3 {
				return nil, nofmt.Errorf("CQL2 BETWEEN requires 3 arguments")
			}
			val, err := compileDynNum(n.Args[0])
			if err != nil {
				return nil, err
			}
			lo, err := compileDynNum(n.Args[1])
			if err != nil {
				return nil, err
			}
			hi, err := compileDynNum(n.Args[2])
			if err != nil {
				return nil, err
			}
			return func(c am.Clock) bool {
				v := val(c)
				return lo(c) <= v && v <= hi(c)
			}, nil

		case cql2.OpIn:
			if len(n.Args) != 2 {
				return nil, nofmt.Errorf("CQL2 IN requires 2 arguments")
			}
			val, err := compileDynNum(n.Args[0])
			if err != nil {
				return nil, err
			}
			arr, ok := n.Args[1].(*cql2.ArrayLit)
			if !ok {
				return nil, nofmt.Errorf("CQL2 IN requires an array literal")
			}
			elems := make([]func(am.Clock) float64, len(arr.Elements))
			for i, el := range arr.Elements {
				fn, err := compileDynNum(el)
				if err != nil {
					return nil, err
				}
				elems[i] = fn
			}
			return func(c am.Clock) bool {
				v := val(c)
				for _, fn := range elems {
					if v == fn(c) {
						return true
					}
				}
				return false
			}, nil

		case cql2.OpIsNull:
			if len(n.Args) != 1 {
				return nil, nofmt.Errorf("CQL2 IS NULL requires 1 argument")
			}
			if _, err := compileDynNum(n.Args[0]); err != nil {
				return nil, err
			}
			// clock values are never null
			return func(am.Clock) bool { return false }, nil

		default:
			return nil, nofmt.Errorf("unsupported CQL2 operator: %s", n.Op)
		}

	case *cql2.FunctionCall:
		state, wantActive, err := dynActiveFunc(n)
		if err != nil {
			return nil, err
		}
		return func(c am.Clock) bool {
			return am.IsActiveTick(c[state]) == wantActive
		}, nil

	default:
		return nil, nofmt.Errorf(
			"CQL2 query must evaluate to a boolean, got %T", node)
	}
}

func dynActiveFunc(n *cql2.FunctionCall) (string, bool, error) {
	name := strings.ToLower(n.Name)
	var wantActive bool
	switch name {
	case "active":
		wantActive = true
	case "inactive":
		wantActive = false
	default:
		return "", false, nofmt.Errorf("unsupported CQL2 function: %s", n.Name)
	}
	if len(n.Args) != 1 {
		return "", false, nofmt.Errorf(
			"CQL2 %s requires 1 argument", strings.ToUpper(name))
	}
	var state string
	switch arg := n.Args[0].(type) {
	case *cql2.PropertyRef:
		state = arg.Name
	case *cql2.StringLit:
		state = arg.Value
	default:
		return "", false, nofmt.Errorf(
			"CQL2 %s requires a state property or string", strings.ToUpper(name))
	}
	return state, wantActive, nil
}

func compileDynNum(
	node cql2.Node,
) (func(am.Clock) float64, error) {
	switch n := node.(type) {
	case *cql2.NumLit:
		val, err := strconv.ParseFloat(string(n.Value), 64)
		if err != nil {
			return nil, nofmt.Errorf("invalid CQL2 number %q: %w", n.Value, err)
		}
		return func(am.Clock) float64 { return val }, nil

	case *cql2.PropertyRef:
		name := n.Name
		return func(c am.Clock) float64 { return float64(c[name]) }, nil

	case *cql2.Op:
		switch n.Op {
		case cql2.OpAdd, cql2.OpSub, cql2.OpMul, cql2.OpDiv, cql2.OpMod,
			cql2.OpPow, cql2.OpIDiv:
			if len(n.Args) < 2 {
				return nil, nofmt.Errorf(
					"CQL2 %s requires at least 2 arguments", n.Op)
			}
			args := make([]func(am.Clock) float64, len(n.Args))
			for i, arg := range n.Args {
				fn, err := compileDynNum(arg)
				if err != nil {
					return nil, err
				}
				args[i] = fn
			}
			op := n.Op
			return func(c am.Clock) float64 {
				res := args[0](c)
				for _, fn := range args[1:] {
					v := fn(c)
					switch op {
					case cql2.OpAdd:
						res += v
					case cql2.OpSub:
						res -= v
					case cql2.OpMul:
						res *= v
					case cql2.OpDiv:
						res /= v
					case cql2.OpMod:
						res = math.Mod(res, v)
					case cql2.OpPow:
						res = math.Pow(res, v)
					case cql2.OpIDiv:
						res = math.Trunc(res / v)
					}
				}
				return res
			}, nil

		default:
			return nil, nofmt.Errorf(
				"unsupported CQL2 operator in numeric expression: %s", n.Op)
		}

	case *cql2.FunctionCall:
		state, wantActive, err := dynActiveFunc(n)
		if err != nil {
			return nil, err
		}
		return func(c am.Clock) float64 {
			if am.IsActiveTick(c[state]) == wantActive {
				return 1
			}
			return 0
		}, nil

	default:
		return nil, nofmt.Errorf(
			"unsupported CQL2 numeric operand: %T", node)
	}
}

func ChanToCtx(ch <-chan struct{}) context.Context {
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		<-ch
		cancel()
	}()
	return ctx
}

// Matrix row offsets. The header and footer rows are shared by the relation and
// transition matrices.
const (
	matrixShiftRow   = 2
	matrixAppendRows = 2
)

// RelationsMatrix returns a matrix of state relations for the given machine.
func RelationsMatrix(mach *am.Machine) ([][]int, error) {
	if mach == nil {
		return nil, errors.New("no machine provided")
	}

	return RelationsMatrixSchema(mach.Schema(), mach.StateNames())
}

// RelationsMatrixSchema returns a matrix of state relations for the given
// schema and state order.
func RelationsMatrixSchema(schema am.Schema, index am.S) ([][]int, error) {
	size := len(index)
	matrix := make([][]int, matrixShiftRow+size+matrixAppendRows)
	for i := range matrix {
		matrix[i] = make([]int, size)
	}

	// mark header and footer rows
	for i := range matrixShiftRow {
		for j := range matrix[i] {
			matrix[i][j] = -1
		}
	}
	for i := matrixShiftRow + size; i < len(matrix); i++ {
		for j := range matrix[i] {
			matrix[i][j] = -1
		}
	}

	for i, from := range index {
		state, ok := schema[from]
		if !ok {
			return nil, nofmt.Errorf("%w: %s", am.ErrStateUnknown, from)
		}

		for j, to := range index {
			row := matrix[i+matrixShiftRow]
			if slices.Contains(state.Add, to) {
				row[j] += int(am.RelationAdd)
			}
			if slices.Contains(state.Require, to) {
				row[j] += int(am.RelationRequire)
			}
			if slices.Contains(state.Remove, to) {
				row[j] += int(am.RelationRemove)
			}
			if slices.Contains(state.After, to) {
				row[j] += int(am.RelationAfter)
			}
		}
	}

	return matrix, nil
}

// TransitionMatrix returns a matrix of transition data for the given states
// index. Called states can be passed optionally; otherwise they are read from
// the transition.
func TransitionMatrix(
	tx, prevTx *am.Transition, index am.S, calledOpt ...am.S,
) ([][]int, error) {
	if tx == nil {
		return nil, errors.New("no transition provided")
	}

	size := len(index)
	matrix := make([][]int, matrixShiftRow+size+matrixAppendRows)
	for i := range matrix {
		matrix[i] = make([]int, size)
	}

	// row 0: currently set
	for i := range index {
		if i < len(tx.TimeBefore) && am.IsActiveTick(tx.TimeBefore[i]) {
			matrix[0][i] = 1
		}
	}

	// row 1: called states
	var called am.S
	if len(calledOpt) > 0 {
		called = calledOpt[0]
	} else if tx.Mutation != nil && tx.MachApi != nil {
		called = tx.CalledStates()
	}
	for i, name := range index {
		if slices.Contains(called, name) {
			matrix[1][i] = 1
		}
	}

	// steps
	for iRow, target := range index {
		row := matrix[matrixShiftRow+iRow]
		for iCol, source := range index {
			for _, step := range tx.Steps {
				if step == nil {
					continue
				}
				from := step.GetFromState(index)
				to := step.GetToState(index)
				if from == source &&
					((to == "" && source == target) || to == target) {
					row[iCol] += int(step.Type)
				}
			}
		}
	}

	// ticks
	row := matrixShiftRow + size
	for i := range index {
		var prevTick, tick uint64
		if prevTx != nil && i < len(prevTx.TimeAfter) {
			prevTick = prevTx.TimeAfter[i]
		}
		if i < len(tx.TimeAfter) {
			tick = tx.TimeAfter[i]
		}
		matrix[row][i] = int(tick - prevTick)
	}

	// active after
	row++
	for i := range index {
		if i < len(tx.TimeAfter) && am.IsActiveTick(tx.TimeAfter[i]) {
			matrix[row][i] = 1
		}
	}

	return matrix, nil
}
