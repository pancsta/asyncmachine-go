package main

import (
	"github.com/pancsta/asyncmachine-go/pkg/rpc"
	ss "github.com/pancsta/asyncmachine-go/pkg/rpc/states"
	"github.com/pancsta/asyncmachine-go/tools/generator"
)

func main() {
	clientMutations, err := generator.ExtractStateMutations(
		".", "Client", ss.ClientStates.Names())
	if err != nil {
		panic(err)
	}
	serverMutations, err := generator.ExtractStateMutations(
		".", "Server", ss.ServerStates.Names())
	if err != nil {
		panic(err)
	}

	err = generator.WriteHandlers(
		generator.GenHandlers("rpc", nil,
			generator.Handlers{
				States:    ss.ClientStates.Names(),
				Handlers:  &rpc.Client{},
				Mutations: clientMutations,
			},
			generator.Handlers{
				States:    ss.ServerStates.Names(),
				Handlers:  &rpc.Server{},
				Mutations: serverMutations,
			},
		))
	if err != nil {
		panic(err)
	}
}
