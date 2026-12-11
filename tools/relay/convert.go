package relay

import (
	"context"
	"encoding/gob"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"

	"github.com/andybalholm/brotli"
	"gorm.io/gorm"

	"github.com/pancsta/asyncmachine-go/internal/utils"
	amhistgorm "github.com/pancsta/asyncmachine-go/pkg/history/gorm"
	am "github.com/pancsta/asyncmachine-go/pkg/machine"
	"github.com/pancsta/asyncmachine-go/pkg/telemetry/dbg"
	"github.com/pancsta/asyncmachine-go/tools/debugger/server"
	"github.com/pancsta/asyncmachine-go/tools/relay/types"
)

// ConvertHistoryToDbg converts a GORM history SQLite DB into an am-dbg dump.
func ConvertHistoryToDbg(
	ctx context.Context, args *types.ArgsHistoryToDbg,
) error {
	if args == nil || args.In == "" || args.Out == "" {
		return fmt.Errorf("--in and --out are required")
	}
	if _, err := os.Stat(args.In); err != nil {
		return fmt.Errorf("reading history db: %w", err)
	}

	db, sqlDb, err := amhistgorm.OpenDb(args.In, false)
	if err != nil {
		return fmt.Errorf("opening history db: %w", err)
	}
	defer sqlDb.Close()

	data, err := historyToDbg(ctx, db)
	if err != nil {
		return err
	}

	return writeDbgDump(args.Out, data)
}

func historyToDbg(
	ctx context.Context, db *gorm.DB,
) ([]*server.Exportable, error) {
	var machines []amhistgorm.Machine
	if err := db.WithContext(ctx).Order("mach_id").
		Find(&machines).Error; err != nil {
		return nil, fmt.Errorf("reading machines: %w", err)
	}
	if len(machines) == 0 {
		return nil, fmt.Errorf("history db contains no machines")
	}

	ret := make([]*server.Exportable, 0, len(machines))
	for i := range machines {
		rec := &machines[i]
		data, err := machineToDbg(ctx, db, rec)
		if err != nil {
			return nil, fmt.Errorf("machine %s: %w", rec.MachId, err)
		}
		ret = append(ret, data)
	}

	return ret, nil
}

func machineToDbg(
	ctx context.Context, db *gorm.DB, rec *amhistgorm.Machine,
) (*server.Exportable, error) {
	var states []amhistgorm.State
	if err := db.WithContext(ctx).
		Where("machine_id = ?", rec.ID).
		Order("id").
		Find(&states).Error; err != nil {
		return nil, fmt.Errorf("reading states: %w", err)
	}

	stateNames, err := historyStateNames(rec, states)
	if err != nil {
		return nil, err
	}
	schema := am.Schema{}
	if len(rec.Schema) > 0 {
		if err := json.Unmarshal(rec.Schema, &schema); err != nil {
			return nil, fmt.Errorf("parsing schema: %w", err)
		}
	}

	var times []amhistgorm.Time
	if err := db.WithContext(ctx).
		Where("machine_id = ?", rec.ID).
		Order("id").
		Find(&times).Error; err != nil {
		return nil, fmt.Errorf("reading transitions: %w", err)
	}

	msgStruct := &dbg.DbgMsgStruct{
		ID:          rec.MachId,
		StatesIndex: stateNames,
		States:      schema,
	}
	msgTxs := make([]*dbg.DbgMsgTx, 0, len(times))
	for i := range times {
		tx, err := historyToDbgTx(rec, &times[i], states, stateNames)
		if err != nil {
			return nil, fmt.Errorf("transition %d: %w", times[i].ID, err)
		}
		msgTxs = append(msgTxs, tx)
	}

	return &server.Exportable{
		MsgStruct: msgStruct,
		MsgTxs:    msgTxs,
		Markers:   map[string]struct{}{},
		Version:   utils.GetVersion(),
	}, nil
}

func historyStateNames(
	rec *amhistgorm.Machine, states []amhistgorm.State,
) (am.S, error) {
	if len(rec.StateNames) > 0 {
		var stateNames am.S
		if err := json.Unmarshal(rec.StateNames, &stateNames); err != nil {
			return nil, fmt.Errorf("parsing state names: %w", err)
		}
		if len(stateNames) > 0 {
			return stateNames, nil
		}
	}

	// fall back to a complete states table
	if len(states) == 0 {
		return nil, fmt.Errorf(
			"no state names; set StoreSchema or track all states")
	}
	names := make(am.S, len(states))
	for i := range states {
		idx := states[i].Index
		if idx < 0 || idx >= len(names) || states[i].Name == "" {
			return nil, fmt.Errorf(
				"incomplete state index %d; set StoreSchema", idx)
		}
		if names[idx] != "" {
			return nil, fmt.Errorf("duplicate state index %d", idx)
		}
		names[idx] = states[i].Name
	}
	for i, name := range names {
		if name == "" {
			return nil, fmt.Errorf(
				"missing state index %d; set StoreSchema", i)
		}
	}

	return names, nil
}

func historyToDbgTx(
	rec *amhistgorm.Machine,
	timeRec *amhistgorm.Time,
	states []amhistgorm.State,
	stateNames am.S,
) (*dbg.DbgMsgTx, error) {
	clocks := make(am.Time, len(stateNames))
	if len(timeRec.MTimeTracked) > 0 {
		var tracked am.Time
		if err := json.Unmarshal(timeRec.MTimeTracked, &tracked); err != nil {
			return nil, fmt.Errorf("parsing tracked time: %w", err)
		}
		if len(tracked) > len(states) {
			return nil, fmt.Errorf(
				"tracked time has %d ticks for %d states",
				len(tracked), len(states))
		}
		for i, tick := range tracked {
			idx := states[i].Index
			if idx < 0 || idx >= len(clocks) {
				return nil, fmt.Errorf("state index %d out of range", idx)
			}
			clocks[idx] = tick
		}
	}

	var called []int
	if len(timeRec.TxCalled) > 0 {
		if err := json.Unmarshal(timeRec.TxCalled, &called); err != nil {
			return nil, fmt.Errorf("parsing called states: %w", err)
		}
	}
	var args map[string]string
	if timeRec.TxArguments != nil && len(*timeRec.TxArguments) > 0 {
		if err := json.Unmarshal(*timeRec.TxArguments, &args); err != nil {
			return nil, fmt.Errorf("parsing args: %w", err)
		}
	}

	txId := timeRec.TxId
	accepted := timeRec.TxIsAccepted
	if txId == "" {
		// StoreTransitions is disabled; synthesize a deterministic ID
		txId = "tx-" + strconv.FormatUint(timeRec.ID, 10)
		accepted = true
	}

	hTime := timeRec.HTime
	return &dbg.DbgMsgTx{
		MachineID:        rec.MachId,
		ID:               txId,
		Clocks:           clocks,
		Type:             timeRec.MutType,
		CalledStatesIdxs: called,
		Queue:            int(timeRec.TxQueueLen),
		Time:             &hTime,
		IsAuto:           timeRec.TxIsAuto,
		Accepted:         accepted,
		IsCheck:          timeRec.TxIsCheck,
		Args:             args,
	}, nil
}

func writeDbgDump(out string, data []*server.Exportable) error {
	if dir := filepath.Dir(out); dir != "" {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return fmt.Errorf("creating output dir: %w", err)
		}
	}

	fw, err := os.Create(out)
	if err != nil {
		return fmt.Errorf("creating dump: %w", err)
	}
	br := brotli.NewWriter(fw)
	if err := gob.NewEncoder(br).Encode(data); err != nil {
		_ = br.Close()
		_ = fw.Close()
		return fmt.Errorf("encoding dump: %w", err)
	}
	if err := br.Close(); err != nil {
		_ = fw.Close()
		return fmt.Errorf("compressing dump: %w", err)
	}
	if err := fw.Close(); err != nil {
		return fmt.Errorf("closing dump: %w", err)
	}

	return nil
}
