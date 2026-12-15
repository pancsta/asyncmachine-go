// Package main renders a live SVG diagram of a Foo Bar Baz machine.
package main

import (
	"context"
	"fmt"
	"os/signal"
	"syscall"
	"time"

	"github.com/pancsta/asyncmachine-go/examples/mach_diagram/states"
	amhelp "github.com/pancsta/asyncmachine-go/pkg/helpers"
	amnew "github.com/pancsta/asyncmachine-go/pkg/helpers/new"
	am "github.com/pancsta/asyncmachine-go/pkg/machine"
	ssam "github.com/pancsta/asyncmachine-go/pkg/states"
	"github.com/pancsta/asyncmachine-go/tools/visualizer"
)

var ss = states.States

// Handlers contains the example machine handlers.
type Handlers struct {
	*am.ExceptionHandler
	// DisposedHandlers is initialized by FullMach.
	*ssam.DisposedHandlers
}

func main() {
	ctx, cancel := signal.NotifyContext(
		context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer cancel()

	// connect to a running am-dbg
	amhelp.EnableDebugging(false)

	// example machine
	full, err := amnew.FullMach(amnew.FullMachParams[
		states.StatesDef, states.GroupsDef]{
		Ctx:    ctx,
		Id:     "mach-diagram",
		Schema: states.Schema,
		States: states.States,
		Groups: states.Groups,
	})
	if err != nil {
		panic(err)
	}
	mach := full.Mach
	defer mach.Dispose()

	mach.Add(am.S{ss.Start, ss.Foo, ss.Bar, ss.Baz}, nil)

	// visualizer
	vis, err := visualizer.New(ctx, "mach-diagram")
	if err != nil {
		panic(err)
	}

	// render a live diagram of the machine, every second
	if err := vis.MachToSvg(
		ctx,
		mach,
		states.Groups.Diagram,
		"mach_diagram.svg",
		time.Second,
		visualizer.D2LayoutTala,
	); err != nil {
		panic(err)
	}

	// toggle Exception every second
	go func() {
		ticker := time.NewTicker(time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return // expired
			case <-ticker.C:
				mach.Toggle1(am.StateException, nil)
			}
		}
	}()

	fmt.Println("rendering mach_diagram.svg (Baz + Exception); Ctrl+C to exit")
	<-ctx.Done()
}
