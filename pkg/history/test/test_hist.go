package test

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	amhist "github.com/pancsta/asyncmachine-go/pkg/history"
	am "github.com/pancsta/asyncmachine-go/pkg/machine"
	amss "github.com/pancsta/asyncmachine-go/pkg/states"
)

var ss = amss.BasicStates

func AssertBasics(t *testing.T, mem amhist.MemoryApi, rounds int) {

	ctx := context.Background()
	mach := mem.Machine()
	start := time.Now()

	// validate
	require.True(t, mach.Has(ss.Names()), "Machine has to implement BasicStates")
	require.True(t, mem.IsTracked1(ss.Start), "Start should be tracked")
	require.False(t, mem.IsTracked1(ss.Ready), "Ready should not be tracked")

	t.Logf("rounds: %d", rounds)

	// mutate
	for range rounds {
		mach.Toggle1(ss.Start, nil)
	}

	t.Logf("mach: %s", time.Since(start))

	require.NoError(t, mem.Sync(ctx))

	// canceled ctx is honored
	cancelCtx, cancel := context.WithCancel(ctx)
	cancel()
	require.ErrorIs(t, mem.Sync(cancelCtx), context.Canceled)

	t.Logf("db: %s", time.Since(start))

	// check conditions
	now := time.Now().UTC()
	require.True(t, mem.ActivatedBetween(ctx, ss.Start, start.UTC(), now),
		"Start was activated")
	require.False(t, mem.ActivatedBetween(ctx, ss.Ready, start.UTC(), now),
		"Ready isn't tracked")

	// machine record
	machRec := mem.MachineRecord()
	require.NotNil(t, machRec, "Machine record is not nil")

	// many rows, no condition
	latest, err := mem.FindLatest(ctx, false, 25, amhist.Query{})
	// sum := []int{}
	// for _, r := range latest {
	// 	sum = append(sum, int(r.Time.MTimeSum))
	// }
	// print(sum)
	require.NoError(t, err)
	require.Len(t, latest, 25, "25 rows returned")
	require.Equal(t, int(machRec.NextId)-24, int(latest[23].Time.MTimeSum),
		"time sum matches")
	require.Equal(t, int(machRec.NextId)-25, int(latest[24].Time.MTimeSum),
		"time sum matches")

	// latest state queries
	require.Equal(t, ss.Start, mem.LatestActivated(ctx, ss.Start),
		"Start was activated last")
	require.Equal(t, ss.Start, mem.LatestDeactivated(ctx, ss.Start),
		"Start was deactivated last")
	require.Empty(t, mem.LatestActivated(ctx), "no states passed")
	require.Empty(t, mem.LatestActivated(ctx, ss.Ready), "Ready isn't tracked")

	t.Logf("query: %s", time.Since(start))
}

// AssertLatestStates tests the latest state queries with multiple tracked
// states. The memory needs to track the Start and Heartbeat states.
func AssertLatestStates(t *testing.T, mem amhist.MemoryApi) {
	ctx := context.Background()
	mach := mem.Machine()

	// activate Heartbeat first, then Start
	mach.Add1(ss.Heartbeat, nil)
	mach.Add1(ss.Start, nil)
	require.NoError(t, mem.Sync(ctx))

	require.Equal(t, ss.Start, mem.LatestActivated(ctx, ss.Start, ss.Heartbeat),
		"Start was activated after Heartbeat")
	require.Equal(t, ss.Start, mem.LatestActivated(ctx, ss.Heartbeat, ss.Start),
		"argument order is irrelevant")

	// deactivate Start first, then Heartbeat
	mach.Remove1(ss.Start, nil)
	mach.Remove1(ss.Heartbeat, nil)
	require.NoError(t, mem.Sync(ctx))

	require.Equal(t, ss.Heartbeat,
		mem.LatestDeactivated(ctx, ss.Start, ss.Heartbeat),
		"Heartbeat was deactivated after Start")
}

// AssertStateChain tests ordered and same-time state chain queries. The memory
// needs to track states from BasicStates.
func AssertStateChain(t *testing.T, mem amhist.MemoryApi) {
	ctx := context.Background()
	mach := mem.Machine()

	// activate Start, then Heartbeat + Healthcheck together, then Ready
	mach.Add1(ss.Start, nil)
	mach.Add(am.S{ss.Heartbeat, ss.Healthcheck}, nil)
	mach.Add1(ss.Ready, nil)
	require.NoError(t, mem.Sync(ctx))

	chain := am.S{
		ss.Start,
		am.ActiveNow(am.S{ss.Heartbeat, ss.Healthcheck}),
		ss.Ready,
	}
	check := func(
		ch am.S, tail bool, timeouts string,
	) bool {
		return mem.WasStateChain(ctx, ch, &amhist.OptsStateChain{
			StepTimeouts:    timeouts,
			TailIsActiveNow: tail,
		})
	}
	require.True(t, check(chain, false, ""))
	require.True(t, check(chain, true, ""))
	require.True(t, check(chain, false, "3 * nil"))

	// per-step timeouts: Heartbeat tick diff between step 0 and step 1 is 1
	timeout := "nil (Heartbeat <= 1) nil"
	require.True(t, check(chain, false, timeout))
	require.True(t, check(chain, false,
		"nil (Heartbeat <= 1 AND Start <= 0) nil"))
	require.True(t, check(chain, false,
		"nil (Heartbeat + Start <= 2) nil"))
	require.True(t, check(chain, false, "2 * nil (Heartbeat <= 1)"))
	require.False(t, check(chain, false, "nil (Heartbeat <= 0) nil"))
	require.True(t, check(chain, false,
		"nil (Heartbeat <= 1) (Heartbeat <= 0)"))

	// MTimeSum bounds: matched records have sums 1, 3, 4
	bounds := func(min, max uint64) bool {
		return mem.WasStateChain(ctx, chain, &amhist.OptsStateChain{
			MTimeSumMin: min,
			MTimeSumMax: max,
		})
	}
	require.True(t, bounds(1, 4))
	require.False(t, bounds(2, 4))
	require.False(t, bounds(1, 3))

	// invalid timeouts
	badTimeouts := []string{
		"(Heartbeat <= 1) nil nil",
		"nil nil",
		"nil",
		"5 * nil",
		"nil Heartbeat <= 1 nil",
		"nil (Heartbeat <= ) nil",
		"nil (Heartbeat <= 1 nil",
		"nil 0 * nil nil",
		"nil foo * nil nil",
		"nil (Heartbeat <= 1) nil extra",
	}
	for _, bad := range badTimeouts {
		require.False(t, check(chain, false, bad), "timeout: %s", bad)
	}
	cancelCtx, cancel := context.WithCancel(ctx)
	cancel()
	require.False(t, mem.WasStateChain(cancelCtx, chain, nil))

	// wrong order
	require.False(t, check(am.S{ss.Ready, ss.Start}, false, ""))
	// same-time group split into separate steps
	require.False(t, check(am.S{
		ss.Start, ss.Heartbeat, ss.Healthcheck, ss.Ready,
	}, false, ""))

	// tail not active anymore
	mach.Remove1(ss.Ready, nil)
	require.NoError(t, mem.Sync(ctx))
	require.True(t, check(chain, false, ""))
	require.False(t, check(chain, true, ""))
	require.True(t, check(chain, false, timeout))

	// invalid chains
	require.False(t, check(nil, false, ""))
	require.False(t, check(am.S{ss.Start, "Unknown"}, false, ""))
}

func AssertGc(t *testing.T, mem amhist.MemoryApi, rounds int) {
	ctx := context.Background()

	// GC
	all, err := mem.FindLatest(ctx, false, mem.Config().MaxRecords*2,
		amhist.Query{})
	require.NoError(t, err)
	require.LessOrEqual(t, len(all), mem.Config().MaxRecords,
		"max records respected")
}

// TODO test resume
// TODO test schema
// TODO test parallel tracking
// TODO test rpc tracking in /pkg/rpc
// TODO test double tracking
// TODO test config
// TODO test restore
// TODO test transition
// TODO test transition queries
