package gorm

// TODO link godocs

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"math/rand/v2"
	"os"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/ncruces/go-sqlite3"
	"github.com/ncruces/go-sqlite3/gormlite"
	"github.com/ncruces/go-sqlite3/vfs"
	"golang.org/x/sync/errgroup"
	"gorm.io/datatypes"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
	"gorm.io/gorm/logger"

	amhelp "github.com/pancsta/asyncmachine-go/pkg/helpers"

	"github.com/pancsta/asyncmachine-go/internal/nofmt"
	"github.com/pancsta/asyncmachine-go/internal/utils"
	amhist "github.com/pancsta/asyncmachine-go/pkg/history"
	am "github.com/pancsta/asyncmachine-go/pkg/machine"
)

type MatcherFn func(now *am.TimeIndex, query *gorm.DB) *gorm.DB

type Config struct {
	amhist.BaseConfig

	// amount of records to save in bulk (default: 1000)
	QueueBatch int32
	// amount of goroutines doing bulk saving (default: 10)
	SavePool int
	// KeepDb prevents Dispose from closing the underlying *sql.DB, for
	// [Memory] instances sharing a database connection. Default: false.
	KeepDb bool
	// SkipMigrate prevents NewMemory from migrating the DB schema. Useful for
	// sharded setups, where the schema is migrated once per shard via
	// [Migrate]. Default: false.
	SkipMigrate bool
}

// Migrate creates or updates the history schema of db.
func Migrate(db *gorm.DB) error {
	return db.AutoMigrate(&Machine{}, &Time{}, &State{}, &Tick{})
}

// ///// ///// /////

// ///// SCHEMA

// ///// ///// /////
// TODO optimize: gen a dedicated schema for each machine?

// Machine is a SQL version of [amhist.MachineRecord].
type Machine struct {
	// PK

	ID uint32 `gorm:"primaryKey"`

	// rels

	Times  []Time
	States []State

	// data

	MachId     string `gorm:"column:mach_id;index:mach_id"`
	StateNames datatypes.JSON
	Schema     datatypes.JSON

	// human times

	// first time the machine has been tracked
	FirstTracking time.Time
	// last time a tracking of this machine has started
	LastTracking time.Time
	// last time a sync has been performed
	LastSync time.Time

	// data - machine times

	// current machine start tick
	MachTick uint32
	// current (total) machine time
	// TODO optimize: collect in a separate query
	MTime datatypes.JSON
	// sum of the current machine time
	MTimeSum uint64
	// next ID for time records
	NextId uint64

	// cache

	cacheMTime am.Time
}

// Time is a SQL version of [amhist.TimeRecord].
type Time struct {
	// PK

	// nolint:lll
	ID        uint64 `gorm:"primaryKey;autoIncrement:false;index:mach_time,priority:2"`
	MachineID uint32 `gorm:"primaryKey;index:mach_time,priority:1"`

	// rels

	Ticks []Tick `gorm:"foreignKey:TimeID,MachineID;references:ID,MachineID"`

	// data

	// MutType is a mutation type.
	MutType am.MutationType
	// MTimeSum is a machine time sum after this transition.
	MTimeSum uint64
	// MTimeSum is a machine time sum after this transition for tracked states
	// only.
	MTimeTrackedSum uint64
	// MTimeDiffSum is a machine time difference for this transition.
	MTimeDiffSum uint64
	// MTimeDiffSum is a machine time difference for this transition for tracked
	// states only.
	MTimeTrackedDiffSum uint64
	// MTimeRecordDiffSum is a machine time difference since the previous
	// [amhist.TimeRecord].
	MTimeRecordDiffSum uint64
	// HTime is a human time in UTC.
	HTime time.Time
	// MTime is a machine time for tracked states after this mutation.
	MTimeTracked datatypes.JSON
	// MTimeTrackedDiff is a machine time diff compared to the previous mutation
	// (not a record). TODO make optional? can be generated
	MTimeTrackedDiff datatypes.JSON
	// TODO MTimeTrackedDiffCompact arpc-like clock encoding
	// MachTick is the machine tick at the time of this transition.
	MachTick uint32

	// cache

	cacheMTimeTracked am.Time

	// Transition

	TxId string `gorm:"index:tx_id"`

	// data

	TxSourceTx   *string
	TxSourceMach *string
	TxIsAuto     bool
	TxIsAccepted bool
	TxIsCheck    bool
	TxIsBroken   bool
	TxQueueLen   uint16

	// normal queue props

	TxQueuedAt   *uint64
	TxExecutedAt *uint64

	// extra

	TxCalled    datatypes.JSON
	TxArguments *datatypes.JSON
}

type State struct {
	// PK

	ID        uint   `gorm:"primaryKey"`
	MachineID string `gorm:"index:machine_state"`
	// Index is the state index in the machine (not the tracked states index).
	Index int `gorm:"index:machine_state"`

	// data

	Name string
}

type Tick struct {
	// PK

	TimeID    uint64 `gorm:"primaryKey;autoIncrement:false;index:activated"`
	MachineID uint32 `gorm:"primaryKey;autoIncrement:false;index:activated"`
	StateID   uint   `gorm:"primaryKey;autoIncrement:false;index:activated"`

	// rels

	State State

	// data

	Tick uint64
	// was the state activated in this transition?
	Activated bool `gorm:"index:activated"`
	// was the state deactivated in this transition?
	Deactivated bool
	// state is currently active
	Active bool
	// TODO last change distance
}

// ///// ///// /////

// ///// TRACER

// ///// ///// /////

type tracer struct {
	*am.TracerNoOp

	mem *Memory
	id  string
}

func (t *tracer) TracerId() string {
	return "gorm" + t.id
}

func (t *tracer) MachineInit(mach am.Api) context.Context {
	m := t.mem
	now := time.Now().UTC()
	var err error

	// locks TODO no blocking in tracers, fork
	m.mx.Lock()
	defer m.mx.Unlock()

	// select existing mach
	rec, _ := GetMachine(m.Db, mach.Id(), true)
	if rec == nil {
		// initial default
		rec = &Machine{
			MachId:        mach.Id(),
			FirstTracking: now,
			NextId:        1,
		}
	}

	// machine record
	mTime := mach.Time(nil)
	mTimeBt, _ := json.Marshal(mTime)
	rec.MachId = m.Mach.Id()
	rec.LastTracking = now
	rec.FirstTracking = now
	rec.LastSync = now
	rec.MTime = mTimeBt
	rec.MTimeSum = mTime.Sum(nil)
	rec.MachTick = mach.MachineTick()
	rec.cacheMTime = mTime
	m.nextId.Store(rec.NextId)

	// schema
	if m.Cfg.StoreSchema {
		// TODO cache
		rec.Schema, err = json.Marshal(mach.Schema())
		if err != nil {
			m.initErr = err
			m.onErr(err)
			return nil
		}
		rec.StateNames, err = json.Marshal(mach.StateNames())
		if err != nil {
			m.initErr = err
			m.onErr(err)
			return nil
		}
	}

	// TODO fork here?

	// states
	existing := make(map[string]bool, len(rec.States))
	for _, state := range rec.States {
		m.cacheDbIdxs[state.Name] = state.ID
		existing[state.Name] = true
	}
	added := false
	for _, state := range m.Cfg.TrackedStates {
		if existing[state] {
			continue
		}

		// add state
		added = true
		rec.States = append(rec.States, State{
			MachineID: m.Mach.Id(),
			Index:     m.Mach.Index1(state),
			Name:      state,
		})
	}

	// upsert machine
	err = m.Db.Clauses(clause.OnConflict{
		Columns: []clause.Column{{Name: "id"}},
		DoUpdates: clause.AssignmentColumns([]string{
			"last_sync", "last_tracking", "mach_tick", "m_time", "m_time_sum",
			"schema"}),
		// TODO cascade delete data in other tables
	}).Create(rec).Error
	if err != nil {
		m.initErr = nofmt.Errorf("init machine: %w", err)
		m.onErr(err)
		return nil
	}
	m.machRec = rec

	// get DB IDs for state names
	if added {
		rec, _ = GetMachine(m.Db, mach.Id(), true)
		for _, state := range rec.States {
			m.cacheDbIdxs[state.Name] = state.ID
		}
	}

	return nil
}

func (t *tracer) SchemaChange(machine am.Api, old am.Schema) {
	m := t.mem
	var err error

	// locks TODO no blocking in tracers, fork
	m.mx.Lock()
	defer m.mx.Unlock()

	// update states TODO move to Memory.UpdateTracked
	// db := gorm.G[State](m.Db)
	// for _, state := range m.BaseConfig.TrackedStates {
	// 	idx := m.Mach.Index1(state)
	// 	// skip existing
	// 	if slices.Contains(slices.Collect(maps.Keys(old)), state) {
	// 		continue
	// 	}
	//
	// 	// insert
	// 	err = db.Create(m.Mach.Context(), &State{
	// 		MachineID: machine.Id(),
	// 		Index:     idx,
	// 		Name:      state,
	// 	})
	// 	if err != nil {
	// 		m.onErr(err)
	// 		return
	// 	}
	// }

	// update schema
	if !m.Cfg.StoreSchema {
		return
	}
	rec := m.machRec
	rec.Schema, err = json.Marshal(m.Mach.Schema())
	if err != nil {
		m.onErr(err)
		return
	}
	rec.StateNames, err = json.Marshal(m.Mach.StateNames())
	if err != nil {
		m.onErr(err)
		return
	}

	// sync mach record
	if err := m.Db.Save(m.machRec).Error; err != nil {
		m.onErr(nofmt.Errorf("failed to save: %w", err))
	}
}

func (t *tracer) TransitionEnd(tx *am.Transition) {
	// TODO SPLIT
	m := t.mem
	if m.Ctx.Err() != nil {
		// no nesting in tracers
		go func() {
			_ = m.Dispose()
		}()
		return
	}
	if (!tx.IsAccepted.Load() && !m.Cfg.TrackRejected) || tx.Mutation.IsCheck {
		return
	}

	// TODO also skip if tx didnt change tracked states, unless Cfg.TrackEmpty

	// locks TODO no blocking in tracers, fork
	m.mx.Lock()
	defer m.mx.Unlock()

	mach := m.Mach
	called := tx.CalledStates()
	changed := tx.TimeAfter.DiffSince(tx.TimeBefore).
		ToIndex(mach.StateNames()).NonZeroStates()
	mut := tx.Mutation
	cfg := m.Cfg
	match := (cfg.ChangedExclude || len(cfg.Changed) == 0) &&
		(cfg.CalledExclude || len(cfg.Called) == 0)
	mTime := tx.TimeAfter
	mTimeTracked := mTime.Filter(m.cacheTrackedIdxs)
	mTimeTrackedBefore := tx.TimeBefore.Filter(m.cacheTrackedIdxs)
	sum := mTime.Sum(nil)
	sumTracked := mTimeTracked.Sum(nil)

	// process called
	for _, name := range cfg.Called {
		wasCalled := slices.Contains(called, name)
		if wasCalled && cfg.CalledExclude {
			match = false
			break
		} else if !wasCalled && !cfg.CalledExclude {
			match = true
			break
		}
	}

	// process changed
	for _, name := range cfg.Changed {
		hadChanged := slices.Contains(changed, name)
		if hadChanged && cfg.ChangedExclude {
			match = false
			break
		} else if hadChanged && !cfg.ChangedExclude {
			match = true
			break
		}
	}

	if !match {
		return
	}

	// json
	calledBt, _ := json.Marshal(tx.Mutation.Called)
	args := tx.Mutation.MapArgs(mach.SemLogger().ArgsMapper())
	argsBt, _ := json.Marshal(args)
	mTimeBt, _ := json.Marshal(mTime)
	mTimeTrackedBt, _ := json.Marshal(mTimeTracked)
	mTimeTrackedDiff := mTimeTracked.DiffSince(mTimeTrackedBefore)
	mTimeTrackedDiffBt, _ := json.Marshal(mTimeTrackedDiff)

	// time record
	var recordDiff uint64
	if t.mem.lastRec != nil {
		recordDiff = max(sum, t.mem.lastRec.MTimeSum) - t.mem.lastRec.MTimeSum
	}
	machTick := mach.MachineTick()
	now := time.Now().UTC()
	id := m.nextId.Load()
	beforeSum := tx.TimeBefore.Sum(nil)
	beforeTrackedSum := tx.TimeBefore.Sum(m.cacheTrackedIdxs)
	diffSum := max(sum, beforeSum) - beforeSum
	diffTrackedSum := max(sumTracked, beforeTrackedSum) - beforeTrackedSum
	timeRec := Time{
		ID:                  id,
		MachineID:           m.machRec.ID,
		MutType:             mut.Type,
		MTimeSum:            sum,
		MTimeTrackedSum:     sumTracked,
		MTimeDiffSum:        diffSum,
		MTimeTrackedDiffSum: diffTrackedSum,
		MTimeRecordDiffSum:  recordDiff,
		HTime:               now,
		MTimeTracked:        mTimeTrackedBt,
		MTimeTrackedDiff:    mTimeTrackedDiffBt,
		MachTick:            machTick,
		cacheMTimeTracked:   mTimeTracked,
	}

	// optional tx record
	if cfg.StoreTransitions {
		timeRec.TxId = tx.Id
		timeRec.TxCalled = calledBt
		timeRec.TxIsAuto = mut.IsAuto
		timeRec.TxIsAccepted = tx.IsAccepted.Load()
		timeRec.TxIsCheck = mut.IsCheck
		timeRec.TxIsBroken = tx.IsBroken.Load()
		timeRec.TxQueueLen = tx.QueueLen

		// optional fields
		if len(args) > 0 {
			j := datatypes.JSON(argsBt)
			timeRec.TxArguments = &j
		}
		if mut.Source != nil {
			timeRec.TxSourceMach = &mut.Source.MachId
			timeRec.TxSourceTx = &mut.Source.TxId
		}
		if mut.QueueTick > 0 {
			t := mut.QueueTick
			timeRec.TxExecutedAt = &t
		}
	}

	// insert state ticks, only for states changed in this transition, to save
	// space (see FindLatest for the Active/Inactive queries)
	ticks := make([]Tick, 0, len(mTimeTracked))
	for hIdx, state := range m.Cfg.TrackedStates {
		// unchanged ticks can be derived from the previous record
		if m.lastRec != nil &&
			m.lastRec.cacheMTimeTracked[hIdx] == mTimeTracked[hIdx] {

			continue
		}
		isActive := am.IsActiveTick(mTimeTracked[hIdx])
		tickRec := Tick{
			StateID:   m.cacheDbIdxs[state],
			Tick:      mTimeTracked[hIdx],
			TimeID:    id,
			MachineID: m.machRec.ID,
			Active:    isActive,
		}

		// activated & deactivated
		if isActive {
			tickRec.Activated = true
		} else if m.lastRec != nil {
			tickRec.Deactivated = true
		} else {
			// baseline: inactive states need no row, Active/Inactive come
			// from times.m_time_tracked
			continue
		}

		ticks = append(ticks, tickRec)
	}
	m.queue.ticks = append(m.queue.ticks, ticks...)

	// update machine record
	m.machRec.MTime = mTimeBt
	m.machRec.MTimeSum = sum
	m.machRec.LastSync = now
	m.machRec.MachTick = machTick
	m.machRec.NextId = id + 1
	m.machRec.cacheMTime = mTime
	m.nextId.Store(id + 1)

	// queue, cache, GC
	m.queue.times = append(m.queue.times, timeRec)
	m.SavePending.Add(1)
	m.lastRec = &timeRec
	// TODO ensure save after a delay
	if m.SavePending.Load() >= m.Cfg.QueueBatch {
		m.syncMx.RLock()
		m.writeDb(true)
		m.checkGc()
	}
}

// ///// ///// /////

// ///// MEMORY

// ///// ///// /////

type queue struct {
	times []Time
	ticks []Tick
}

type Memory struct {
	*amhist.BaseMemory

	Db             *gorm.DB
	Cfg            *Config
	SavePending    atomic.Int32
	SaveInProgress atomic.Bool
	GcInProgress   atomic.Bool
	Saved          atomic.Uint64
	// Value of Saved at the end of the last GC
	SavedGc atomic.Uint64
	// MetricSqliteBusy counts busy database retries of history writes.
	MetricSqliteBusy atomic.Int32
	// MetricDropped counts records dropped after busy retries were exhausted.
	MetricDropped atomic.Int32

	savePool *errgroup.Group
	// pending DB writes (awaited by Sync)
	saveWg sync.WaitGroup
	// sync lock (read: flush, write: sync)
	syncMx sync.RWMutex
	// TODO use Context
	disposed atomic.Bool
	machRec  *Machine
	// initErr is set when the machine record could not be initialized.
	initErr error
	queue   *queue
	onErr   func(err error)
	// errMx guards lastErr, the last failed write.
	errMx   sync.Mutex
	lastErr error
	// global lock, needed mostly for [Memory.MachineRecord].
	mx               sync.Mutex
	cacheTrackedIdxs []int
	cacheDbIdxs      map[string]uint
	tr               *tracer
	lastRec          *Time
	// TODO fix sqlite3: constraint failed:
	//  UNIQUE constraint failed: times.id, times.machine_id
	nextId atomic.Uint64
}

func NewMemory(
	ctx context.Context, db *gorm.DB, mach am.Api, cfg Config,
	onErr func(err error),
) (*Memory, error) {

	// update the DB schema
	if !cfg.SkipMigrate {
		if err := Migrate(db); err != nil {
			return nil, err
		}
	}

	// TODO view per machine with state names as columns
	// viewSQL := `
	// CREATE VIEW IF NOT EXISTS active_user_view(
	//    AlbumTitle,
	//    Minutes
	// ) AS
	// SELECT
	// 	id AS user_id,
	// 	username AS user_name,
	// 	email AS user_email
	// FROM
	// 	users
	// WHERE
	// 	is_active = 1;`
	//
	// if err := db.Exec(viewSQL).Error; err != nil {
	// 	log.Fatal("Failed to create view:", err)
	// }

	c := cfg
	if c.MaxRecords <= 0 {
		c.MaxRecords = 1000
	}
	if c.QueueBatch <= 0 {
		c.QueueBatch = 10
	}
	if c.SavePool <= 0 {
		c.SavePool = 10
	}

	// include allowlists in tracked states
	if !c.CalledExclude {
		c.TrackedStates = slices.Concat(c.TrackedStates, c.Called)
	}
	if !c.ChangedExclude {
		c.TrackedStates = slices.Concat(c.TrackedStates, c.Changed)
	}

	if c.TrackedStates == nil {
		c.TrackedStates = mach.StateNames()
	}

	c.TrackedStates = mach.ParseStates(c.TrackedStates)
	if len(c.TrackedStates) == 0 {
		return nil, nofmt.Errorf("%w: no states to track", am.ErrStateMissing)
	}

	// init and bind
	mem := &Memory{
		Cfg:              &c,
		Db:               db,
		savePool:         &errgroup.Group{},
		onErr:            onErr,
		queue:            &queue{},
		cacheTrackedIdxs: mach.Index(c.TrackedStates),
		cacheDbIdxs:      make(map[string]uint),
	}
	mem.BaseMemory = amhist.NewBaseMemory(ctx, mach, c.BaseConfig, mem)
	mem.savePool.SetLimit(c.SavePool)
	tr := &tracer{
		mem: mem,
		id:  amhelp.RandId(4),
	}
	mem.tr = tr
	tr.MachineInit(mach)
	if mem.initErr != nil {
		return nil, mem.initErr
	}
	amhelp.DisposeBind(mach, func(id string, ctx context.Context) {
		err := mem.Dispose()
		if err != nil {
			mem.onErr(err)
		}
	})
	_, err := mach.TracerBind(tr)

	return mem, err
}

// FindLatest is [amhist.BaseMemory.FindLatest].
func (m *Memory) FindLatest(
	ctx context.Context, retTx bool, limit int, query amhist.Query,
) ([]*amhist.MemoryRecord, error) {

	if err := m.ValidateQuery(query); err != nil {
		return nil, err
	}
	s := query.Start
	e := query.End

	matcher := func(now *am.TimeIndex, db *gorm.DB) *gorm.DB {

		// states conditions

		joins := []string{}
		// Active/Inactive use the tracked clock stored on the Time row,
		// because unchanged ticks are not stored (see processTransition)
		for _, state := range query.Active {
			db = db.Where("(json_extract(times.m_time_tracked, ?) % 2) = 1",
				m.trackedPath(state))
		}
		// Activated
		for _, state := range query.Activated {
			db = db.Where(state+".activated = ?", true)
			joins = append(joins, state)
		}
		// Inactive
		for _, state := range query.Inactive {
			db = db.Where("(json_extract(times.m_time_tracked, ?) % 2) = 0",
				m.trackedPath(state))
		}
		// Deactivated
		for _, state := range query.Deactivated {
			db = db.Where(state+".deactivated = ?", true)
			joins = append(joins, state)
		}
		// MTimeStates
		for i, state := range s.MTimeStates {
			db = db.Where("json_extract(times.m_time_tracked, ?) >= ?",
				m.trackedPath(state), s.MTime[i])
		}
		for i, state := range e.MTimeStates {
			db = db.Where("json_extract(times.m_time_tracked, ?) <= ?",
				m.trackedPath(state), e.MTime[i])
		}

		// joins

		// states
		for _, state := range utils.SlicesUniq(joins) {
			db = m.JoinState(db, state)
		}

		// time conditions

		// HTime
		if !s.HTime.IsZero() && !e.HTime.IsZero() {
			db = db.Where(
				"times.h_time >= ? AND times.h_time <= ?",
				s.HTime, e.HTime,
			)
		}
		// MTimeSum
		if s.MTimeSum != 0 && e.MTimeSum != 0 {
			db = db.Where(
				"times.m_time_sum >= ? AND times.m_time_sum <= ?",
				s.MTimeSum, e.MTimeSum,
			)
		}
		// MTimeTrackedSum
		if s.MTimeTrackedSum != 0 && e.MTimeTrackedSum != 0 {
			db = db.Where(
				"times.m_time_tracked_sum >= ? AND times.m_time_tracked_sum <= ?",
				s.MTimeTrackedSum, e.MTimeTrackedSum,
			)
		}
		// MTimeDiff
		if s.MTimeDiff != 0 && e.MTimeDiff != 0 {
			db = db.Where(
				"times.m_time_diff >= ? AND times.m_time_diff <= ?",
				s.MTimeDiff, e.MTimeDiff,
			)
		}
		// MTimeTrackedDiff
		if s.MTimeTrackedDiff != 0 && e.MTimeTrackedDiff != 0 {
			db = db.Where(
				"times.m_time_tracked_diff >= ? AND times.m_time_tracked_diff <= ?",
				s.MTimeTrackedDiff, e.MTimeTrackedDiff,
			)
		}
		// MTimeRecordDiff
		if s.MTimeRecordDiff != 0 && e.MTimeRecordDiff != 0 {
			db = db.Where(
				"times.m_time_record_diff >= ? AND times.m_time_record_diff <= ?",
				s.MTimeRecordDiff, e.MTimeRecordDiff,
			)
		}
		// MachTick
		if s.MachTick != 0 && e.MachTick != 0 {
			db = db.Where(
				"times.mach_tick >= ? AND times.mach_tick <= ?",
				s.MachTick, e.MachTick,
			)
		}

		// order
		if len(joins) > 0 {
			db = db.Order(joins[len(joins)-1] + ".time_id DESC")
		} else {
			db = db.Order("times.id DESC")
		}

		return db
	}
	// TODO perf: pass retTx
	records, err := m.Match(ctx, limit, matcher)
	if err != nil || retTx {
		return records, err
	}
	// transitions live on the Time row, drop them when not requested
	for _, rec := range records {
		if rec != nil {
			rec.Transition = nil
		}
	}

	return records, nil
}

// MachineRecord is [amhist.BaseMemory.MachineRecord].
func (m *Memory) MachineRecord() *amhist.MachineRecord {
	m.mx.Lock()
	defer m.mx.Unlock()

	r := m.machRec
	ret := &amhist.MachineRecord{
		MachId:        r.MachId,
		FirstTracking: r.FirstTracking,
		LastTracking:  r.LastTracking,
		LastSync:      r.LastSync,
		MachTick:      r.MachTick,
		MTime:         r.cacheMTime,
		MTimeSum:      r.MTimeSum,
		NextId:        r.NextId,
	}

	if m.Config().StoreSchema {
		err := json.Unmarshal(r.Schema, &ret.Schema)
		if err != nil {
			m.onErr(err)
			return nil
		}
		err = json.Unmarshal(r.StateNames, &ret.StateNames)
		if err != nil {
			m.onErr(err)
			return nil
		}
	}

	return ret
}

// Dispose is [amhist.BaseMemory.Dispose]. TODO merge with ctx
func (m *Memory) Dispose() error {
	if !m.disposed.CompareAndSwap(false, true) {
		return nil
	}
	m.mx.Lock()
	defer m.mx.Unlock()

	trErr := m.Mach.DetachTracer(m.tr.TracerId())
	if m.Cfg.KeepDb {
		return trErr
	}
	if stdDb, err := m.Db.DB(); err != nil {
		return errors.Join(err, trErr)
	} else {
		return errors.Join(stdDb.Close(), err)
	}
}

func (m *Memory) JoinState(query *gorm.DB, name string) *gorm.DB {
	// TODO lock, ok check
	sId := m.cacheDbIdxs[name]

	return query.Joins(utils.Sp(`
		JOIN ticks `+name+`
			ON `+name+`.time_id = times.id 
			AND `+name+`.machine_id = times.machine_id
	`)).Where(name+".state_id = ?", sId)
}

// trackedPath returns a JSON path to a state's tick in [Time.MTimeTracked].
func (m *Memory) trackedPath(state string) string {
	return fmt.Sprintf("$[%d]", m.Index1(state))
}

// func (m *Memory) SelectTime(query *gorm.DB, name string) *gorm.DB {
// 	return m.Db.Debug().Model(&Time{})
// }

// Match returns the latest records that matches the given matcher function.
func (m *Memory) Match(
	ctx context.Context, limit int, matcherFn MatcherFn,
) ([]*amhist.MemoryRecord, error) {
	// TODO validate state is tracked and err

	var rows = []Time{}
	q := m.Db.Model(&Time{})
	mTime := m.Mach.Time(nil).ToIndex(m.Mach.StateNames())
	q = q.Where("times.machine_id = ?", m.machRec.ID)
	q = matcherFn(mTime, q)
	if limit > 0 {
		q = q.Limit(limit)
	}
	err := q.WithContext(ctx).
		// TODO optimize: dont select TX when not storing
		Find(&rows).Error
	// errs
	if ctx.Err() != nil || m.Ctx.Err() != nil {
		return nil, errors.Join(ctx.Err(), m.Ctx.Err())
	} else if err != nil {
		return nil, err
	} else if len(rows) == 0 {
		return nil, nil
	}

	// build results
	var ret = make([]*amhist.MemoryRecord, len(rows))
	for i, r := range rows {
		tTracked := am.Time{}
		if err := json.Unmarshal(r.MTimeTracked, &tTracked); err != nil {
			return nil, err
		}
		tTrackedDiff := am.Time{}
		if err := json.Unmarshal(r.MTimeTrackedDiff, &tTrackedDiff); err != nil {
			return nil, err
		}

		// time record
		ret[i] = &amhist.MemoryRecord{
			Time: &amhist.TimeRecord{
				MutType:             r.MutType,
				MTimeSum:            r.MTimeSum,
				MTimeTrackedSum:     r.MTimeTrackedSum,
				MTimeDiffSum:        r.MTimeDiffSum,
				MTimeTrackedDiffSum: r.MTimeTrackedDiffSum,
				MTimeRecordDiffSum:  r.MTimeRecordDiffSum,
				MTimeTracked:        tTracked,
				MTimeTrackedDiff:    tTrackedDiff,
				HTime:               r.HTime,
				MachTick:            r.MachTick,
			},
		}

		// TODO extract

		// optional tx record
		if m.Cfg.StoreTransitions {
			ret[i].Transition = &amhist.TransitionRecord{
				TransitionId: r.TxId,
				IsAuto:       r.TxIsAuto,
				IsAccepted:   r.TxIsAccepted,
				IsCheck:      r.TxIsCheck,
				IsBroken:     r.TxIsBroken,
				QueueLen:     r.TxQueueLen,
				Called:       nil,
				Arguments:    nil,
			}

			// optional fields
			txRec := ret[i].Transition
			if r.TxSourceTx != nil && r.TxSourceMach != nil {
				txRec.SourceTx = *r.TxSourceTx
				txRec.SourceMach = *r.TxSourceMach
			}
			if r.TxQueuedAt != nil && r.TxExecutedAt != nil {
				txRec.QueuedAt = *r.TxQueuedAt
				txRec.ExecutedAt = *r.TxExecutedAt
			}

			// json fields
			if r.TxCalled != nil {
				if err := json.Unmarshal(r.TxCalled, &txRec.Called); err != nil {
					return nil, err
				}
			}
			if r.TxArguments != nil {
				if err := json.Unmarshal(*r.TxArguments, &txRec.Arguments); err != nil {
					return nil, err
				}
			}
		}
	}

	return ret, nil
}

// func (m *Memory) dbTime() gorm.Interface[Time] {
// 	return gorm.G[Time](m.Db)
// }

func (m *Memory) checkGc() {
	// TODO flush WAL checkpoint?
	// maybe GC TODO cap to max diff
	// sinceLastGc := m.SavedGc.Load()
	// now := m.Saved.Load()
	// if float32(now-sinceLastGc) <= float32(m.Cfg.MaxRecords)*1.5 ||
	// 	!m.gcMx.TryLock() {
	//
	// 	return
	// }

	if m.GcInProgress.Swap(true) {
		return
	}

	go func() {
		// re-enable GC, even on panic
		defer m.GcInProgress.Store(false)

		machId := m.machRec.ID
		err := m.retryBusy(func() error {
			return m.gcOnce(m.Ctx, machId)
		})
		if err != nil {
			m.onErr(nofmt.Errorf("failed to GC history: %w", err))
			return
		}

		m.SavedGc.Store(m.Saved.Load())
	}()
}

// gcOnce removes history records over [Config.MaxRecords] in a single
// transaction. Ticks are removed first, because they reference times via a
// foreign key. Returns nil when there's nothing to GC.
func (m *Memory) gcOnce(ctx context.Context, machId uint32) error {
	return m.Db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		// find the first record over the limit (stable cutoff, PK order)
		rows, err := gorm.G[Time](tx).
			Where("machine_id = ?", machId).
			Order("id DESC").
			Offset(m.Cfg.MaxRecords).
			Limit(1).
			Find(ctx)
		if err != nil {
			return nofmt.Errorf("failed to find GC cutoff: %w", err)
		}
		if len(rows) == 0 {
			// nothing to GC
			return nil
		}
		cutoff := rows[0].ID

		// GC ticks of the times to be removed below
		if _, err := gorm.G[Tick](tx).
			Where("machine_id = ? AND time_id <= ?", machId, cutoff).
			Delete(ctx); err != nil {
			return nofmt.Errorf("failed to GC ticks: %w", err)
		}

		if _, err := gorm.G[Time](tx).
			Where("machine_id = ? AND id <= ?", machId, cutoff).
			Delete(ctx); err != nil {
			return nofmt.Errorf("failed to GC times: %w", err)
		}

		return nil
	})
}

// retryBusy retries fn on a busy database, using the same policy as
// [Memory.writeBatch].
func (m *Memory) retryBusy(fn func() error) error {
	deadline := time.Now().Add(busyRetryWindow)
	backoff := busyRetryBackoff

	for attempt := 0; ; attempt++ {
		err := fn()
		if err == nil {
			return nil
		}
		if !isBusyErr(err) || attempt >= busyRetryMax-1 ||
			time.Now().After(deadline) {

			return err
		}

		m.MetricSqliteBusy.Add(1)
		jitter := rand.Int64N(int64(backoff/2) + 1)
		select {
		case <-m.Mach.Context().Done():
			return err
		case <-time.After(backoff/2 + time.Duration(jitter)):
		}
		backoff = min(backoff*2, busyRetryBackoffMax)
	}
}

// Config is [amhist.BaseMemory.Config].
func (m *Memory) Config() amhist.BaseConfig {
	return m.Cfg.BaseConfig
}

// Machine is [amhist.BaseMemory.Machine].
func (m *Memory) Machine() am.Api {
	return m.Mach
}

// Sync is [amhist.BaseMemory.Sync].
func (m *Memory) Sync(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	m.log("sync...")

	// locks
	m.mx.Lock()
	defer m.mx.Unlock()
	m.syncMx.Lock()
	defer m.syncMx.Unlock()
	m.writeDb(false)
	// wait for the DB writes to finish, so new records appear in queries
	if err := m.waitSave(ctx); err != nil {
		return err
	}

	m.log("sync OK")

	return m.takeErr()
}

// waitSave waits for the pending DB writes to finish or until ctx is done.
func (m *Memory) waitSave(ctx context.Context) error {
	done := make(chan struct{})
	go func() {
		m.saveWg.Wait()
		close(done)
	}()

	select {
	case <-done:
		return ctx.Err()
	case <-ctx.Done():
		return errors.Join(ctx.Err(), m.Ctx.Err())
	}
}

// writeDb requires [Memory.mx].
func (m *Memory) writeDb(rLocked bool) {
	if m.SavePending.Load() <= 0 {
		return
	}

	q := m.queue
	if m.machRec == nil {
		// no machine record to attach the batch to
		l := len(q.times)
		q.times = nil
		q.ticks = nil
		m.SavePending.Add(-int32(l))

		return
	}

	// copy
	machRec := *m.machRec
	// TODO schema race?
	times := slices.Clone(q.times)
	q.times = nil
	ticks := slices.Clone(q.ticks)
	q.ticks = nil
	m.log("writeDb for %d record", len(times))
	l := len(times)
	m.SavePending.Add(-int32(l))

	// fork
	m.saveWg.Add(1)
	go m.savePool.Go(func() error {
		defer m.saveWg.Done()
		if m.disposed.Load() {
			return nil
		}
		if rLocked {
			defer m.syncMx.RUnlock()
		}

		if err := m.writeBatch(&machRec, times, ticks); err != nil {
			m.setErr(err)
			m.onErr(err)
			return err
		}

		return nil
	})
}

// TODO move
const (
	// busyRetryMax is the max number of write attempts on a busy database.
	busyRetryMax = 5
	// busyRetryWindow is the max time spent retrying a busy database.
	busyRetryWindow     = 2 * time.Minute
	busyRetryBackoff    = 50 * time.Millisecond
	busyRetryBackoffMax = 2 * time.Second
)

// writeBatch writes one flush batch, retrying on a busy database. The batch is
// written in a transaction, so retries don't duplicate rows.
func (m *Memory) writeBatch(
	machRec *Machine, times []Time, ticks []Tick,
) error {
	err := m.retryBusy(func() error {
		return m.writeBatchOnce(machRec, times, ticks)
	})
	if err != nil {
		m.MetricDropped.Add(int32(len(times)))
		return err
	}

	return nil
}

// writeBatchOnce writes one flush batch in a single transaction.
func (m *Memory) writeBatchOnce(
	machRec *Machine, times []Time, ticks []Tick,
) error {
	ctx := m.Mach.Context()

	return m.Db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Save(machRec).Error; err != nil {
			return nofmt.Errorf("failed to save: %w", err)
		}
		if len(times) > 0 {
			err := gorm.G[Time](tx).CreateInBatches(ctx, &times, 100)
			if err != nil {
				return err
			}
		}
		if len(ticks) > 0 {
			err := gorm.G[Tick](tx).CreateInBatches(ctx, &ticks, 100)
			if err != nil {
				return err
			}
		}

		return nil
	})
}

// isBusyErr returns true for sqlite busy / locked errors.
func isBusyErr(err error) bool {
	return errors.Is(err, sqlite3.BUSY) || errors.Is(err, sqlite3.LOCKED)
}

// setErr stores the last failed write, returned by [Memory.Sync].
func (m *Memory) setErr(err error) {
	m.errMx.Lock()
	defer m.errMx.Unlock()

	m.lastErr = err
}

// takeErr returns and clears the last failed write.
func (m *Memory) takeErr() error {
	m.errMx.Lock()
	defer m.errMx.Unlock()

	err := m.lastErr
	m.lastErr = nil

	return err
}

func (m *Memory) log(msg string, args ...any) {
	if !m.Cfg.Log {
		return
	}

	log.Printf(msg, args...)
}

// ///// ///// /////

// ///// DB

// ///// ///// /////

// NewDb returns a new SQLite DB for GORM.
func NewDb(name string, debug bool) (*gorm.DB, *sql.DB, error) {
	if name == "" {
		name = "amhist"
	}

	dbG, dbSql, err := OpenDb(name+".sqlite", debug)
	if err != nil {
		return nil, nil, err
	}
	if !vfs.SupportsSharedMemory {
		if err = dbG.Exec(`PRAGMA locking_mode=exclusive`).Error; err != nil {
			return nil, nil, err
		}
	}

	// enable WAL
	if err = dbG.Exec(`PRAGMA journal_mode=wal;`).Error; err != nil {
		return nil, nil, err
	}

	return dbG, dbSql, nil
}

// OpenDb opens an existing SQLite DB for GORM, using the exact path.
func OpenDb(path string, debug bool) (*gorm.DB, *sql.DB, error) {
	if path == "" {
		return nil, nil, fmt.Errorf("db path required")
	}

	// TODO log slow queries to onErr
	cfg := logger.Config{
		SlowThreshold:             time.Second,
		LogLevel:                  logger.Silent,
		Colorful:                  true,
		IgnoreRecordNotFoundError: true,
	}
	if debug {
		cfg.LogLevel = logger.Info
		cfg.IgnoreRecordNotFoundError = false
	}

	// expose internal SQLite to share with other drivers
	dbG, err := gorm.Open(gormlite.Open(path), &gorm.Config{
		Logger: logger.New(log.New(os.Stdout, "\r\n", log.LstdFlags), cfg),
	})
	if err != nil {
		return nil, nil, err
	}
	dbSql, err := dbG.DB()
	if err != nil {
		return nil, nil, err
	}

	return dbG, dbSql, nil
}

// GetMachine returns a machine record for a given machine id.
func GetMachine(db *gorm.DB, id string, inclStates bool) (*Machine, error) {
	var m Machine
	q := db.Where("mach_id = ?", id)
	if inclStates {
		q = q.Preload("States")
	}
	// dont error on not found with Find
	if err := q.First(&m).Error; err != nil {

		return nil, err
	}

	return &m, nil
}

// ListMachines returns a list of all machines in a database. TODO
func ListMachines(db *gorm.DB) ([]*amhist.MachineRecord, error) {
	// TODO
	panic("not implemented")
}
