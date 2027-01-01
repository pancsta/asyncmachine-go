package workerpool

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/pancsta/asyncmachine-go/internal/utils"
	amhelp "github.com/pancsta/asyncmachine-go/pkg/helpers"
	am "github.com/pancsta/asyncmachine-go/pkg/machine"
	"github.com/pancsta/asyncmachine-go/pkg/rpc"
	ssrpc "github.com/pancsta/asyncmachine-go/pkg/rpc/states"
	ampipe "github.com/pancsta/asyncmachine-go/pkg/states/pipes"
	"github.com/pancsta/asyncmachine-go/pkg/x/workerpool/states"
)

var (
	ssW = states.WorkerStates
	sgW = states.WorkerGroups
)

type Worker struct {
	*am.ExceptionHandler
	Mach *am.Machine

	Name string
	Kind string
	// AcceptClient is the ID of a client, passed by the supervisor. Worker should
	// only accept connections from this client.
	AcceptClient string

	// ConnTimeout is the time to wait for an outbound connection to be
	// established.
	ConnTimeout     time.Duration
	DeliveryTimeout time.Duration

	// BootAddr is the address of the bootstrap machine.
	BootAddr string
	// BootRpc is the RPC client connection to bootstrap machine, which passes
	// connection info to the Supervisor.
	BootRpc *rpc.Client

	// LocalAddr is the address of the local RPC server.
	LocalAddr string
	// LocalRpc is the local RPC server, used by the Supervisor to connect.
	LocalRpc *rpc.Server

	// PublicAddr is the address of the public RPC server.
	PublicAddr string
	// PublicRpc is the public RPC server, used by the Client to connect.
	PublicRpc *rpc.Server
}

// NewWorker initializes a new Worker instance and returns it, or an error if
// validation fails.
func NewWorker(ctx context.Context, kind string, workerStruct am.Schema,
	stateNames am.S, opts *WorkerOpts,
) (*Worker, error) {
	// validate
	if kind == "" {
		return nil, errors.New("worker: kind required")
	}
	if stateNames == nil {
		return nil, errors.New("worker: stateNames required")
	}
	if workerStruct == nil {
		return nil, errors.New("worker: workerStruct required")
	}
	if opts == nil {
		opts = &WorkerOpts{}
	}

	name := fmt.Sprintf("%s-%s-%s", kind, utils.Hostname(), utils.RandId(6))

	w := &Worker{
		ConnTimeout:     5 * time.Second,
		DeliveryTimeout: 5 * time.Second,
		Name:            name,
		Kind:            kind,
	}

	if amhelp.IsDebug() {
		// increase timeouts using context.WithTimeout directly
		w.DeliveryTimeout = 10 * w.DeliveryTimeout
	}

	mach, err := am.NewCommon(ctx, "nw-"+w.Name, workerStruct, stateNames, w,
		opts.Parent, &am.Opts{Tags: []string{"node-worker"}})
	if err != nil {
		return nil, err
	}

	mach.SemLogger().SetArgsMapper(amhelp.LogArgsMapper)
	w.Mach = mach
	_ = amhelp.MachDebugEnv(mach)

	// check base states
	err = amhelp.Implements(mach.StateNames(), ssW.Names())
	if err != nil {
		err := fmt.Errorf(
			"client has to implement am/node/states/WorkerStates: %w", err,
		)
		return nil, err
	}

	return w, nil
}

// ///// ///// /////
var _ = ssW.ErrNetwork

// ///// HANDLERS

// ///// ///// /////

func (w *Worker) ErrNetworkState(e *am.Event) {
	// TODO handle RPC errors
}

var _ = ssW.Start

func (w *Worker) StartEnter(e *am.Event) bool {
	a := am.ParseArgs[A](e.Args)
	return a.LocalAddr != ""
}

var _ = ssW.Start

func (w *Worker) StartState(e *am.Event) {
	var err error
	ctx := w.Mach.NewStateCtx(ssW.Start)
	args := am.ParseArgs[A](e.Args)
	w.BootAddr = args.LocalAddr

	// local RPC
	opts := &rpc.ServerOpts{
		Parent: w.Mach,
	}
	w.LocalRpc, err = rpc.NewServer(ctx, "localhost:0", "nw-loc-"+w.Name, w.Mach,
		opts)
	if err != nil {
		AddErrRpc(e, w.Mach, err, nil)
		return
	}
	w.LocalRpc.DeliveryTimeout = w.DeliveryTimeout
	// bind to Ready state
	_, err1 := rpc.BindServer(w.LocalRpc.Mach, w.Mach, ssW.LocalRpcReady,
		ssW.SuperConnected)
	// bind to err
	_, err2 := ampipe.BindErr(w.LocalRpc.Mach, w.Mach, ssW.ErrSupervisor)
	err = errors.Join(err1, err2)
	if err != nil {
		w.Mach.AddErr(err, nil)
		return
	}

	// public RPC
	opts = &rpc.ServerOpts{
		Parent: w.Mach,
	}
	w.PublicRpc, err = rpc.NewServer(ctx, "0.0.0.0:0", "nw-pub-"+w.Name,
		w.Mach, opts)
	if err != nil {
		AddErrRpc(e, w.Mach, err, nil)
		return
	}
	w.PublicRpc.DeliveryTimeout = w.DeliveryTimeout
	// bind to Ready state
	_, err1 = rpc.BindServer(w.PublicRpc.Mach, w.Mach, ssW.PublicRpcReady,
		ssW.ClientConnected)
	// bind to err
	_, err2 = ampipe.BindErr(w.PublicRpc.Mach, w.Mach, ssW.ErrClient)
	err = errors.Join(err1, err2)
	if err != nil {
		w.Mach.AddErr(err, nil)
		return
	}

	// start
	if w.LocalRpc.Start(e) != am.Executed {
		AddErrRpc(e, w.Mach, nil, nil)
		return
	}
	if w.PublicRpc.Start(e) != am.Executed {
		AddErrRpc(e, w.Mach, nil, nil)
		return
	}
}

var _ = ssW.Start

func (w *Worker) StartEnd(e *am.Event) {
	args := am.ParseArgs[A](e.Args)

	if w.PublicRpc != nil {
		w.PublicRpc.Stop(e, true)
	}
	if w.LocalRpc != nil {
		w.LocalRpc.Stop(e, true)
	}
	if w.BootRpc != nil {
		// TODO ctx
		go w.BootRpc.Stop(context.TODO(), e, true)
	}
	if args.Dispose {
		w.Mach.Dispose()
	}
}

var _ = ssW.LocalRpcReady

func (w *Worker) LocalRpcReadyState(e *am.Event) {
	w.LocalAddr = w.LocalRpc.Addr
}

var _ = ssW.PublicRpcReady

func (w *Worker) PublicRpcReadyState(e *am.Event) {
	w.PublicAddr = w.PublicRpc.Addr
}

var _ = ssW.RpcReady

func (w *Worker) RpcReadyState(e *am.Event) {
	var err error
	ctx := w.Mach.NewStateCtx(ssW.RpcReady)
	w.Mach.EvAdd1(e, ssW.Ready, nil)

	// connect to the bootstrap machine
	opts := &rpc.ClientOpts{Parent: w.Mach}
	w.BootRpc, err = rpc.NewClient(ctx, w.BootAddr, "nw-"+w.Name,
		states.BootstrapSchema, opts)
	if err != nil {
		AddErrRpc(e, w.Mach, err, nil)
		return
	}
	_, err = ampipe.BindErr(w.BootRpc.Mach, w.Mach, "")
	if err != nil {
		AddErrRpc(e, w.Mach, err, nil)
		return
	}
	w.BootRpc.Start(e)

	// unblock
	go func() {
		// wait for the bootstrap client to be ready
		err := amhelp.WaitForAll(ctx, w.ConnTimeout,
			w.BootRpc.Mach.When1(ssrpc.ClientStates.Ready, nil))
		if ctx.Err() != nil {
			return // expired
		}
		if err != nil {
			AddErrRpc(e, w.Mach, err, nil)
			return
		}

		// pass the local port to [bootstrap.WorkerAddState] via RPC
		w.BootRpc.NetMach.EvAdd1(e, ssB.WorkerAddr, Pass(&ARpc{
			LocalAddr:  w.LocalAddr,
			PublicAddr: w.PublicAddr,
			Id:         w.Mach.Id(),
		}))
		w.Mach.Log("Passed the local port to the bootstrap machine")
		// dispose
		go w.BootRpc.Stop(w.Mach.Context(), e, true)
	}()
}

var _ = ssW.Healthcheck

func (w *Worker) HealthcheckState(e *am.Event) {
	w.Mach.Remove1(ssW.Healthcheck, nil)
}

var _ = ssW.ServeClient

func (w *Worker) ServeClientEnter(e *am.Event) bool {
	a := am.ParseArgs[ARpc](e.Args)
	return a != nil && a.Id != ""
}

var _ = ssW.ServeClient

func (w *Worker) ServeClientState(e *am.Event) {
	w.Mach.Remove1(ssW.ServeClient, nil)

	args := am.ParseArgs[ARpc](e.Args)
	w.AcceptClient = args.Id
	w.PublicRpc.AllowedMachIds.Store(&[]string{w.AcceptClient})
}

var _ = ssW.ClientSendPayload

func (w *Worker) ClientSendPayloadEnter(e *am.Event) bool {
	a := am.ParseArgs[rpc.AServerPayload](e.Args)
	return a != nil && a.Name != "" && a.Payload != nil
}

func (w *Worker) ClientSendPayloadState(e *am.Event) {
	w.Mach.Remove1(ssW.ClientSendPayload, nil)

	args := am.ParseArgs[rpc.AServerPayload](e.Args)
	ctx := w.Mach.NewStateCtx(ssW.Start)

	// unblock
	go func() {
		ctx, cancel := context.WithTimeout(ctx, w.DeliveryTimeout)
		defer cancel()

		if err := w.PublicRpc.SendPayload(ctx, e, args.Payload); err != nil {
			AddErrRpc(e, w.Mach, err, nil)
		}
	}()
}

// ///// ///// /////

// ///// METHODS

// ///// ///// /////

// Start connects the worker to the bootstrap RPC.
func (w *Worker) Start(bootAddr string) am.Result {
	return w.Mach.Add1(ssW.Start, Pass(&A{LocalAddr: bootAddr}))
}

// Stop halts the worker's state machine and optionally disposes of its
// resources based on the dispose flag.
func (w *Worker) Stop(dispose bool) {
	w.Mach.Remove1(ssW.Start, Pass(&A{Dispose: dispose}))
}

// ///// ///// /////

// ///// MISC

// ///// ///// /////

type WorkerOpts struct {
	// Parent is a parent state machine for a new Worker state machine. See
	// [am.Opts].
	Parent am.Api
	// TODO
	Tags []string
}
