// Package main is an aRPC client dialing via a userspace WireGuard endpoint.
package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"math/rand"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/pancsta/asyncmachine-go/examples/arpc/states"
	amhelp "github.com/pancsta/asyncmachine-go/pkg/helpers"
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
			"aRPC server addr on the WireGuard network")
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
		Name: "arpc-wg-client",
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

	// dial via the tunnel, without WebSocket tunnels
	client, err := arpc.NewClient(ctx, *addr, "arpc-wg-client",
		states.ExampleSchema, &arpc.ClientOpts{
			Dial: r.Dial,
		})
	if err != nil {
		log.Fatal(err)
	}
	client.Start(nil)
	defer client.Stop(nil, nil, true)

	err = amhelp.WaitForAll(ctx, 10*time.Second,
		client.Mach.When1(ssrpc.ClientStates.Ready, ctx))
	if err != nil {
		log.Fatal(err)
	}
	fmt.Printf("connected to aRPC %s (WireGuard)\n", *addr)

	// mutate the remote machine
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			fmt.Println("bye")
			return
		case <-ticker.C:
			switch rand.Intn(3) {
			case 0:
				client.NetMach.Add1(ss.Foo, nil)
			case 1:
				client.NetMach.Add1(ss.Bar, nil)
			case 2:
				client.NetMach.Add1(ss.Baz, nil)
			}
		}
	}
}
