package generator

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	am "github.com/pancsta/asyncmachine-go/pkg/machine"
	ssrpc "github.com/pancsta/asyncmachine-go/pkg/rpc/states"
)

func TestExtractStateMutations(t *testing.T) {
	states := ssrpc.ClientStates.Names()
	mutations, err := ExtractStateMutations("../../pkg/rpc", "Client", states)
	require.NoError(t, err)

	// multiple targets from a single handler
	assert.ElementsMatch(t, am.S{"Connected", "Disconnected"},
		mutations.Add["Connecting"])

	// error mutations add Exception
	assert.Contains(t, mutations.Add["ServerPayload"], am.StateException)
	// the Consumer mutation must not leak into the Client mutations
	assert.NotContains(t, mutations.Add["ServerPayload"], "ServerPayload")

	// removals
	assert.Contains(t, mutations.Remove["RetryingConn"], am.StateException)

	// only states from this machine
	for source, targets := range mutations.Add {
		assert.Contains(t, states, source)
		for _, target := range targets {
			assert.Contains(t, states, target)
		}
	}
	for source, targets := range mutations.Remove {
		assert.Contains(t, states, source)
		for _, target := range targets {
			assert.Contains(t, states, target)
		}
	}
}
