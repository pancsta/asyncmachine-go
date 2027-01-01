# <img src="https://pancsta.github.io/assets/asyncmachine-go/logo-25.png" /> /pkg/helpers

[`cd /`](/README.md)

> [!NOTE]
> **asyncmachine-go** is a declarative execution model based on AOP, actor model, and state machines.

**/pkg/helpers** is the swiss army knife for async state machines. It encapsulates many low-level details of
[`/pkg/machine`](/pkg/machine/README.md) and provide easy to reason about functions. It specifically deals with
[machine time](/docs/manual.md#clock-and-context) and [multi states](/docs/manual.md#multi-states), which can be quite
verbose.

Highlights:

- [synchronous calls](#synchronous-calls)
- [debugging helpers](#debugging-helpers)
- [waiting helpers](#waiting-helpers)
- [failsafe Request object](#failsafe-request-object)
- [test helpers](#test-helpers)

## Installation

```go
// prod
import amhelp "github.com/pancsta/asyncmachine-go/pkg/helpers"
// tests
import amhelpt "github.com/pancsta/asyncmachine-go/pkg/helpers/testing"
```

## Synchronous Calls

Synchronous wrappers of async state machine calls, which assume a single, blocking scenario controlled with context.
[Multi states](/docs/manual.md#multi-states) are handled automatically.

- AddSync
- Add1Sync
- AddAsync
- Add1Async
- RemoveSync
- Remove1Sync
- EvAddSync
- EvAdd1Sync
- EvAddAsync
- EvAdd1Async
- EvRemoveSync
- EvRemove1Sync

**Example** - add state `StateNameSelected` and wait until it becomes active

```go
res := amhelp.Add1Sync(ctx, mach, ss.StateNameSelected, am.A{"state": state})
print(mach.Is1(ss.StateNameSelected)) // true
print(res) // am.Executed or am.Canceled, never am.Queued
```

**Example** - wait for `ScrollToTx`, triggered by `ScrollToMutTx`

```go
res := amhelp.Add1Async(ctx, mach, ss.ScrollToTx, ss.ScrollToMutTx, am.A{
    "state": state,
    "fwd":   true,
})

print(mach.Is1(ss.ScrollToTx)) // true
print(res) // am.Executed or am.Canceled, never am.Queued
```

## Debugging Helpers

Activate debugging in 1 line - either for a single machine, or for the whole process.

- EnableDebugging
- SetEnvLogLevel
- IsDebug
- IsTelemetry
- IsTestRunner
- SemConfigEnv
- Healthcheck
- MachDebug
- MachDebugEnv
- MachDebugWs
- MachToSlog

**Example** - enable dbg telemetry using [conventional env vars](/docs/env-configs.md).

```go
// set env vars
amhelp.EnableDebugging(true)
// debug
amhelp.MachDebugEnv(mach)
```

## Waiting Helpers

Waiting helpers mostly provide wrappers for [when methods](/docs/manual.md#waiting) in `select` statements with a
[state context](/docs/manual.md#clock-and-context), and timeout context. State context is checked before, and timeout
transformed into `am.ErrTimeout`. It reduces state context checking, if used as a first call after a blocking call /
start (which is a common case).

- Wait
- WaitCh
- WaitForAll
- WaitForErrAll
- WaitForAny
- WaitForErrAny
- GroupWhen1
- ExecAndClose
- WhenDynQuery
- WhenDynQueryAst
- WhenFunc
- WhenFuncErr
- WhenFuncOk

**Example** - wait for bootstrap RPC to become ready.

```go
//
err := amhelp.WaitForAll(ctx, s.ConnTimeout,
    boot.server.Mach.When1(ssrpc.ServerStates.RpcReady, nil))
if ctx.Err() != nil {
    return // expired
}
if err != nil {
    AddErrWorker(s.Mach, err, Pass(argsOut))
    return
}
```

**Example** - wait for all clients to be ready.

```go
var clients []*node.Client

amhelp.WaitForAll(t, ctx, 2*time.Second,
    amhelp.GroupWhen1(clients, ssC.Ready, nil)...)
```

**Example** - wait 1s with a state context.

```go
if !amhelp.Wait(ctx, 1*time.Second) {
    return // expired
}
// wait ok
```

**Example** - wait for a dynamic CQL2 clock query.

```go
if err := amhelp.ValidateDynQuery("Foo >= 5 AND Bar > Foo"); err != nil {
    return err
}
<-amhelp.WhenDynQuery(mach, "Foo >= 5 AND Bar > Foo", nil)
```

**Example** - wait for Foo, Bar, or Exception.

```go
ctx := client.Mach.NewStateCtx("Start")
err := amhelp.WaitForErrAll(ctx, 1*time.Second, mach,
        mach.When1("Foo", nil),
        mach.When1("Bar", nil))
if ctx.Err() != nil {
    // no err
    return nil // expired
}
if err != nil {
    // either timeout happened or Exception has been activated
    return err
}
```

## Failsafe Request Object

Failsafe mutation requests use [failsafe-go](https://github.com/failsafe-go/failsafe-go) policies when mutating a state
machine. Useful for network communication, or when waiting on a state isn't an option, but also helps with overloaded
machines and populated queues. Policies can be customized and ``MutRequest`` objects cloned.

- NewReqAdd
- NewReqAdd1
- NewReqRemove
- NewReqRemove1
- NewMutRequest

With methods: `Run`, `Clone`, `Retries`, `Delay`, `Backoff`, and `MaxDuration`.

**Example** - try to add state `WorkerRequested` with 10 retries, 100ms delay, 5s backoff, and 5s max duration.

```go
// failsafe worker request
_, err := amhelp.NewReqAdd1(c.Mach, ssC.WorkerRequested, nil).Run(ctx)
if err != nil {
    return err
}
```

## Test Helpers

Test helpers mostly provide assertions for [stretchr/testify](https://github.com/stretchr/testify), but also wrappers
for regular helpers which go `t.Fatal` on errors (to save some lines). They're available in
[`/pkg/helpers/testing`](https://pkg.go.dev/github.com/pancsta/asyncmachine-go/pkg/helpers/testing) as `amhelpt`.

- AssertIs
- AssertIs1
- AssertNot
- AssertNot1
- AssertErr
- AssertNoErrNow
- AssertNoErrEver
- AssertNoErrQueued
- AssertString
- AssertTime
- MachDebug
- MachDebugEnv
- LogToTestLog
- Wait
- WaitForAll
- WaitForAny
- WaitForErrAll
- GroupWhen1

**Example** - assert `mach` has `ClientConnected` active.

```go
amhelpt.AssertIs1(t, mach, "ClientConnected")
```

**Example** - assert `mach` never had an error (not just currently).

```go
amhelpt.AssertNoErrEver(t, mach)
```

## Complete API

```go
Package-Level Functions (total 101)

	 func Activations(u uint64) int
	 func Add1Async(ctx context.Context, mach am.Api, waitState string, addState string, args ...am.A) bool
	 func Add1Sync(ctx context.Context, mach am.Api, state string, args ...am.A) bool
	 func AddAsync(ctx context.Context, mach am.Api, waitState string, addStates S, args ...am.A) bool
	 func AddSync(ctx context.Context, mach am.Api, states S, args ...am.A) bool
	 func ArgsNames(args []am.ArgsApi) ([]string, error)
	 func ArgsToLogMap(args any, maxLen int) map[string]string
	 func ArgsUnmarshal[G am.ArgsApi](args am.A, def G) am.A
	 func AskAdd(mach am.Api, states am.S, args am.A) am.Result
	 func AskAdd1(mach am.Api, state string, args am.A) am.Result
	 func AskEvAdd(e *am.Event, mach am.Api, states am.S, args am.A) am.Result
	 func AskEvAdd1(e *am.Event, mach am.Api, state string, args am.A) am.Result
	 func AskEvRemove(e *am.Event, mach am.Api, states am.S, args am.A) am.Result
	 func AskEvRemove1(e *am.Event, mach am.Api, state string, args am.A) am.Result
	 func AskRemove(mach am.Api, states am.S, args am.A) am.Result
	 func AskRemove1(mach am.Api, state string, args am.A) am.Result
	 func CantAdd(mach am.Api, states am.S, args am.A) bool
	 func CantAdd1(mach am.Api, state string, args am.A) bool
	 func CantRemove(mach am.Api, states am.S, args am.A) bool
	 func CantRemove1(mach am.Api, state string, args am.A) bool
	 func ChanToCtx(ch <-chan struct{}) context.Context
	 func CloseSafe[T any](ch chan T)
	 func CopySchema(source am.Schema, target *am.Machine, states am.S) error
	 func CountRelations(state *am.State) int
	 func Dispose(mach am.Api)
	 func DisposeBind(mach am.Api, handler am.HandlerDispose)
	 func DisposeEv(mach am.Api, e *am.Event)
	 func EnableDebugging(stdout bool)
	 func EvAdd1Async(ctx context.Context, e *am.Event, mach am.Api, waitState string, addState string, args ...am.A) bool
	 func EvAdd1Sync(ctx context.Context, e *am.Event, mach am.Api, state string, args ...am.A) bool
	 func EvAddAsync(ctx context.Context, e *am.Event, mach am.Api, waitState string, addStates S, args ...am.A) bool
	 func EvAddSync(ctx context.Context, e *am.Event, mach am.Api, states S, args ...am.A) bool
	 func EvRemove1Sync(ctx context.Context, e *am.Event, mach am.Api, state string, args ...am.A) bool
	 func EvRemoveSync(ctx context.Context, e *am.Event, mach am.Api, states S, args ...am.A) bool
	 func EvalGetter[T any](ctx context.Context, source string, maxTries int, mach *am.Machine, eval func() (T, error)) (T, error)
	 func EvalSetter(ctx context.Context, source string, maxTries int, mach *am.Machine, eval func() error) error
	 func ExecAndClose(fn func()) <-chan struct{}
	 func GetTransitionStates(tx *am.Transition, index am.S) (added am.S, removed am.S, touched am.S)
	 func GroupWhen1(machs []am.Api, state string, ctx context.Context) ([]<-chan struct{}, error)
	 func HandlerToState(handler string) string
	 func Healthcheck(mach am.Api)
	 func Implements(statesChecked, statesNeeded am.S) error
	 func IndexesToStates(allStates am.S, indexes []int) am.S
	 func Interval(ctx context.Context, length time.Duration, interval time.Duration, fn func() bool) error
	 func IsDebug() bool
	 func IsMulti(mach am.Api, state string) bool
	 func IsTelemetry() bool
	 func IsTestRunner() bool
	 func IsWasi() bool
	 func IsWasm() bool
	 func ListHandlers(handlers any, states S) ([]string, error)
	 func LogArgs(args am.A, maxLen int) map[string]string
	 func LogArgsMapper(args am.A) map[string]string
	 func MachDebug(mach am.Api, amDbgAddr string, logLvl am.LogLevel, stdout bool, semConfig *am.SemConfig) error
	 func MachDebugEnv(mach am.Api) error
	 func MachDebugWs(mach am.Api, amDbgAddr string, logLvl am.LogLevel, stdout bool, semConfig *am.SemConfig) error
	 func MachToSlog(mach am.Api) *slog.Logger
	 func NewArgsUnmarshaller(defs []am.ArgsApi) ArgsUnmarshallerFn
	 func NewIoWriterToMachLog(mach am.Api, prefix string) *IoWriterToMachLog
	 func NewMirror(id string, flat bool, source *am.Machine, handlers any, states am.S) (*am.Machine, error)
	 func NewMutRequest(mach am.Api, mutType am.MutationType, states am.S, args am.A) *MutRequest
	 func NewReqAdd(mach am.Api, states am.S, args am.A) *MutRequest
	 func NewReqAdd1(mach am.Api, state string, args am.A) *MutRequest
	 func NewReqRemove(mach am.Api, states am.S, args am.A) *MutRequest
	 func NewReqRemove1(mach am.Api, state string, args am.A) *MutRequest
	 func NewStateLoop(mach *am.Machine, loopState string, optCheck func() bool) *StateLoop
	 func Pool(ctx context.Context, limit int) pond.Pool
	 func PromiseAdd(mach am.Api, states am.S, args am.A) *Promise
	 func PromiseAdd1(mach am.Api, state string, args am.A) *Promise
	 func PromiseEvAdd(e *am.Event, mach am.Api, states am.S, args am.A) *Promise
	 func PromiseEvAdd1(e *am.Event, mach am.Api, state string, args am.A) *Promise
	 func PromiseEvRemove(e *am.Event, mach am.Api, states am.S, args am.A) *Promise
	 func PromiseEvRemove1(e *am.Event, mach am.Api, state string, args am.A) *Promise
	 func PromiseRemove(mach am.Api, states am.S, args am.A) *Promise
	 func PromiseRemove1(mach am.Api, state string, args am.A) *Promise
	 func RandId(strLen int) string
	 func Remove1Sync(ctx context.Context, mach am.Api, state string, args ...am.A) bool
	 func RemoveMulti(mach am.Api, state string) am.HandlerFinal
	 func RemoveSync(ctx context.Context, mach am.Api, states S, args ...am.A) bool
	 func ResultToErr(result am.Result) error
	 func SchemaHash(schema am.Schema) string
	 func SchemaImplements(schema am.Schema, states am.S) error
	 func SemConfigEnv(forceFull bool) *am.SemConfig
	 func SetEnvLogLevel(level am.LogLevel)
	 func StatesToIndexes(allStates am.S, states am.S) []int
	 func TagSetOnMach(mach am.Api, key string, value string) bool
	 func TagSetValue(tags []string, key string, value string) ([]string, bool)
	 func TagValue(tags []string, key string) string
	 func TagValueInt(tags []string, key string) int
	 func ValidateDynQuery(query string) error
	 func Wait(ctx context.Context, length time.Duration) bool
	 func WaitCh(ctx context.Context, length time.Duration) <-chan struct{}
	 func WaitForAll(ctx context.Context, timeout time.Duration, chans ...<-chan struct{}) error
	 func WaitForAny(ctx context.Context, timeout time.Duration, chans ...<-chan struct{}) error
	 func WaitForErrAll(ctx context.Context, timeout time.Duration, mach am.Api, chans ...<-chan struct{}) error
	 func WaitForErrAny(ctx context.Context, timeout time.Duration, mach *am.Machine, chans ...<-chan struct{}) error
	 func WhenDynQuery(mach am.Api, query string, ctx context.Context) <-chan struct{}
	 func WhenDynQueryAst(mach am.Api, node cql2.Node, ctx context.Context) <-chan struct{}
	 func WhenFunc(fn func()) <-chan struct{}
	 func WhenFuncErr(fn func() error) <-chan struct{}
	 func WhenFuncOk(fn func() bool) <-chan bool

Package-Level Variables (total 1)

	 var SlogToMachLogOpts = &slog.HandlerOptions{ ... }

Package-Level Constants (total 12)

	 const EnvAmHealthcheck = "AM_HEALTHCHECK"
	 const EnvAmLogArgs = "AM_LOG_ARGS"
	 const EnvAmLogChecks = "AM_LOG_CHECKS"
	 const EnvAmLogFile = "AM_LOG_FILE"
	 const EnvAmLogFull = "AM_LOG_FULL"
	 const EnvAmLogGraph = "AM_LOG_GRAPH"
	 const EnvAmLogPrint = "AM_LOG_PRINT"
	 const EnvAmLogQueued = "AM_LOG_QUEUED"
	 const EnvAmLogStateCtx = "AM_LOG_STATE_CTX"
	 const EnvAmLogSteps = "AM_LOG_STEPS"
	 const EnvAmLogWhen = "AM_LOG_WHEN"
	 const EnvAmTestRunner = "AM_TEST_RUNNER"

Package-Level Types (total 13)

	 type A = am.A
	 type ArgsUnmarshallerFn func(args am.A) am.A
	 type Batch[T any] struct{ ... }
	   func (b *Batch[T]) Add(item T)
	 type Cond struct{ ... }
	   func (c Cond) Check(mach am.Api) bool
	   func (c Cond) IsEmpty() bool
	   func (c Cond) String() string
	 type IoWriterToMachLog struct{ ... }
	   func (l IoWriterToMachLog) Write(p []byte) (n int, err error)
	 type MachGroup []am.Api
	   func (g MachGroup) Filter(f *MachGroupFilter) MachGroup
	 type MachGroupFilter struct{ ... }
	   func (f *MachGroupFilter) Matches(mach am.Api) bool
	 type MutRequest struct{ ... }
	   func (r *MutRequest) Backoff(backoff time.Duration) *MutRequest
	   func (r *MutRequest) Clone(mach am.Api, mutType am.MutationType, states am.S, args am.A) *MutRequest
	   func (r *MutRequest) Delay(delay time.Duration) *MutRequest
	   func (r *MutRequest) MaxDuration(maxDuration time.Duration) *MutRequest
	   func (r *MutRequest) Retries(retries int) *MutRequest
	   func (r *MutRequest) Run(ctx context.Context) (am.Result, error)
	 type Promise struct{ ... }
	   func (p *Promise) Again() am.Result
	   func (p *Promise) Called() bool
	   func (p *Promise) Now() am.Result
	 type S = am.S
	 type Schema = am.Schema
	 type SlogToMachLog struct{ ... }
	   func (l SlogToMachLog) Write(p []byte) (n int, err error)
	 type StateLoop struct{ ... }
	   func (l *StateLoop) Break()
	   func (l *StateLoop) Ended() bool
	   func (l *StateLoop) Ok(ctx context.Context) bool
	   func (l *StateLoop) String() string
	   func (l *StateLoop) Sum() uint64

```

## Documentation

- [api /pkg/helpers](https://code.asyncmachine.dev/pkg/github.com/pancsta/asyncmachine-go/pkg/helpers.html)
- [godoc /pkg/helpers](https://pkg.go.dev/github.com/pancsta/asyncmachine-go/pkg/helpers)

## Status

Testing, not semantically versioned.

## monorepo

[Go back to the monorepo root](/README.md) to continue reading.
