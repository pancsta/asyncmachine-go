// Package main is an aRPC server listening on a userspace WireGuard endpoint.
package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/pancsta/asyncmachine-go/examples/arpc/states"
	amhelp "github.com/pancsta/asyncmachine-go/pkg/helpers"
	am "github.com/pancsta/asyncmachine-go/pkg/machine"
	arpc "github.com/pancsta/asyncmachine-go/pkg/rpc"
	ssrpc "github.com/pancsta/asyncmachine-go/pkg/rpc/states"
	amrelay "github.com/pancsta/asyncmachine-go/tools/relay"
	amrelayt "github.com/pancsta/asyncmachine-go/tools/relay/types"
)

var ss = states.ExampleStates

func main() {
	var (
		wgConf = flag.String("wg", "", "WireGuard config file (wg-quick format)")
		addr   = flag.String("addr", "10.77.77.1:8090",
			"aRPC listen addr on the WireGuard interface")
	)
	flag.Parse()

	ctx, cancel := signal.NotifyContext(
		context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer cancel()

	if *wgConf == "" {
		log.Fatal("--wg is required")
	}

	// a full am-relay instance with a userspace WireGuard endpoint
	r, err := amrelay.New(ctx, amrelayt.CliArgs{
		Name: "arpc-wg-server",
		Wg: &amrelayt.ArgsWireGuard{
			ConfigFiles: []string{*wgConf},
		},
		Output: func(format string, v ...any) {
			log.Printf(strings.TrimRight(format, "\n"), v...)
		},
	})
	if err != nil {
		log.Fatal(err)
	}
	r.Start(nil)
	defer amhelp.Dispose(r.Mach)

	// state source
	src, err := am.NewCommon(ctx, "arpc-wg-src", states.ExampleSchema,
		ss.Names(), &handlers{}, nil, nil)
	if err != nil {
		log.Fatal(err)
	}
	defer src.Dispose()

	// listen inside the tunnel
	ln, err := r.Listen(ctx, "tcp", *addr)
	if err != nil {
		log.Fatal(err)
	}

	// aRPC server on the tunneled listener
	srv, err := arpc.NewServer(ctx, "", "arpc-wg", src, nil)
	if err != nil {
		log.Fatal(err)
	}
	srv.Listener.Store(&ln)
	srv.Start(nil)
	defer srv.Stop(nil, true)

	err = amhelp.WaitForAll(ctx, 5*time.Second,
		srv.Mach.When1(ssrpc.ServerStates.RpcReady, ctx))
	if err != nil {
		log.Fatal(err)
	}
	fmt.Printf("aRPC server listening on %s (WireGuard)\n", *addr)

	<-ctx.Done()
	fmt.Println("bye")
}

type handlers struct {
	*am.ExceptionHandler
}

var _ = ss.Foo

func (h *handlers) FooState(e *am.Event) {
	fmt.Println("FooState")
}

var _ = ss.Bar

func (h *handlers) BarState(e *am.Event) {
	fmt.Println("BarState")
}

var _ = ss.Baz

func (h *handlers) BazState(e *am.Event) {
	fmt.Println("BazState")
}
