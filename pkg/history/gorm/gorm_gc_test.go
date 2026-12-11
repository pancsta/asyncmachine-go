//go:build integration

package gorm

import (
	"context"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	amhist "github.com/pancsta/asyncmachine-go/pkg/history"
	am "github.com/pancsta/asyncmachine-go/pkg/machine"
	amss "github.com/pancsta/asyncmachine-go/pkg/states"
)

// TestGormGc checks that history GC respects the time->tick foreign key, ie
// removes ticks before the times they reference.
func TestGormGc(t *testing.T) {
	os.Remove(t.Name() + ".sqlite")
	const maxRecords = 5

	// collect async GC errors
	var errMx sync.Mutex
	var errs []error
	onErr := func(err error) {
		errMx.Lock()
		defer errMx.Unlock()
		errs = append(errs, err)
	}

	ctx := context.Background()
	db, _, err := NewDb(t.Name(), false)
	require.NoError(t, err)

	mach := am.New(ctx, amss.BasicSchema, &am.Opts{Id: "GcMach"})
	mem, err := NewMemory(ctx, db, mach, Config{
		BaseConfig: amhist.BaseConfig{
			TrackedStates: am.S{ss.Start},
			MaxRecords:    maxRecords,
		},
		QueueBatch: 2,
	}, onErr)
	require.NoError(t, err)
	defer func() {
		require.NoError(t, mem.Dispose())
	}()

	// generate more records than the retention limit
	for range 40 {
		mach.Add1(ss.Start, nil)
		mach.Remove1(ss.Start, nil)
	}
	require.NoError(t, mem.Sync(ctx))

	// trigger GC explicitly and wait for it
	require.Eventually(t, func() bool {
		if mem.GcInProgress.Load() {
			return false
		}
		mem.checkGc()

		return mem.GcInProgress.Load()
	}, 5*time.Second, 10*time.Millisecond)
	require.Eventually(t, func() bool {
		return !mem.GcInProgress.Load()
	}, 5*time.Second, 10*time.Millisecond)

	// no GC errors
	errMx.Lock()
	require.Empty(t, errs)
	errMx.Unlock()

	// times and their ticks are in sync
	var times, ticks int64
	require.NoError(t, db.Table("times").Count(&times).Error)
	require.NoError(t, db.Table("ticks").Count(&ticks).Error)
	require.LessOrEqual(t, times, int64(maxRecords))
	require.Positive(t, times)
	require.Equal(t, times, ticks)

	// no dangling foreign keys
	var fkViolations []map[string]any
	require.NoError(t, db.Raw("PRAGMA foreign_key_check").
		Scan(&fkViolations).Error)
	require.Empty(t, fkViolations)
}
