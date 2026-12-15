// Package states contains a stateful schema-v2 for Visualizer.
// Bootstrapped with am-gen. Edit manually or re-gen & merge.
package states

import (
	am "github.com/pancsta/asyncmachine-go/pkg/machine"
	ss "github.com/pancsta/asyncmachine-go/pkg/states"

	// . "github.com/pancsta/asyncmachine-go/pkg/states/global"
	ssdbg "github.com/pancsta/asyncmachine-go/tools/debugger/states"
)

// VisualizerStatesDef contains all the states of the Visualizer state machine.
type VisualizerStatesDef struct {
	*am.StatesBase

	// ImportingData imports a telemetry dump.
	ImportingData string
	// DataImported is cleared by the next import.
	DataImported string
	// ImportingSchema imports a schema.
	ImportingSchema string
	// SchemaImported is cleared by the next import.
	SchemaImported string

	// RenderingMach keeps a single machine rendered to SVG (all or a subset of
	// states).
	RenderingMach string

	// ErrImporting is an import error.
	ErrImporting string

	// inherit from BasicStatesDef
	*ss.BasicStatesDef
	// inherit from DisposedStatesDef
	*ss.DisposedStatesDef
	// inherit from [ssdbg.ServerStatesDef]
	*ssdbg.ServerStatesDef
}

// VisualizerGroupsDef contains all the state groups Visualizer state machine.
type VisualizerGroupsDef struct{}

// VisualizerSchema represents all relations and properties of VisualizerStates.
var VisualizerSchema = ss.BasicSchema.Merge(
	// inherit from DisposedStruct
	ss.DisposedSchema,
	// inherit from ServerSchema
	ssdbg.ServerSchema,
	am.Schema{
		ssV.ImportingData:   {Remove: am.S{ssV.DataImported}},
		ssV.DataImported:    {Remove: am.S{ssV.ImportingData}},
		ssV.ImportingSchema: {Remove: am.S{ssV.SchemaImported}},
		ssV.SchemaImported:  {Remove: am.S{ssV.ImportingSchema}},

		ssV.RenderingMach: {
			Require: am.S{ssV.Start},
		},

		ssV.ErrImporting: {
			Multi:   true,
			Add:     am.S{am.StateException},
			Require: am.S{am.StateException},
			Remove:  am.S{ssV.ImportingData, ssV.ImportingSchema},
		},
	})

// EXPORTS AND GROUPS

var (
	ssV = am.NewStates(VisualizerStatesDef{})
	sgV = am.NewStateGroups(VisualizerGroupsDef{})

	// VisualizerStates contains all the states for the Visualizer machine.
	VisualizerStates = ssV
	// VisualizerGroups contains all the state groups for the Visualizer machine.
	VisualizerGroups = sgV
)
