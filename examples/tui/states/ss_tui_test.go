package states

import (
	"testing"

	ssApp "github.com/pancsta/cview/states"
	"github.com/stretchr/testify/require"
)

// TestTuiSchemaAppStates ensures the TUI machine can drive a cview Application,
// which requires the schema to implement cview/states.AppSchema and the state
// names to include all app states.
func TestTuiSchemaAppStates(t *testing.T) {
	require.True(t, TuiSchema.Implements(ssApp.AppSchema))
	require.True(t, TuiStates.Names().HasN(ssApp.AppStates.Names()))
}
