package visualizer

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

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
	t.Cleanup(func() {
		vis.Mach.Add1("Disposing", nil)
	})
	vis.Mach.Add1(ss.Start, nil)
	if err := vis.ImportSchema(t.Context(), filename); err != nil {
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

func waitForFile(t *testing.T, path string) os.FileInfo {
	t.Helper()

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		info, err := os.Stat(path)
		if err == nil {
			return info
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("file %s not created", path)

	return nil
}

func TestMachToSvg(t *testing.T) {
	vis, _ := newTestVis(t)
	path := filepath.Join(t.TempDir(), "mach.svg")
	states := vis.Mach.StateNames()[:1]

	if err := vis.MachToSvg(
		t.Context(), vis.Mach, states, path, time.Hour, D2LayoutElk,
	); err != nil {
		t.Fatal(err)
	}
	waitForFile(t, path)

	if !vis.Mach.Is1(ss.RenderingMach) {
		t.Fatal("RenderingMach not active")
	}
	if vis.renderJob == nil {
		t.Fatal("render job missing")
	}
	vis.Mach.Remove1(ss.RenderingMach, nil)

	// the same state set in a different order shares the default path
	p1 := svgPath("mach", am.S{"A", "B"}, "")
	p2 := svgPath("mach", am.S{"B", "A"}, "")
	if p1 != p2 {
		t.Fatalf("state order changed the path: %s vs %s", p1, p2)
	}
}

func TestMachToSvgAlreadyRendering(t *testing.T) {
	vis, _ := newTestVis(t)
	path := filepath.Join(t.TempDir(), "mach.svg")
	states := vis.Mach.StateNames()[:1]

	if err := vis.MachToSvg(
		t.Context(), vis.Mach, states, path, time.Hour, D2LayoutElk,
	); err != nil {
		t.Fatal(err)
	}
	defer vis.Mach.Remove1(ss.RenderingMach, nil)

	if err := vis.MachToSvg(
		t.Context(), vis.Mach, states, path, time.Hour, D2LayoutElk,
	); err == nil {
		t.Fatal("expected an error")
	}
}

func TestMachToSvgSkipsUnchanged(t *testing.T) {
	vis, _ := newTestVis(t)
	path := filepath.Join(t.TempDir(), "mach.svg")
	states := am.S{ss.InitClient}

	if err := vis.MachToSvg(
		t.Context(), vis.Mach, states, path, 20*time.Millisecond, D2LayoutElk,
	); err != nil {
		t.Fatal(err)
	}
	defer vis.Mach.Remove1(ss.RenderingMach, nil)

	before := waitForFile(t, path)
	time.Sleep(80 * time.Millisecond)

	after, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if !before.ModTime().Equal(after.ModTime()) {
		t.Fatal("svg was rewritten without a time change")
	}
}

func TestMachToSvgUpdates(t *testing.T) {
	vis, _ := newTestVis(t)
	path := filepath.Join(t.TempDir(), "mach.svg")
	states := am.S{ss.InitClient}

	if err := vis.MachToSvg(
		t.Context(), vis.Mach, states, path, 20*time.Millisecond, D2LayoutElk,
	); err != nil {
		t.Fatal(err)
	}
	defer vis.Mach.Remove1(ss.RenderingMach, nil)

	before := waitForFile(t, path)
	vis.Mach.Add1(ss.InitClient, am.A{"id": "test"})

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		after, err := os.Stat(path)
		if err == nil && after.ModTime().After(before.ModTime()) {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("svg was not updated")
}

func TestRenderingMachEnd(t *testing.T) {
	vis, _ := newTestVis(t)
	path := filepath.Join(t.TempDir(), "mach.svg")
	states := am.S{ss.InitClient}

	if err := vis.MachToSvg(
		t.Context(), vis.Mach, states, path, 20*time.Millisecond, D2LayoutElk,
	); err != nil {
		t.Fatal(err)
	}
	before := waitForFile(t, path)

	if vis.Mach.Remove1(ss.RenderingMach, nil) == am.Canceled {
		t.Fatal("RenderingMach not removed")
	}
	if vis.Mach.Is1(ss.RenderingMach) {
		t.Fatal("RenderingMach still active")
	}
	if vis.renderJob != nil {
		t.Fatal("render job not cleared")
	}

	vis.Mach.Add1(ss.InitClient, am.A{"id": "test"})
	time.Sleep(80 * time.Millisecond)

	after, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if !before.ModTime().Equal(after.ModTime()) {
		t.Fatal("svg was updated after RenderingMachEnd")
	}
}

func TestImportSchemaErr(t *testing.T) {
	vis, _ := newTestVis(t)

	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	err := vis.ImportSchema(ctx, filepath.Join(t.TempDir(), "missing.yml"))
	if err != context.DeadlineExceeded {
		t.Fatalf("err %v, want %v", err, context.DeadlineExceeded)
	}
	if !vis.Mach.Is1(ss.ErrImporting) {
		t.Fatal("ErrImporting not active")
	}
	if vis.Mach.Is1(ss.ImportingSchema) {
		t.Fatal("ImportingSchema still active")
	}
}

func TestD2LayoutUnmarshalText(t *testing.T) {
	for _, val := range []string{"elk", "ELK", " dagre ", "tala", "none"} {
		var layout D2Layout
		if err := layout.UnmarshalText([]byte(val)); err != nil {
			t.Fatalf("%q: %v", val, err)
		}
	}
	var layout D2Layout
	if err := layout.UnmarshalText([]byte("nope")); err == nil {
		t.Fatal("expected an error")
	}
}
