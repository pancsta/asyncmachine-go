package visualizer

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	am "github.com/pancsta/asyncmachine-go/pkg/machine"
)

const testSchema = `Start:
  add:
    - Foo
    - Bar
Foo:
  remove:
    - Bar
Bar:
  remove:
    - Foo
Baz:
`

// newTestVis imports a small YAML schema into a new Visualizer.
func newTestVis(t *testing.T) (*Visualizer, string) {
	t.Helper()

	filename := filepath.Join(t.TempDir(), "testmach.yml")
	if err := os.WriteFile(filename, []byte(testSchema), 0o644); err != nil {
		t.Fatal(err)
	}

	vis, err := New(t.Context(), "test")
	if err != nil {
		t.Fatal(err)
	}
	vis.Mach.Add1(ss.Start, nil)
	if err := vis.ImportSchema(filename); err != nil {
		t.Fatal(err)
	}

	return vis, "testmach"
}

func TestSetMachTime(t *testing.T) {
	vis, id := newTestVis(t)

	// short time gets padded with zeros
	if err := vis.SetMachTime(am.Time{1, 0, 1}); err != nil {
		t.Fatal(err)
	}

	mach, ok := vis.Graph.Machines[id]
	if !ok {
		t.Fatalf("machine %s not imported", id)
	}
	// YAML order: Start, Foo, Bar, Baz
	if want := (am.Time{1, 0, 1, 0}); !slices.Equal(mach.Time, want) {
		t.Fatalf("time %v, want %v", mach.Time, want)
	}
	if mach.MTimeSum != 2 {
		t.Fatalf("time sum %d, want 2", mach.MTimeSum)
	}

	// too many ticks
	if err := vis.SetMachTime(am.Time{1, 2, 3, 4, 5}); err == nil {
		t.Fatal("expected an error for too many ticks")
	}
}

func TestRenderActiveStates(t *testing.T) {
	vis, id := newTestVis(t)

	// Start + Foo active
	if err := vis.SetMachTime(am.Time{1, 1}); err != nil {
		t.Fatal(err)
	}

	PresetSingle(vis.R)
	vis.R.RenderStart = true
	vis.R.RenderMachs = []string{id}
	vis.R.OutputFilename = filepath.Join(t.TempDir(), "out")
	vis.R.OutputMermaid = false
	vis.R.OutputD2Layout = D2LayoutNone

	if err := vis.R.GenDiagrams(t.Context()); err != nil {
		t.Fatal(err)
	}

	out, err := os.ReadFile(vis.R.OutputFilename + ".d2")
	if err != nil {
		t.Fatal(err)
	}
	d2 := string(out)

	// active states are marked with the _1 class
	if got := strings.Count(d2, "; _1"); got != 2 {
		t.Fatalf("want 2 active states, got %d:\n%s", got, d2)
	}
}
