package helpers_test

import (
	"context"
	"regexp"
	"sync"
	"testing"
	"time"

	cql2 "github.com/exergy-dev/go-cql2"
	"github.com/stretchr/testify/assert"

	amhelp "github.com/pancsta/asyncmachine-go/pkg/helpers"
	am "github.com/pancsta/asyncmachine-go/pkg/machine"
)

func TestTagSetOnMach(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	mach := am.New(ctx, am.Schema{"Foo": {}}, &am.Opts{Id: "tag-set-on-mach"})
	if err := mach.VerifyStates(am.S{"Foo", am.StateException}); err != nil {
		t.Fatal(err)
	}

	// add a new tag
	assert.True(t, amhelp.TagSetOnMach(mach, "addr", "foo:1"))
	assert.Equal(t, "foo:1", amhelp.TagValue(mach.Tags(), "addr"))

	// replace an existing value
	assert.True(t, amhelp.TagSetOnMach(mach, "addr", "bar:2"))
	assert.Equal(t, "bar:2", amhelp.TagValue(mach.Tags(), "addr"))

	// no change
	assert.False(t, amhelp.TagSetOnMach(mach, "addr", "bar:2"))
}

func TestBatch(t *testing.T) {
	var mx sync.Mutex
	var batches [][]int
	b := &amhelp.Batch[int]{
		Window: 20 * time.Millisecond,
		Flush: func(items []int) {
			mx.Lock()
			defer mx.Unlock()
			batches = append(batches, items)
		},
	}

	b.Add(1)
	b.Add(2)
	b.Add(3)

	// all items are flushed together after the window
	assert.Eventually(t, func() bool {
		mx.Lock()
		defer mx.Unlock()
		return len(batches) == 1 && len(batches[0]) == 3
	}, time.Second, 10*time.Millisecond)
}

func TestBatchMaxSize(t *testing.T) {
	flushed := make(chan []int, 1)
	b := &amhelp.Batch[int]{
		Window:  time.Second,
		MaxSize: 2,
		Flush: func(items []int) {
			flushed <- items
		},
	}

	b.Add(1)
	b.Add(2)

	// flushed before the window elapses
	select {
	case items := <-flushed:
		assert.Equal(t, []int{1, 2}, items)
	case <-time.After(100 * time.Millisecond):
		t.Fatal("batch not flushed on max size")
	}
}

func TestCondMatch(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	mach := am.New(ctx, am.Schema{"Foo": {}, "Bar": {}, "Baz": {}},
		&am.Opts{Id: "cond-match"})
	mach.Add(am.S{"Foo", "Bar"}, nil)

	tests := []struct {
		name string
		cond amhelp.Cond
		want bool
	}{
		{"all match", amhelp.Cond{IsMatch: am.S{"^Fo", "^Ba"}}, true},
		{"all match fail", amhelp.Cond{IsMatch: am.S{"^Fo", "^Baz"}}, false},
		{"any match", amhelp.Cond{AnyMatch: am.S{"^Nope", "^Ba"}}, true},
		{"any match fail", amhelp.Cond{AnyMatch: am.S{"^Nope"}}, false},
		{"not match", amhelp.Cond{NotMatch: am.S{"^Nope"}}, true},
		{"not match fail", amhelp.Cond{NotMatch: am.S{"^Fo"}}, false},
		{"invalid regexp", amhelp.Cond{AnyMatch: am.S{"("}}, false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, tt.cond.Check(mach))
		})
	}
}

func TestCondQuery(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	mach := am.New(ctx, am.Schema{"Foo": {}, "Bar": {}},
		&am.Opts{Id: "cond-query"})
	mach.Add(am.S{"Foo", "Bar"}, nil)

	both := func(clock am.Clock) bool {
		return clock["Foo"] == 1 && clock["Bar"] == 1
	}
	fooOnly := func(clock am.Clock) bool {
		return clock["Foo"] == 1 && clock["Bar"] == 0
	}
	none := func(am.Clock) bool { return false }
	var nilQuery func(am.Clock) bool

	bothQ := []func(am.Clock) bool{both, both}
	bothFooQ := []func(am.Clock) bool{both, fooOnly}
	fooBothQ := []func(am.Clock) bool{fooOnly, both}
	fooNoneQ := []func(am.Clock) bool{fooOnly, none}
	noneBothQ := []func(am.Clock) bool{none, both}
	nilQ := []func(am.Clock) bool{nilQuery}

	tests := []struct {
		name string
		cond amhelp.Cond
		want bool
	}{
		{"all match", amhelp.Cond{Query: bothQ}, true},
		{"all match fail", amhelp.Cond{Query: bothFooQ}, false},
		{"any match", amhelp.Cond{AnyQuery: fooBothQ}, true},
		{"any match fail", amhelp.Cond{AnyQuery: fooNoneQ}, false},
		{"not match", amhelp.Cond{NotQuery: fooNoneQ}, true},
		{"not match fail", amhelp.Cond{NotQuery: noneBothQ}, false},
		{"nil query", amhelp.Cond{Query: nilQ}, true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, tt.cond.Check(mach))
		})
	}
}

func newTestMach(
	t *testing.T, id, parentId string, states ...string,
) *am.Machine {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)

	schema := am.Schema{}
	for _, state := range states {
		schema[state] = am.State{}
	}
	mach := am.New(ctx, schema, &am.Opts{Id: id, ParentId: parentId})

	return mach
}

func TestWhenDynQuery(t *testing.T) {
	mach := newTestMach(t, "dyn-query", "", "Foo", "Bar")

	when := amhelp.WhenDynQuery(mach,
		"(Foo >= 2 AND Bar = 1) OR Foo > 5", nil)

	mach.Add1("Foo", nil) // 1, 0
	select {
	case <-when:
		t.Fatal("should NOT match")
	default:
	}

	mach.Add1("Bar", nil) // 1, 1
	select {
	case <-when:
		t.Fatal("should NOT match")
	default:
	}

	mach.Remove1("Foo", nil) // 2, 1 = match
	select {
	case <-when:
	default:
		t.Fatal("should match")
	}
}

func TestWhenDynQueryFeatures(t *testing.T) {
	tests := []struct {
		name  string
		query string
	}{
		{"json", `{"op":"and","args":[` +
			`{"op":">=","args":[{"property":"Foo"},1]},` +
			`{"op":"=","args":[{"property":"Bar"},1]}]}`},
		{"between in", "Foo BETWEEN 1 AND 2 AND Bar IN (1, 3)"},
		{"arithmetic", "Bar = 2*Foo - 1"},
		{"modulo", "Foo % 2 = 1 AND Bar % 2 = 1"},
		{"active inactive", "ACTIVE(Foo) AND ACTIVE(Bar) AND INACTIVE(Missing)"},
		{"active string", "ACTIVE('Foo') AND INACTIVE('Missing')"},
		{"active numeric", "ACTIVE(Foo) + INACTIVE(Missing) = 2"},
		{"property compare", "Foo >= Bar AND Foo <= Bar"},
		{"is not null", "Foo IS NOT NULL"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			mach := newTestMach(t, "dyn-query-feature", "", "Foo", "Bar", "Baz")
			mach.Add(am.S{"Foo", "Bar"}, nil) // 1, 1

			when := amhelp.WhenDynQuery(mach, tt.query, nil)
			if assert.NotNil(t, when) {
				mach.Add1("Baz", nil)
				select {
				case <-when:
				default:
					t.Fatal("should match")
				}
			}
		})
	}
}

func TestWhenDynQueryInvalidFuncs(t *testing.T) {
	for _, query := range []string{
		"ACTIVE()",
		"INACTIVE(Foo, Bar)",
		"NOPE(Foo)",
		"ACTIVE(1)",
	} {
		assert.Error(t, amhelp.ValidateDynQuery(query), query)
	}
}

func TestWhenDynQueryExpr(t *testing.T) {
	expr := cql2.And(
		cql2.Or(
			cql2.Eq("Foo", 1),
			cql2.In("Foo", 2, 3),
		),
		cql2.Gte("Bar", 1),
		cql2.Lt("Baz", 3),
		cql2.IsNotNull("Foo"),
	)

	for _, enc := range []cql2.Encoding{cql2.EncodingText, cql2.EncodingJSON} {
		query, err := cql2.Encode(expr.Node(), enc)
		if !assert.NoError(t, err) {
			continue
		}

		mach := newTestMach(t, "dyn-query-expr", "", "Foo", "Bar", "Baz")
		mach.Add(am.S{"Foo", "Bar"}, nil) // 1, 1, 0

		assert.NoError(t, amhelp.ValidateDynQuery(string(query)))
		when := amhelp.WhenDynQuery(mach, string(query), nil)
		mach.Add1("Baz", nil) // 1, 1, 1
		select {
		case <-when:
		default:
			t.Fatalf("query should match: %s", query)
		}
	}
}

func TestWhenDynQueryAst(t *testing.T) {
	expr := cql2.And(
		cql2.Or(
			cql2.Eq("Foo", 1),
			cql2.In("Foo", 2, 3),
		),
		cql2.Gte("Bar", 1),
		cql2.Lt("Baz", 3),
		cql2.IsNotNull("Foo"),
	)

	mach := newTestMach(t, "dyn-query-ast", "", "Foo", "Bar", "Baz")
	mach.Add(am.S{"Foo", "Bar"}, nil) // 1, 1, 0

	when := amhelp.WhenDynQueryAst(mach, expr.Node(), nil)
	mach.Add1("Baz", nil) // 1, 1, 1
	select {
	case <-when:
	default:
		t.Fatal("query should match")
	}

	assert.Panics(t, func() {
		amhelp.WhenDynQueryAst(mach, nil, nil)
	})
}

func TestWhenDynQueryErrors(t *testing.T) {
	mach := newTestMach(t, "dyn-query-errors", "", "Foo")

	assert.Error(t, amhelp.ValidateDynQuery("Foo >"))
	assert.Error(t, amhelp.ValidateDynQuery("Foo + 1"))
	assert.Error(t, amhelp.ValidateDynQuery(
		"S_INTERSECTS(geom, POINT(0 0))"))

	// unknown properties evaluate to 0
	assert.NoError(t, amhelp.ValidateDynQuery("Unknown > 1"))
	when := amhelp.WhenDynQuery(mach, "Unknown = 0", nil)
	mach.Add1("Foo", nil)
	select {
	case <-when:
	default:
		t.Fatal("should match")
	}

	// invalid queries panic
	assert.Panics(t, func() {
		amhelp.WhenDynQuery(mach, "Foo >", nil)
	})
}

func TestWhenDynQueryCtx(t *testing.T) {
	mach := newTestMach(t, "dyn-query-ctx", "", "Foo")
	ctx, cancel := context.WithCancel(context.Background())
	when := amhelp.WhenDynQuery(mach, "Foo > 100", ctx)

	cancel()
	mach.Add1("Foo", nil)
	select {
	case <-when:
	case <-time.After(time.Second):
		t.Fatal("ctx should close the channel")
	}
}

func TestMachGroupFilter(t *testing.T) {
	parent := newTestMach(t, "parent", "", "Foo")
	child := newTestMach(t, "child", parent.Id(), "Foo", "Bar")
	other := newTestMach(t, "other", "", "Baz")

	child.Add1("Bar", nil)
	other.Add1("Baz", nil)

	fIDExactChild := amhelp.MachGroupFilter{IdExact: "child"}
	fIDExactOther := amhelp.MachGroupFilter{IdExact: "other"}
	fIDSubstr := amhelp.MachGroupFilter{IdSubstr: "hil"}
	fIDPrefix := amhelp.MachGroupFilter{IdPrefix: "chi"}
	fIDSuffix := amhelp.MachGroupFilter{IdSuffix: "ild"}
	fIDRegexp := amhelp.MachGroupFilter{
		IdRegexp: regexp.MustCompile("^chi"),
	}
	fParent := amhelp.MachGroupFilter{Parent: "parent"}
	fParentNo := amhelp.MachGroupFilter{Parent: "nope"}
	fActiveBar := amhelp.MachGroupFilter{StatesActive: am.S{"Bar"}}
	fActiveBaz := amhelp.MachGroupFilter{StatesActive: am.S{"Baz"}}
	fInactiveFoo := amhelp.MachGroupFilter{StatesInactive: am.S{"Foo"}}
	fInactiveBar := amhelp.MachGroupFilter{StatesInactive: am.S{"Bar"}}

	tests := []struct {
		name   string
		filter amhelp.MachGroupFilter
		mach   am.Api
		want   bool
	}{
		{"empty", amhelp.MachGroupFilter{}, child, true},
		{"id exact match", fIDExactChild, child, true},
		{"id exact mismatch", fIDExactOther, child, false},
		{"id substr", fIDSubstr, child, true},
		{"id prefix", fIDPrefix, child, true},
		{"id suffix", fIDSuffix, child, true},
		{"id regexp", fIDRegexp, child, true},
		{"parent", fParent, child, true},
		{"parent mismatch", fParentNo, child, false},
		{"active states", fActiveBar, child, true},
		{"missing active state", fActiveBaz, child, false},
		{"inactive states", fInactiveFoo, child, true},
		{"bis inactive state", fInactiveBar, child, false},
		{"mtime min", amhelp.MachGroupFilter{MtimeMin: 1}, child, true},
		{"mtime min mismatch", amhelp.MachGroupFilter{MtimeMin: 2}, child, false},
		{"mtime max", amhelp.MachGroupFilter{MtimeMax: 1}, child, true},
		{"mtime max disabled", amhelp.MachGroupFilter{MtimeMax: 0}, child, true},
		{
			"mtime states",
			amhelp.MachGroupFilter{MtimeMin: 1, MtimeStates: am.S{"Bar"}},
			child, true,
		},
		{
			"mtime states mismatch",
			amhelp.MachGroupFilter{MtimeMin: 1, MtimeStates: am.S{"Foo"}},
			child, false,
		},
		{
			"other mach",
			amhelp.MachGroupFilter{StatesActive: am.S{"Baz"}},
			other, true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, tt.filter.Matches(tt.mach))
		})
	}
}

func TestMachGroupFilterFilter(t *testing.T) {
	machs := []am.Api{
		newTestMach(t, "m1", "", "Foo"),
		newTestMach(t, "m2", "", "Foo"),
		newTestMach(t, "m3", "", "Foo"),
	}

	t.Run("no pagination", func(t *testing.T) {
		filter := &amhelp.MachGroupFilter{}
		assert.Len(t, amhelp.MachGroup(machs).Filter(filter), 3)
	})

	t.Run("limit", func(t *testing.T) {
		filter := &amhelp.MachGroupFilter{Limit: 2}
		assert.Len(t, amhelp.MachGroup(machs).Filter(filter), 2)
	})

	t.Run("start idx", func(t *testing.T) {
		filter := &amhelp.MachGroupFilter{StartIdx: 1}
		got := amhelp.MachGroup(machs).Filter(filter)
		assert.Len(t, got, 2)
		assert.Equal(t, "m2", got[0].Id())
	})

	t.Run("filter + pagination", func(t *testing.T) {
		filter := &amhelp.MachGroupFilter{IdSuffix: "2", Limit: 1}
		got := amhelp.MachGroup(machs).Filter(filter)
		assert.Len(t, got, 1)
		assert.Equal(t, "m2", got[0].Id())
	})
}

func TestRelationsMatrix(t *testing.T) {
	schema := am.Schema{
		"A": {Add: am.S{"B"}},
		"B": {Require: am.S{"A"}},
		"C": {Remove: am.S{"B"}},
	}

	matrix, err := amhelp.RelationsMatrixSchema(
		schema, am.S{"A", "B", "C"})
	assert.NoError(t, err)
	assert.Len(t, matrix, 2+3+2)
	for _, row := range matrix {
		assert.Len(t, row, 3)
	}

	// header and footer rows are marked
	assert.Equal(t, -1, matrix[0][0])
	assert.Equal(t, -1, matrix[1][0])
	assert.Equal(t, -1, matrix[5][0])
	assert.Equal(t, -1, matrix[6][0])

	// relations
	assert.Equal(t, int(am.RelationAdd), matrix[2+0][1])
	assert.Equal(t, int(am.RelationRequire), matrix[2+1][0])
	assert.Equal(t, int(am.RelationRemove), matrix[2+2][1])

	// machine wrapper
	mach := am.New(context.Background(), schema, nil)
	defer mach.Dispose()
	matrix, err = amhelp.RelationsMatrix(mach)
	assert.NoError(t, err)
	assert.Len(t, matrix, 2+len(mach.StateNames())+2)
}

func TestTransitionMatrix(t *testing.T) {
	index := am.S{"A", "B", "C"}
	tx := &am.Transition{
		TimeBefore: am.Time{1, 0, 0},
		TimeAfter:  am.Time{1, 2, 0},
		Steps: []*am.Step{
			{
				Type:         am.StepSet,
				FromStateIdx: 0,
				ToStateIdx:   1,
			},
		},
	}

	matrix, err := amhelp.TransitionMatrix(tx, nil, index, am.S{"B"})
	assert.NoError(t, err)
	assert.Len(t, matrix, 2+3+2)
	for _, row := range matrix {
		assert.Len(t, row, 3)
	}

	// row 0: currently set, row 1: called
	assert.Equal(t, 1, matrix[0][0])
	assert.Equal(t, 0, matrix[0][1])
	assert.Equal(t, 0, matrix[1][0])
	assert.Equal(t, 1, matrix[1][1])

	// steps: A -> B
	assert.Equal(t, int(am.StepSet), matrix[2+1][0])

	// ticks and active after
	assert.Equal(t, 1, matrix[5][0])
	assert.Equal(t, 2, matrix[5][1])
	assert.Equal(t, 1, matrix[6][0])
	assert.Equal(t, 0, matrix[6][1])

	// previous transition tick diff
	prev := &am.Transition{TimeAfter: am.Time{1, 1, 0}}
	matrix, err = amhelp.TransitionMatrix(tx, prev, index, am.S{"B"})
	assert.NoError(t, err)
	assert.Equal(t, 1, matrix[5][1])

	// nil tx
	_, err = amhelp.TransitionMatrix(nil, nil, index)
	assert.Error(t, err)
}
