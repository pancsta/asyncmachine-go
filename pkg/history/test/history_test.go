package test

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	amhist "github.com/pancsta/asyncmachine-go/pkg/history"
	am "github.com/pancsta/asyncmachine-go/pkg/machine"
	amss "github.com/pancsta/asyncmachine-go/pkg/states"
)

func TestTrack(t *testing.T) {
	// configs
	rounds := 50
	onErr := func(err error) {
		t.Error(err)
	}
	cfg := amhist.Config{
		TrackedStates: am.S{ss.Start},
	}

	// init machine and history
	ctx := context.Background()
	mach := am.New(ctx, amss.BasicSchema, &am.Opts{Id: "MyMach1"})
	mem, err := amhist.NewMemory(ctx, nil, mach, cfg, onErr)
	require.NoError(t, err)
	defer func() {
		require.NoError(t, mem.Dispose())
	}()

	// common test
	AssertBasics(t, mem, rounds)
}

func TestTrackMany(t *testing.T) {
	// configs
	onErr := func(err error) {
		t.Error(err)
	}
	cfg := amhist.Config{
		TrackedStates: am.S{ss.Start},
		MaxRecords:    10e6,
	}

	// init machine and history
	ctx := context.Background()
	mach := am.New(ctx, amss.BasicSchema, &am.Opts{Id: "MyMach1"})
	mem, err := amhist.NewMemory(ctx, nil, mach, cfg, onErr)
	require.NoError(t, err)
	defer func() {
		require.NoError(t, mem.Dispose())
	}()

	// common test
	rounds := 50_000
	AssertBasics(t, mem, rounds)
}

func TestLatestStates(t *testing.T) {
	// configs
	onErr := func(err error) {
		t.Error(err)
	}
	cfg := amhist.Config{
		TrackedStates: am.S{ss.Start, ss.Heartbeat},
	}

	// init machine and history
	ctx := context.Background()
	mach := am.New(ctx, amss.BasicSchema, &am.Opts{Id: "MyMach1"})
	mem, err := amhist.NewMemory(ctx, nil, mach, cfg, onErr)
	require.NoError(t, err)
	defer func() {
		require.NoError(t, mem.Dispose())
	}()

	// common test
	AssertLatestStates(t, mem)
}

func TestStateChain(t *testing.T) {
	onErr := func(err error) {
		t.Error(err)
	}
	cfg := amhist.Config{
		TrackedStates: ss.Names(),
	}

	ctx := context.Background()
	mach := am.New(ctx, amss.BasicSchema, &am.Opts{Id: "MyMach-StatChain"})
	mem, err := amhist.NewMemory(ctx, nil, mach, cfg, onErr)
	require.NoError(t, err)
	defer func() {
		require.NoError(t, mem.Dispose())
	}()

	AssertStateChain(t, mem)
}

func TestStateChainRepeatNil(t *testing.T) {
	ctx := context.Background()
	onErr := func(err error) {
		t.Error(err)
	}
	cfg := amhist.Config{
		TrackedStates: am.S{ss.Start},
	}

	mach := am.New(ctx, amss.BasicSchema, &am.Opts{Id: "MyMach-ChainRepeat"})
	mem, err := amhist.NewMemory(ctx, nil, mach, cfg, onErr)
	require.NoError(t, err)
	defer func() {
		require.NoError(t, mem.Dispose())
	}()

	for range 5 {
		mach.Add1(ss.Start, nil)
		mach.Remove1(ss.Start, nil)
	}
	require.NoError(t, mem.Sync(ctx))

	chain := am.S{ss.Start, ss.Start, ss.Start, ss.Start, ss.Start}
	require.True(t, mem.WasStateChain(ctx, chain, &amhist.OptsStateChain{
		StepTimeouts: "5 * nil",
	}))
	require.False(t, mem.WasStateChain(ctx, chain, &amhist.OptsStateChain{
		StepTimeouts: "4 * nil",
	}))
}

func TestStateChainHeartbeatTimeout(t *testing.T) {
	ctx := context.Background()
	onErr := func(err error) {
		t.Error(err)
	}
	cfg := amhist.Config{
		TrackedStates: am.S{ss.Start, ss.Ready, ss.Heartbeat},
	}

	mach := am.New(ctx, amss.BasicSchema, &am.Opts{Id: "MyMach-ChainTimeout"})
	mem, err := amhist.NewMemory(ctx, nil, mach, cfg, onErr)
	require.NoError(t, err)
	defer func() {
		require.NoError(t, mem.Dispose())
	}()

	// 40 Heartbeat ticks = 20 Heartbeats between Start and Ready
	mach.Add1(ss.Start, nil)
	for range 40 {
		mach.Toggle1(ss.Heartbeat, nil)
	}
	mach.Add1(ss.Ready, nil)
	require.NoError(t, mem.Sync(ctx))

	chain := am.S{ss.Start, ss.Ready}
	require.True(t, mem.WasStateChain(ctx, chain, &amhist.OptsStateChain{
		StepTimeouts: "nil (Heartbeat <= 40)",
	}))
	require.False(t, mem.WasStateChain(ctx, chain, &amhist.OptsStateChain{
		StepTimeouts: "nil (Heartbeat <= 39)",
	}))
}
