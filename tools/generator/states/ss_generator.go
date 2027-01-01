package states

import (
	am "github.com/pancsta/asyncmachine-go/pkg/machine"
	. "github.com/pancsta/asyncmachine-go/pkg/states/global"
)

// GeneratorStatesDef contains all the states of the Generator state machine.
type GeneratorStatesDef struct {
	*am.StatesBase

	// pkg/states
	InheritBasic     string
	InheritConnected string
	InheritDisposed  string

	// pkg/*
	InheritRpcStateSource string
	InheritNodeWorker     string
	InheritCluster        string

	// rest
	Inherit         string
	GroupsLocal     string
	GroupsInherited string
	Groups          string
}

// GeneratorGroupsDef contains all the state groups of the Generator state
// machine.
type GeneratorGroupsDef struct {
	Inherit S
}

// GeneratorSchema represents all relations and properties of GeneratorStates.
var GeneratorSchema = am.Schema{
	ssG.InheritBasic:     {},
	ssG.InheritConnected: {Add: S{ssG.GroupsInherited}},
	ssG.InheritDisposed:  {},

	ssG.InheritRpcStateSource: {},
	ssG.InheritNodeWorker: {
		Add:    S{ssG.GroupsInherited},
		Remove: S{ssG.InheritRpcStateSource},
	},
	ssG.InheritCluster: {
		Add: S{ssG.GroupsInherited},
	},

	ssG.Inherit:         {Auto: true},
	ssG.GroupsLocal:     {},
	ssG.GroupsInherited: {},
	ssG.Groups:          {Auto: true},
}

// EXPORTS AND GROUPS

var (
	ssG = am.NewStates(GeneratorStatesDef{})
	sgG = am.NewStateGroups(GeneratorGroupsDef{
		Inherit: S{ssG.InheritBasic, ssG.InheritConnected,
			ssG.InheritRpcStateSource, ssG.InheritNodeWorker, ssG.InheritCluster,
			ssG.InheritDisposed},
	})

	// GeneratorStates contains all the states for the Generator machine.
	GeneratorStates = ssG
	// GeneratorGroups contains all the state groups for the Generator machine.
	GeneratorGroups = sgG
)
