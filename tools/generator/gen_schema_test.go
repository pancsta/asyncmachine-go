package generator

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/pancsta/asyncmachine-go/tools/generator/cli"
)

type FixtureGroupsSuper struct {
	GroupB S
	GroupA S
}

type FixtureGroups struct {
	*FixtureGroupsSuper
	GroupC S
}

func TestExtractGroupsOrdered(t *testing.T) {
	groups := &FixtureGroups{
		FixtureGroupsSuper: &FixtureGroupsSuper{
			GroupB: S{"B"},
			GroupA: S{"A"},
		},
		GroupC: S{"C"},
	}

	// order must be stable across map iterations
	for range 20 {
		ordered := ExtractGroupsOrdered(groups)
		names := make([]string, 0, len(ordered))
		for _, group := range ordered {
			names = append(names, group.Name)
		}
		assert.Equal(t, []string{"GroupB", "GroupA", "GroupC"}, names)
	}

	// the unordered API keeps working
	assert.Equal(t, map[string]S{
		"GroupA": {"A"},
		"GroupB": {"B"},
		"GroupC": {"C"},
	}, ExtractGroups(groups))
}

func TestSchemaOutputNoReflect(t *testing.T) {
	ctx := context.Background()
	newGen := func(noReflect bool) *SchemaGenerator {
		gen, err := NewSchemaGenerator(ctx, cli.SchemaParams{
			States: "State1",
			SchemaParamsCommon: cli.SchemaParamsCommon{
				Name:      "MyMach",
				NoReflect: noReflect,
			},
		})
		require.NoError(t, err)
		return gen
	}

	out := newGen(true).Output()
	assert.Contains(t, out, "//go:build !tinygo && !noreflect")
	assert.Contains(t, out, "//go:generate go run ./gen")

	out = newGen(false).Output()
	assert.NotContains(t, out, "//go:build")
	assert.NotContains(t, out, "//go:generate")
}
