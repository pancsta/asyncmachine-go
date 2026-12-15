package states

import (
	am "github.com/pancsta/asyncmachine-go/pkg/machine"
	ssam "github.com/pancsta/asyncmachine-go/pkg/states"
)

// StatesDef contains all the states of the mach_diagram example.
type StatesDef struct {
	*am.StatesBase

	Foo string
	Bar string
	Baz string

	// inherit from BasicStatesDef
	*ssam.BasicStatesDef
	// inherit from DisposedStatesDef
	*ssam.DisposedStatesDef
}

// GroupsDef contains all the state groups of the mach_diagram example.
type GroupsDef struct {
	// Diagram is the rendered state group.
	Diagram am.S
}

// Schema represents all relations and properties of States.
var Schema = ssam.BasicSchema.Merge(
	// inherit from DisposedSchema
	ssam.DisposedSchema,
	am.Schema{
		ss.Foo: {},
		ss.Bar: {},
		ss.Baz: {},
	})

// EXPORTS AND GROUPS

var (
	ss = am.NewStates(StatesDef{})
	sg = am.NewStateGroups(GroupsDef{
		Diagram: am.S{ss.Baz, am.StateException},
	})

	// States contains all the states for the machine.
	States = ss
	// Groups contains all the state groups for the machine.
	Groups = sg
)
