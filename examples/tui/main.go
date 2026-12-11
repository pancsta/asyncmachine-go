package main

import (
	"context"
	"time"

	"github.com/joho/godotenv"
	"github.com/pancsta/cview"

	"github.com/pancsta/asyncmachine-go/examples/tui/states"
	amhelp "github.com/pancsta/asyncmachine-go/pkg/helpers"
	am "github.com/pancsta/asyncmachine-go/pkg/machine"
)

var ss = states.TuiStates

func init() {
	_ = godotenv.Load()
}

func main() {
	ctx := context.Background()

	handlers := &tui{}
	mach, err := am.NewCommon(ctx, "tui", states.TuiSchema, ss.Names(),
		handlers, nil, nil)
	if err != nil {
		panic(err)
	}
	handlers.Mach = mach

	// create the app before Start, so cview's app handlers are bound when the
	// Start transition runs
	app, err := cview.NewApplicationWithMach(mach)
	if err != nil {
		panic(err)
	}
	handlers.App = app
	amhelp.MachDebugEnv(mach)

	mach.Add1(ss.Start, nil)
	select {
	case <-mach.WhenDisposed():
	case <-mach.WhenNot1(ss.Start, nil):
	}
}

// TUI

type tui struct {
	*am.ExceptionHandler

	Mach *am.Machine
	App  *cview.Application
}

// handlers

var _ = ss.Start

func (t *tui) StartState(e *am.Event) {
	ctx := t.Mach.NewStateCtx(ss.Start)

	t.App.EnableMouse(true)
	t.App.SetAfterResizeFunc(func(width int, height int) {
		t.Mach.Go(ctx, func() {
			time.Sleep(time.Millisecond * 300)
			t.Mach.Add1(ss.Resized, nil)
		})
	})

	// set the root before cview's StartState initializes the screen
	t.App.SetRoot(t.initUi(), true)

	// post-start ops
	t.Mach.Go(ctx, func() {
		// TODO
	})
}

// methods

func (t *tui) initUi() cview.Primitive {
	newPrimitive := func(text string) cview.Primitive {
		tv := cview.NewTextView()
		tv.SetTextAlign(cview.AlignCenter)
		tv.SetText(text)
		return tv
	}
	menu := newPrimitive("Menu")
	main := newPrimitive("Main content")
	sideBar := newPrimitive("Side Bar")

	grid := cview.NewGrid()
	grid.SetRows(3, 0, 3)
	grid.SetColumns(30, 0, 30)
	grid.SetBorders(true)
	grid.AddItem(newPrimitive("Header"), 0, 0, 1, 3, 0, 0, false)
	grid.AddItem(newPrimitive("Footer"), 2, 0, 1, 3, 0, 0, false)

	// Layout for screens narrower than 100 cells (menu and side bar are hidden).
	grid.AddItem(menu, 0, 0, 0, 0, 0, 0, false)
	grid.AddItem(main, 1, 0, 1, 3, 0, 0, false)
	grid.AddItem(sideBar, 0, 0, 0, 0, 0, 0, false)

	// Layout for screens wider than 100 cells.
	grid.AddItem(menu, 1, 0, 1, 1, 0, 100, false)
	grid.AddItem(main, 1, 1, 1, 1, 0, 100, false)
	grid.AddItem(sideBar, 1, 2, 1, 1, 0, 100, false)

	return grid
}
