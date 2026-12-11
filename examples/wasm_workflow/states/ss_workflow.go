package states

import (
	am "github.com/pancsta/asyncmachine-go/pkg/machine"
	ssrpc "github.com/pancsta/asyncmachine-go/pkg/rpc/states"
	ss "github.com/pancsta/asyncmachine-go/pkg/states"
)

//

// ORCHESTRATOR

//

// BrowserStatesDef contains the states of a single browser node as seen by the
// Orchestrator.
type BrowserStatesDef struct {
	*am.StatesBaseNested

	// workflow
	Work      string
	Delivered string

	// piped
	Ready     string
	Working   string
	Completed string
	Failed    string
}

// OrchestratorStatesDef contains all the states of the Server state machine "orchestrator".
type OrchestratorStatesDef struct {
	*am.StatesBase

	ErrRpc string

	Ready string
	// all workers ready
	WorkersReady string
	// network ready (all workers ready + orchestrator ready)
	NetworkReady string
	// new conn from a browser
	BrowserConn string

	// trigger state per worker

	// StartWork will restart the workflow
	StartWork string
	Browser1  *BrowserStatesDef
	Browser2  *BrowserStatesDef
	Browser3  *BrowserStatesDef
	Browser4  *BrowserStatesDef

	// final workflow state
	WorkDelivered string

	// PIPED

	// RPC conn statuses (piped)

	Browser1Conn string
	Browser2Conn string

	// errors from workers (piped)

	ErrBrowser1 string
	ErrBrowser2 string
	ErrBrowser3 string
	ErrBrowser4 string

	// inherit from [ss.BasicStatesDef]
	*ss.BasicStatesDef
	// 	inherit from [ssrpc.ConsumerStatesDef]
	*ssrpc.ConsumerStatesDef
	// inherit from [ssrpc.StateSourceStatesDef] (for REPL)
	*ssrpc.StateSourceStatesDef
}

// OrchestratorGroupsDef contains all the state groups Orchestrator state machine.
type OrchestratorGroupsDef struct {
	Delivered S
	Own       S
	Piped     S
}

// browserSchema returns the piped-state relations for a browser node.
func browserSchema(conn string) Schema {
	return Schema{
		ssBr.Work:      {},
		ssBr.Delivered: {},
		ssBr.Ready:     {Require: S{conn}},
		ssBr.Working:   {Require: S{conn}},
		ssBr.Completed: {Require: S{conn}},
		ssBr.Failed:    {Require: S{conn}},
	}
}

var ssBr = am.NewStates(BrowserStatesDef{})

// OrchestratorSchema represents all relations and properties of OrchestratorStates.
var OrchestratorSchema = SchemaMerge(
	// inherit from rpc/ConsumerSchema
	ssrpc.ConsumerSchema,
	// inherit from rpc/StateSourceSchema (for REPL)
	ssrpc.StateSourceSchema,
	// inherit from BasicSchema
	ss.BasicSchema,
	// inherit browser states and relations
	ssO.Browser1.Nest(browserSchema(ssO.Browser1Conn), ssBr.Names()),
	ssO.Browser2.Nest(browserSchema(ssO.Browser2Conn), ssBr.Names()),
	ssO.Browser3.Nest(browserSchema(ssO.Browser2Conn), ssBr.Names()),
	ssO.Browser4.Nest(browserSchema(ssO.Browser2Conn), ssBr.Names()),
	am.Schema{

		ssO.Ready: {},
		ssO.WorkersReady: {
			Auto: true,
			Require: S{
				ssO.Browser1.Ready, ssO.Browser2.Ready,
				ssO.Browser3.Ready, ssO.Browser4.Ready,
			},
		},
		ssO.NetworkReady: {
			Auto:    true,
			Require: S{ssO.Ready, ssO.WorkersReady},
			Add:     S{ssO.StartWork},
		},
		ssO.BrowserConn: {
			Multi:   true,
			Require: S{ssO.Start},
		},

		// WORKFLOW DAG

		// entry state (manual)
		ssO.StartWork: {
			Require: S{ssO.NetworkReady},
			Remove:  sgO.Delivered,
		},

		// further steps (automatic)
		ssO.Browser1.Work: {Require: S{ssO.NetworkReady}},
		ssO.Browser2.Work: {Require: S{ssO.NetworkReady}},
		ssO.Browser3.Work: {
			Require: S{ssO.Browser1.Delivered, ssO.NetworkReady},
		},
		ssO.Browser4.Work: {
			Require: S{ssO.Browser2.Delivered, ssO.NetworkReady},
		},

		// delivered states means payload delivered to the orchestrator

		ssO.Browser1.Delivered: {Add: S{ssO.Browser3.Work}},
		ssO.Browser2.Delivered: {Add: S{ssO.Browser4.Work}},
		ssO.Browser3.Delivered: {},
		ssO.Browser4.Delivered: {},

		// Workflow end
		ssO.WorkDelivered: {
			Auto: true,
			Require: S{
				ssO.Browser3.Delivered, ssO.Browser4.Delivered,
			},
		},

		// PIPED

		// from rpc

		ssO.ErrRpc:       {},
		ssO.Browser1Conn: {},
		ssO.Browser2Conn: {},

		// from netmachs

		ssO.ErrBrowser1: {},
		ssO.ErrBrowser2: {},
		ssO.ErrBrowser3: {},
		ssO.ErrBrowser4: {},
	})

// EXPORTS AND GROUPS

// browserStates maps a browser state getter over all browser nodes.
func browserStates(fn func(*BrowserStatesDef) string) S {
	return S{
		fn(ssO.Browser1), fn(ssO.Browser2),
		fn(ssO.Browser3), fn(ssO.Browser4),
	}
}

var (
	ssO = am.NewStates(OrchestratorStatesDef{})
	sgO = am.NewStateGroups(OrchestratorGroupsDef{
		Delivered: browserStates(func(b *BrowserStatesDef) string {
			return b.Delivered
		}),
		Own: SAdd(
			S{ssO.WorkersReady, ssO.NetworkReady, ssO.BrowserConn,
				ssO.StartWork, ssO.WorkDelivered},
			browserStates(func(b *BrowserStatesDef) string { return b.Work }),
			browserStates(func(b *BrowserStatesDef) string { return b.Delivered }),
		),
		Piped: SAdd(
			S{ssO.ErrRpc, ssO.Browser1Conn, ssO.Browser2Conn,
				ssO.ErrBrowser1, ssO.ErrBrowser2, ssO.ErrBrowser3, ssO.ErrBrowser4},
			browserStates(func(b *BrowserStatesDef) string { return b.Ready }),
			browserStates(func(b *BrowserStatesDef) string { return b.Working }),
			browserStates(func(b *BrowserStatesDef) string { return b.Completed }),
			browserStates(func(b *BrowserStatesDef) string { return b.Failed }),
		),
	})

	// OrchestratorStates contains all the states for the Orchestrator machine.
	OrchestratorStates = ssO
	// OrchestratorGroups contains all the state groups for the Orchestrator machine.
	OrchestratorGroups = sgO
)

//

// WORKER

//

// WorkerStatesDef contains all the states of the Browser state machine "worker".
type WorkerStatesDef struct {
	*am.StatesBase

	// Working is the trigger state to start computing the hash (needs args)
	Working string
	Failed  string
	// Retrying is like Working, but stateful (doesn't need args)
	Retrying  string
	Completed string

	// piped

	RpcReady string

	// inherit from [ssrpc.StateSourceStatesDef]
	*ssrpc.StateSourceStatesDef
	// inherit from [ss.DisposedStatesDef]
	*ss.DisposedStatesDef
	// inherit from [ss.BasicStatesDef]
	*ss.BasicStatesDef
}

// WorkerGroupsDef contains all the state groups Worker state machine.
type WorkerGroupsDef struct {
	Work S
	// GroupName S
}

// WorkerSchema represents all relations and properties of WorkerStates.
var WorkerSchema = SchemaMerge(
	// inherit from rpc/StateSourceSchema
	ssrpc.StateSourceSchema,
	// inherit from DisposedSchema
	ss.DisposedSchema,
	// inherit from BasicSchema
	ss.BasicSchema,
	am.Schema{

		// basics

		// Start will unset on disconn, effectively creating a redo
		ssW.Start: {Require: S{ssW.RpcReady}},
		ssW.Exception: {
			Multi:  true,
			Remove: sgW.Work,
		},

		// self

		ssW.Working: {
			Require: S{ssW.Start},
			Remove:  sgW.Work.Add1(Exception),
		},
		ssW.Failed: {
			Require: S{ssW.Start},
			Remove:  sgW.Work,
		},
		ssW.Completed: {
			Require: S{ssW.Start},
			Remove:  sgW.Work,
		},
		ssW.Retrying: {
			Require: S{ssW.Start},
			Remove:  sgW.Work.Add1(Exception),
		},

		// piped

		ssW.RpcReady: {},
	})

// EXPORTS AND GROUPS

var (
	ssW = am.NewStates(WorkerStatesDef{})
	sgW = am.NewStateGroups(WorkerGroupsDef{
		Work: S{ssW.Working, ssW.Failed, ssW.Completed, ssW.Retrying},
	})

	// WorkerStates contains all the states for the Worker machine.
	WorkerStates = ssW
	// WorkerGroups contains all the state groups for the Worker machine.
	WorkerGroups = sgW
)

//

// BROWSER DISPATCHER

//
// The dispatcher proxies an aRPC conn for other workers (browser3 and borwser4), while itself
// being a worker.

// LeafStatesDef contains the states of a leaf worker proxied by the
// Dispatcher.
type LeafStatesDef struct {
	*am.StatesBase

	// worker states

	Working   string
	Failed    string
	Retrying  string
	Completed string
	RpcReady  string

	// work triggering states (outbound pipe, will pass args)
	Work  string
	Retry string

	// inherit from rpc/StateSourceStatesDef
	*ssrpc.StateSourceStatesDef
	// inherit from ss.DisposedStatesDef
	*ss.DisposedStatesDef
	// inherit from ss.BasicStatesDef
	*ss.BasicStatesDef
}

// DispatcherStatesDef contains all the states of the Dispatcher state machine.
type DispatcherStatesDef struct {
	*am.StatesBase

	// errors from leaf workers
	ErrBrowser3 string
	ErrBrowser4 string

	// inherit from rpc/ConsumerStatesDef
	*ssrpc.ConsumerStatesDef
	// inherit from WorkerStatesDef
	*WorkerStatesDef
	// leaf workers (dynamic states)
	Browser3 *LeafStatesDef
	Browser4 *LeafStatesDef
	// inherit from [ss.BasicStatesDef]
	*ss.BasicStatesDef
}

// DispatcherGroupsDef contains all the state groups Dispatcher state machine.
type DispatcherGroupsDef struct {
	*WorkerGroupsDef
}

var (
	ssLeaf     = am.NewStates(LeafStatesDef{})
	leafNames  = ssLeaf.Names().Delete1(am.StateException)
	LeafSchema = WorkerSchema.Merge(Schema{
		ssLeaf.Work:  {Multi: true},
		ssLeaf.Retry: {Multi: true},
	})
)

var dispatcherSchemaBase = Schema{}.Merge(
	// inherit from rpc/ConsumerSchema
	ssrpc.ConsumerSchema,
	// inherit from WorkerSchema
	WorkerSchema,
	// inherit from BasicSchema
	ss.BasicSchema,
	// inherit leaf worker schemas
	ssD.Browser3.Nest(LeafSchema, leafNames),
	ssD.Browser4.Nest(LeafSchema, leafNames),
)

// DispatcherSchema represents all relations and properties of DispatcherStates.
var DispatcherSchema = dispatcherSchemaBase.Merge(am.Schema{
	ssD.ErrBrowser3: {
		Multi: true,
		Remove: S{
			ssD.Browser3.Working, ssD.Browser3.Failed,
			ssD.Browser3.Completed, ssD.Browser3.Retrying,
		},
	},
	ssD.ErrBrowser4: {
		Multi: true,
		Remove: S{
			ssD.Browser4.Working, ssD.Browser4.Failed,
			ssD.Browser4.Completed, ssD.Browser4.Retrying,
		},
	},

	// clear leaf errors on retry
	ssD.Browser3.Working: dispatcherSchemaBase[ssD.Browser3.Working].
		Extend(am.State{Remove: S{ssD.ErrBrowser3}}),
	ssD.Browser3.Retrying: dispatcherSchemaBase[ssD.Browser3.Retrying].
		Extend(am.State{Remove: S{ssD.ErrBrowser3}}),
	ssD.Browser4.Working: dispatcherSchemaBase[ssD.Browser4.Working].
		Extend(am.State{Remove: S{ssD.ErrBrowser4}}),
	ssD.Browser4.Retrying: dispatcherSchemaBase[ssD.Browser4.Retrying].
		Extend(am.State{Remove: S{ssD.ErrBrowser4}}),
})

// EXPORTS AND GROUPS

var (
	ssD = am.NewStates(DispatcherStatesDef{})
	sgD = am.NewStateGroups(DispatcherGroupsDef{}, sgW)

	// DispatcherStates contains all the states for the Dispatcher machine.
	DispatcherStates = ssD
	// DispatcherGroups contains all the state groups for the Dispatcher machine.
	DispatcherGroups = sgD
)

// BrowserByID returns the nested browser states for a machine ID.
func BrowserByID(id string) *BrowserStatesDef {
	switch id {
	case "browser1":
		return ssO.Browser1
	case "browser2":
		return ssO.Browser2
	case "browser3":
		return ssO.Browser3
	case "browser4":
		return ssO.Browser4
	}

	return nil
}

// BrowserConnByID returns the RPC conn state for a browser machine ID.
func BrowserConnByID(id string) string {
	switch id {
	case "browser1":
		return ssO.Browser1Conn
	case "browser2":
		return ssO.Browser2Conn
	}

	return ""
}

// BrowserErrByID returns the error state for a browser machine ID.
func BrowserErrByID(id string) string {
	switch id {
	case "browser1":
		return ssO.ErrBrowser1
	case "browser2":
		return ssO.ErrBrowser2
	case "browser3":
		return ssO.ErrBrowser3
	case "browser4":
		return ssO.ErrBrowser4
	}

	return ""
}

// LeafByID returns the nested leaf states for a browser machine ID.
func LeafByID(id string) *LeafStatesDef {
	switch id {
	case "browser3":
		return ssD.Browser3
	case "browser4":
		return ssD.Browser4
	}

	return nil
}

// LeafErrByID returns the leaf error state for a browser machine ID.
func LeafErrByID(id string) string {
	switch id {
	case "browser3":
		return ssD.ErrBrowser3
	case "browser4":
		return ssD.ErrBrowser4
	}

	return ""
}

// LeafPipedNames returns the prefixed leaf worker states, excluding triggers
// and the global Exception.
func LeafPipedNames(leaf *LeafStatesDef) S {
	return leaf.Names().Delete1(leaf.Work, leaf.Retry, am.StateException)
}
