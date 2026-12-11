package relay

import (
	"context"
	"encoding/gob"
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/andybalholm/brotli"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/datatypes"

	amhistgorm "github.com/pancsta/asyncmachine-go/pkg/history/gorm"
	am "github.com/pancsta/asyncmachine-go/pkg/machine"
	"github.com/pancsta/asyncmachine-go/tools/debugger/server"
	"github.com/pancsta/asyncmachine-go/tools/relay/types"
)

func TestConvertHistoryToDbg(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "history.sqlite")
	db, sqlDb, err := amhistgorm.OpenDb(dbPath, false)
	require.NoError(t, err)
	defer sqlDb.Close()
	require.NoError(t, amhistgorm.Migrate(db))

	stateNames, err := json.Marshal(am.S{"Foo", "Bar"})
	require.NoError(t, err)
	schema, err := json.Marshal(am.Schema{
		"Foo": {Add: am.S{"Bar"}},
		"Bar": {},
	})
	require.NoError(t, err)
	mach := &amhistgorm.Machine{
		MachId:     "mach-1",
		StateNames: datatypes.JSON(stateNames),
		Schema:     datatypes.JSON(schema),
		NextId:     3,
	}
	require.NoError(t, db.Create(mach).Error)
	stateMachineID := strconv.FormatUint(uint64(mach.ID), 10)
	require.NoError(t, db.Create(&[]amhistgorm.State{
		{MachineID: stateMachineID, Index: 0, Name: "Foo"},
		{MachineID: stateMachineID, Index: 1, Name: "Bar"},
	}).Error)

	hTime1 := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	hTime2 := hTime1.Add(time.Second)
	args := datatypes.JSON(`{"reason":"test"}`)
	require.NoError(t, db.Create(&[]amhistgorm.Time{
		{
			ID:           1,
			MachineID:    mach.ID,
			MutType:      am.MutationAdd,
			MTimeTracked: datatypes.JSON(`[1,0]`),
			HTime:        hTime1,
			TxId:         "tx-1",
			TxIsAccepted: true,
			TxCalled:     datatypes.JSON(`[0]`),
			TxQueueLen:   2,
			TxArguments:  &args,
		},
		{
			ID:           2,
			MachineID:    mach.ID,
			MutType:      am.MutationAdd,
			MTimeTracked: datatypes.JSON(`[1,2]`),
			HTime:        hTime2,
			TxId:         "tx-2",
			TxIsAccepted: true,
			TxIsAuto:     true,
			TxCalled:     datatypes.JSON(`[1]`),
			TxExecutedAt: ptr(uint64(7)),
		},
	}).Error)

	outPath := filepath.Join(t.TempDir(), "dump.gob.br")
	require.NoError(t, ConvertHistoryToDbg(ctx, &types.ArgsHistoryToDbg{
		In:  dbPath,
		Out: outPath,
	}))

	f, err := os.Open(outPath)
	require.NoError(t, err)
	defer f.Close()
	var dumps []*server.Exportable
	require.NoError(t, gob.NewDecoder(brotli.NewReader(f)).Decode(&dumps))
	require.Len(t, dumps, 1)

	dump := dumps[0]
	require.NotNil(t, dump.MsgStruct)
	assert.Equal(t, "mach-1", dump.MsgStruct.ID)
	assert.Equal(t, am.S{"Foo", "Bar"}, dump.MsgStruct.StatesIndex)
	assert.Len(t, dump.MsgStruct.States, 2)
	require.Len(t, dump.MsgTxs, 2)

	// parse like tools/debugger does on import
	client := server.NewClient("test", dump.MsgStruct)
	assert.Equal(t, am.S{"Foo", "Bar"},
		client.MsgSchemaParsed.Groups["all"])

	tx1 := dump.MsgTxs[0]
	assert.Equal(t, "mach-1", tx1.MachineID)
	assert.Equal(t, "tx-1", tx1.ID)
	assert.Equal(t, am.Time{1, 0}, tx1.Clocks)
	assert.Equal(t, []int{0}, tx1.CalledStatesIdxs)
	assert.Equal(t, 2, tx1.Queue)
	assert.Equal(t, map[string]string{"reason": "test"}, tx1.Args)
	assert.True(t, tx1.Accepted)
	require.NotNil(t, tx1.Time)
	assert.Equal(t, hTime1, *tx1.Time)

	tx2 := dump.MsgTxs[1]
	assert.Equal(t, "tx-2", tx2.ID)
	assert.Equal(t, am.Time{1, 2}, tx2.Clocks)
	assert.Equal(t, []int{1}, tx2.CalledStatesIdxs)
	assert.True(t, tx2.IsAuto)
	assert.Equal(t, hTime2, *tx2.Time)
}

func TestHistoryToDbgStateFallback(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "history.sqlite")
	db, sqlDb, err := amhistgorm.OpenDb(dbPath, false)
	require.NoError(t, err)
	defer sqlDb.Close()
	require.NoError(t, amhistgorm.Migrate(db))

	mach := &amhistgorm.Machine{MachId: "mach-2", NextId: 2}
	require.NoError(t, db.Create(mach).Error)
	stateMachineID := strconv.FormatUint(uint64(mach.ID), 10)
	require.NoError(t, db.Create(&[]amhistgorm.State{
		{MachineID: stateMachineID, Index: 1, Name: "Bar"},
		{MachineID: stateMachineID, Index: 0, Name: "Foo"},
	}).Error)
	require.NoError(t, db.Create(&amhistgorm.Time{
		ID:           1,
		MachineID:    mach.ID,
		MTimeTracked: datatypes.JSON(`[1]`),
		HTime:        time.Now().UTC(),
		TxId:         "tx-1",
	}).Error)

	outPath := filepath.Join(t.TempDir(), "dump.gob.br")
	require.NoError(t, ConvertHistoryToDbg(ctx, &types.ArgsHistoryToDbg{
		In:  dbPath,
		Out: outPath,
	}))

	f, err := os.Open(outPath)
	require.NoError(t, err)
	defer f.Close()
	var dumps []*server.Exportable
	require.NoError(t, gob.NewDecoder(brotli.NewReader(f)).Decode(&dumps))
	require.Len(t, dumps, 1)
	assert.Equal(t, am.S{"Foo", "Bar"}, dumps[0].MsgStruct.StatesIndex)
}

func ptr[T any](v T) *T {
	return &v
}
