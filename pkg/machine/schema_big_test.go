//go:build !tinygo

package machine

import (
	"fmt"
	"slices"
	"strings"
	"testing"
)

// Pacman-inspired nested schema fixture, based on
// secai/examples/pacman/states/ss_pacman.go.

type TestPacmanFixtureCellStatesDef struct {
	*StatesBaseNested

	Ghost  string
	Reward string
	Power  string
	Wall   string
	Space  string
	Pacman string
}

type TestPacmanFixtureRowStatesDef struct {
	*StatesBaseNested

	Col1  *TestPacmanFixtureCellStatesDef
	Col2  *TestPacmanFixtureCellStatesDef
	Col3  *TestPacmanFixtureCellStatesDef
	Col4  *TestPacmanFixtureCellStatesDef
	Col5  *TestPacmanFixtureCellStatesDef
	Col6  *TestPacmanFixtureCellStatesDef
	Col7  *TestPacmanFixtureCellStatesDef
	Col8  *TestPacmanFixtureCellStatesDef
	Col9  *TestPacmanFixtureCellStatesDef
	Col10 *TestPacmanFixtureCellStatesDef
	Col11 *TestPacmanFixtureCellStatesDef
	Col12 *TestPacmanFixtureCellStatesDef
	Col13 *TestPacmanFixtureCellStatesDef
	Col14 *TestPacmanFixtureCellStatesDef
	Col15 *TestPacmanFixtureCellStatesDef
	Col16 *TestPacmanFixtureCellStatesDef
	Col17 *TestPacmanFixtureCellStatesDef
	Col18 *TestPacmanFixtureCellStatesDef
	Col19 *TestPacmanFixtureCellStatesDef
	Col20 *TestPacmanFixtureCellStatesDef
}

type TestPacmanFixtureLocationStatesDef struct {
	*StatesBaseNested

	Center       string
	TopLeft      string
	TopCenter    string
	TopRight     string
	Right        string
	BottomRight  string
	BottomCenter string
	BottomLeft   string
	Left         string
}

type TestPacmanFixtureBaseStatesDef struct {
	*StatesBase

	BaseState string
}

type TestPacmanFixtureStatesDef struct {
	*StatesBase

	Row1 *TestPacmanFixtureRowStatesDef
	Row2 *TestPacmanFixtureRowStatesDef
	Row3 *TestPacmanFixtureRowStatesDef
	Row4 *TestPacmanFixtureRowStatesDef
	Row5 *TestPacmanFixtureRowStatesDef
	Row6 *TestPacmanFixtureRowStatesDef
	Row7 *TestPacmanFixtureRowStatesDef

	PacmanMove   string
	GhostTick    string
	PacmanAttack string
	Refresh      string
	GameOver     string
	GameWon      string

	Ghost2FieldsAway string
	GhostLeft        string
	GhostRight       string
	GhostDown        string
	GhostUp          string
	LocRecalc        string

	LocPacman *TestPacmanFixtureLocationStatesDef
	LocGhost1 *TestPacmanFixtureLocationStatesDef
	LocGhost2 *TestPacmanFixtureLocationStatesDef

	AIPacman string
	NextMove string

	*TestPacmanFixtureBaseStatesDef
}

func TestPacmanNestedGroups(t *testing.T) {
	ss := NewStates(TestPacmanFixtureStatesDef{})
	groups, order := ss.StateGroups()
	names := ss.Names()

	expectedOrder := []string{
		"self", "nested", "self+nested",
		"Row1", "Row2", "Row3", "Row4", "Row5", "Row6", "Row7",
		"LocPacman", "LocGhost1", "LocGhost2",
		"TestPacmanFixtureBaseStatesDef",
	}
	assert.Equal(t, expectedOrder, order)

	// self contains only direct root states, while embedded schemas are separate
	assert.ElementsMatch(t, names.Index(S{
		"PacmanMove", "GhostTick", "PacmanAttack", "Refresh", "GameOver",
		"GameWon", "Ghost2FieldsAway", "GhostLeft", "GhostRight",
		"GhostDown", "GhostUp", "LocRecalc", "AIPacman", "NextMove",
	}), groups["self"])
	assert.Len(t, groups["TestPacmanFixtureBaseStatesDef"], 1)
	assert.Equal(t, []int{names.Index1("BaseState")},
		groups["TestPacmanFixtureBaseStatesDef"])

	// one group per top-level nested schema, containing the whole subtree
	for row := 1; row <= 7; row++ {
		group := fmt.Sprintf("Row%d", row)
		assert.Len(t, groups[group], 120)
		for _, idx := range groups[group] {
			assert.True(t, strings.HasPrefix(names[idx], group),
				"%s contains %s", group, names[idx])
		}
	}

	for _, group := range []string{"LocPacman", "LocGhost1", "LocGhost2"} {
		assert.Len(t, groups[group], 9)
		for _, idx := range groups[group] {
			assert.True(t, strings.HasPrefix(names[idx], group),
				"%s contains %s", group, names[idx])
		}
	}

	// deeper nested schemas must not become top-level groups
	assert.False(t, slices.Contains(order, "Col1"))
	assert.False(t, slices.Contains(order, "Col20"))

	// nested contains all nested states, but no self or embedded states
	assert.Len(t, groups["nested"], 7*20*6+3*9)
	for _, idx := range groups["self"] {
		assert.False(t, slices.Contains(groups["nested"], idx))
	}
	assert.False(t, slices.Contains(groups["nested"], names.Index1("BaseState")))

	// self+nested contains self and nested, but no embedded states
	expectedSelfNested := slices.Concat(groups["self"], groups["nested"])
	assert.ElementsMatch(t, expectedSelfNested, groups["self+nested"])
	assert.False(t, slices.Contains(
		groups["self+nested"], names.Index1("BaseState")))
}

type TestNestedFixtureLeafStatesDef struct {
	*StatesBaseNested

	Leaf string
}

type TestNestedFixtureChildStatesDef struct {
	*StatesBaseNested

	Child string
	Leaf  *TestNestedFixtureLeafStatesDef
}

// TestNestedFixtureRootStatesDef is the minimal direct+nested case for one
// schema level.
type TestNestedFixtureRootStatesDef struct {
	*StatesBase

	Root  string
	Child *TestNestedFixtureChildStatesDef
}

func TestNestedGroupsSelfAndNested(t *testing.T) {
	ss := NewStates(TestNestedFixtureRootStatesDef{})
	groups, order := ss.StateGroups()
	names := ss.Names()

	assert.Equal(t, []string{"self", "nested", "self+nested", "Child"}, order)

	// Child contains its own state and the deeper nested state
	assert.Equal(t, []int{
		names.Index1("ChildChild"), names.Index1("ChildLeafLeaf"),
	}, groups["Child"])
	assert.Equal(t, []int{names.Index1("Root")}, groups["self"])
	assert.Equal(t, []int{
		names.Index1("ChildChild"), names.Index1("ChildLeafLeaf"),
	}, groups["nested"])
	assert.Equal(t, []int{
		names.Index1("Root"),
		names.Index1("ChildChild"), names.Index1("ChildLeafLeaf"),
	}, groups["self+nested"])
}

type TestLegacyNestedStatesDef struct {
	*StatesBase

	Legacy string
}

type TestLegacyRootStatesDef struct {
	*StatesBase

	Child *TestLegacyNestedStatesDef
}

func TestNestedLegacyException(t *testing.T) {
	ss := NewStates(TestLegacyRootStatesDef{})
	names := ss.Names()

	// legacy nested StatesBase keeps working, but points at the global
	// Exception state instead of creating a prefixed one
	assert.Equal(t, StateException, ss.Child.Exception)
	assert.Equal(t, "Child", ss.Child.Prefix())
	assert.Equal(t, "ChildLegacy", ss.Child.Legacy)
	assert.True(t, names.Has(StateException))
	assert.False(t, names.Has("ChildException"))

	exceptionCount := 0
	for _, name := range names {
		if name == StateException {
			exceptionCount++
		}
	}
	assert.Equal(t, 1, exceptionCount)
}

func TestNoNestedGroups(t *testing.T) {
	ss := NewStates(TestGroups2Def{})
	groups, order := ss.StateGroups()

	assert.Equal(t, []string{
		"self", "TestGroups1Def", "TestGroups0Def",
	}, order)
	assert.False(t, slices.Contains(order, "nested"))
	assert.False(t, slices.Contains(order, "self+nested"))

	_, ok := groups["nested"]
	assert.False(t, ok)
	_, ok = groups["self+nested"]
	assert.False(t, ok)
}
