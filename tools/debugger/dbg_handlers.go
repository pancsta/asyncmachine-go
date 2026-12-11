// TODO ExceptionState: separate error screen with stack trace

package debugger

import (
	"errors"
	"fmt"
	"math"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"time"

	"charm.land/ssh"
	"github.com/pancsta/cview"
	tclive "github.com/pancsta/cview/tcell-livepage"
	"github.com/soheilhy/cmux"
	"golang.org/x/exp/maps"

	"github.com/pancsta/asyncmachine-go/internal/utils"

	amgraph "github.com/pancsta/asyncmachine-go/pkg/graph"
	amhelp "github.com/pancsta/asyncmachine-go/pkg/helpers"
	am "github.com/pancsta/asyncmachine-go/pkg/machine"
	"github.com/pancsta/asyncmachine-go/tools/debugger/states"
	"github.com/pancsta/asyncmachine-go/tools/debugger/types"
)

var _ = ss.ErrGraph

func (d *Debugger) ErrGraphEnter(e *am.Event) bool {
	// ignore graph errs
	return false
}

// TODO Enter

var _ = ss.Start

func (d *Debugger) StartState(e *am.Event) {
	ctx := d.Mach.NewStateCtx(ss.Start)
	view := d.params.StartupView

	// headless SSH mode
	if d.params.UiSsh {
		d.Mach.EvAdd1(e, ss.SshServer, nil)
	}

	d.App.SetAfterResizeFunc(func(width int, height int) {
		d.Mach.Go(ctx, func() {
			time.Sleep(time.Millisecond * 300)
			d.Mach.Add1(ss.Resized, nil)
		})
	})
	// catch ctrl+c
	// d.App.SetInputCapture(func(event *tcell.EventKey) *tcell.EventKey {
	// 	if event.Key() == tcell.KeyCtrlC {
	// 		_ = d.Mach.EvAdd1(e, ss.Disposing, nil)
	// 		return nil
	// 	}
	//
	// 	return event
	// })

	// init the rest
	d.hBindKeyboard()
	d.hInitUiComponents()
	d.hInitLayout()
	// d.hUpdateFocusableList()
	if d.params.EnableMouse {
		d.App.EnableMouse(true)
	}
	if d.params.ViewReader {
		d.Mach.EvAdd1(e, ss.LogReaderEnabled, nil)
	}

	// default filters
	filters := S{ss.FilterChecks}
	if d.params.Filters.SkipOutGroup {
		filters = append(filters, ss.FilterOutGroup)
	}
	d.Mach.EvAdd(e, filters, nil)

	// the cview app is driven by the same machine, so its event loop starts
	// with the Start state
	d.App.SetRoot(d.LayoutRoot, true)

	// post-start ops
	d.Mach.Go(ctx, func() {
		// initial view from CLI
		switch view {
		case "tree-matrix":
			d.Mach.Add1(ss.TreeMatrixView, nil)
		case "matrix":
			d.Mach.Add1(ss.MatrixView, nil)
		}

		// go directly to Ready when data empty
		if len(d.Clients) <= 0 {
			d.Mach.Add1(ss.Ready, nil)
			return
		}

		// init imported data
		d.buildClientList(-1)
		d.Mach.Add1(ss.Ready, nil)
	})

	// servers TODO extract, wait for listening

	if d.ServerMux != nil {
		d.Mach.Go(ctx, func() {
			if err := d.ServerMux.Serve(); err != nil &&
				!errors.Is(err, cmux.ErrListenerClosed) &&
				!errors.Is(err, cmux.ErrServerClosed) {

				d.Mach.EvAddErr(e, err, nil)
			}
		})
	}

	if d.ServerHttp != nil {
		if d.tracePage != nil {
			d.ServerHttp.Handler.(*http.ServeMux).Handle(
				"/traces/", d.tracePage.NewHandler())
		}

		if d.livepageHandler != nil {
			d.ServerHttp.Handler.(*http.ServeMux).Handle(
				livepagePrefix+"/", d.livepageHandler)
			d.params.Print("\nLivepage: http://%s%s\n\n",
				d.params.AddrHttp, livepagePrefix)
		}

		if d.params.UiMcp {
			mcp, err := newMcpServer(d)
			if err != nil {
				d.Mach.Log("Error: %s", err)
				return
			}
			d.ServerHttp.Handler.(*http.ServeMux).Handle("/mcp", mcp.Http)
		}

		d.Mach.Go(ctx, func() {
			if err := d.ServerHttp.ListenAndServe(); err != nil &&
				err != http.ErrServerClosed {

				d.Mach.EvAddErr(e, err, nil)
			}
		})
	}

	// handle markers
	if d.params.ImportData != "" {
		d.hBuildMarkersIndex()
		d.hUpdateTimelineMarker()
	}
}

func (d *Debugger) StartEnd(e *am.Event) {
	// finalize the screen (or stop the app when Start is still active)
	d.App.Stop()

	// quitting removes Start (e.g. via App.Stop), so dispose the debugger
	// machine as well
	if d.Mach.Not1(ss.Disposing) && d.Mach.Not1(ss.Disposed) {
		d.Mach.EvAdd1(e, ss.Disposing, nil)
	}
}

var _ = ss.Ready

func (d *Debugger) ReadyState(e *am.Event) {
	d.heartbeatT = time.NewTicker(heartbeatInterval)
	ctx := d.Mach.NewStateCtx(ss.Ready)

	// late options
	// TODO move to hSetParams?
	if d.params.ViewNarrow {
		d.Mach.EvAdd1(e, ss.UserNarrowLayout, nil)
	}
	d.hSyncOptsTimelines()
	// TODO merge mut once partial acceptance lands
	d.Mach.EvAdd1(e, ss.DiagramsGraphRendering, nil)
	d.Mach.EvAdd1(e, ss.DiagramsMachRendering, nil)
	d.Mach.EvAdd1(e, ss.DiagramsStateRendering, nil)
	if d.params.ViewRain {
		d.Mach.EvAdd1(e, ss.MatrixRain, nil)
	}
	if d.params.TailMode {
		d.Mach.EvAdd1(e, ss.TailMode, nil)
	}

	// TODO merge parsing with addr bar
	if addr, err := types.ParseMachUrl(d.params.MachUrl); err == nil {
		go d.GoToMachAddress(addr, false, true)
	}

	// initial focus TODO def focus
	d.Mach.EvAdd(e, S{ss.AfterFocus, ss.ClientListFocused}, Pass(&A{
		FocusPrimitive: d.clientList,
	}))

	// unblock
	d.Mach.Fork(ctx, e, func() {
		for {
			select {
			case <-d.heartbeatT.C:
				d.Mach.Add1(ss.Heartbeat, nil)

			case <-ctx.Done():
				d.heartbeatT.Stop()
				return
			}
		}
	})

	// select imported client TODO
	if len(d.Clients) > 0 &&
		!d.Mach.Any1(ss.ClientSelected, ss.SelectingClient) &&
		d.params.MachUrl == "" {

		c := d.Clients[maps.Keys(d.Clients)[0]]
		d.Mach.EvAdd1(e, ss.SelectingClient, Pass(&A{
			ClientId: c.Id,
		}))
	}
}

func (d *Debugger) ReadyEnd(e *am.Event) {
	d.heartbeatT.Stop()
}

var _ = ss.Heartbeat

func (d *Debugger) HeartbeatState(e *am.Event) {
	ctx := d.Mach.NewStateCtx(ss.Ready)
	d.Mach.EvRemove1(e, ss.Heartbeat, nil)
	d.Mach.Fork(ctx, e, func() {
		amhelp.AskEvAdd1(e, d.Mach, ss.GcMsgs, nil)
	})
}

var _ = ss.StateNameSelected

func (d *Debugger) StateNameSelectedEnter(e *am.Event) bool {
	args := am.ParseArgs[A](e.Args)
	return args.State != ""
}

func (d *Debugger) StateNameSelectedState(e *am.Event) {
	state := am.ParseArgs[A](e.Args).State
	ctx := d.Mach.NewStateCtx(ss.StateNameSelected)
	c := d.C

	c.SelectedState = state
	d.selectedState.Store(&c.SelectedState)

	switch d.Mach.Switch(states.DebuggerGroups.Views) {

	case ss.TreeLogView:
		d.hUpdateSchemaTree()

	case ss.TreeMatrixView:
		d.hUpdateSchemaTree()
		d.hUpdateMatrix()

	case ss.MatrixView:
		d.hUpdateMatrix()
	}

	d.hUpdateStatusBar()
	d.hUpdateTraces(ctx)
	d.hDraw()
	d.hScheduleJsonlUpdate()

	// diagrams
	d.Mach.GoAfter(ctx, time.Second, func() {
		if err := d.diagramsMachUpdating(ctx); err != nil {
			d.Mach.EvAddErrState(e, ss.ErrDiagrams, err, nil)
			return
		}
	})
	d.Mach.GoAfter(ctx, time.Second, func() {
		if err := d.diagramsStateUpdating(ctx); err != nil {
			d.Mach.EvAddErrState(e, ss.ErrDiagrams, err, nil)
			return
		}
	})
}

func (d *Debugger) StateNameSelectedEnd(e *am.Event) {
	if d.C != nil {
		d.C.SelectedState = ""
		// diagrams
		ctx := d.Mach.NewStateCtx(ss.StateNameSelected)
		d.Mach.GoAfter(ctx, time.Second, func() {
			d.Mach.EvAddErrState(e, ss.ErrDiagrams,
				d.diagramsMachUpdating(ctx), nil)
		})
	}
	d.selectedState.Store(new(string))
	d.hUpdateSchemaTree()
	d.hUpdateStatusBar()
	d.hUpdateTraces(d.Mach.Context())
	d.hDraw()
	d.hScheduleJsonlUpdate()
}

var _ = ss.Playing

func (d *Debugger) PlayingState(e *am.Event) {
	ctx := d.Mach.NewStateCtx(ss.Playing)
	if d.playTimer == nil {
		d.playTimer = time.NewTicker(playInterval)
	} else {
		// TODO dont reset if resuming after switching clients
		d.playTimer.Reset(playInterval)
	}

	// initial play step
	if d.Mach.Is1(ss.TimelineMarkersFocused) {
		d.Mach.EvAdd1(e, ss.FwdMarker, nil)
	} else {
		d.Mach.EvAdd1(e, ss.Fwd, nil)
	}
	d.hUpdateToolbar()

	d.Mach.Fork(ctx, e, func() {
		for ctx.Err() == nil {
			select {
			case <-ctx.Done(): // expired

			case <-d.playTimer.C:

				if d.Mach.Is1(ss.TimelineMarkersFocused) {
					d.Mach.Add1(ss.FwdMarker, nil)
				} else {
					d.Mach.Add1(ss.Fwd, nil)
				}
			}
		}
	})
}

func (d *Debugger) PlayingEnd(e *am.Event) {
	d.playTimer.Stop()
	d.hUpdateToolbar()
}

var _ = ss.Paused

func (d *Debugger) PausedState(e *am.Event) {
	// TODO stop scrolling the log when coming from TailMode (confirm)
	d.hUpdateTxBars()
	d.hDraw()
}

var _ = ss.TailMode

func (d *Debugger) TailModeState(e *am.Event) {
	d.hSetCursor1(e, &A{
		Cursor1:    len(d.C.MsgTxs),
		FilterBack: true,
	})
	d.hUpdateMatrix()
	d.hUpdateClientList()
	d.hUpdateToolbar()
	// needed bc tail mode if carried over via SelectingClient
	d.hRedrawFull(true)
}

func (d *Debugger) TailModeEnd(e *am.Event) {
	d.hUpdateMatrix()
	d.hUpdateToolbar()
	d.hRedrawFull(true)
}

var _ = ss.Redraw

func (d *Debugger) RedrawState(e *am.Event) {
	d.Mach.EvRemove1(e, ss.Redraw, nil)
	immediate := am.ParseArgs[A](e.Args).Immediate
	d.hRedrawFull(immediate)
}

// ///// FWD / BACK

var _ = ss.UserFwd

func (d *Debugger) UserFwdState(e *am.Event) {
	d.Mach.EvRemove1(e, ss.UserFwd, nil)
}

var _ = ss.Fwd

func (d *Debugger) FwdEnter(e *am.Event) bool {
	args := am.ParseArgs[A](e.Args)
	amount := max(args.Amount, 1)
	return d.C.CursorTx1+amount <= len(d.C.MsgTxs)
}

func (d *Debugger) FwdState(e *am.Event) {
	d.Mach.EvRemove1(e, ss.Fwd, nil)
	c := d.C

	args := am.ParseArgs[A](e.Args)
	amount := max(args.Amount, 1)

	d.hSetCursor1(e, &A{
		Cursor1: c.CursorTx1 + amount,
	})
	if d.Mach.Is1(ss.Playing) && c.CursorTx1 == len(c.MsgTxs) {
		d.Mach.EvRemove1(e, ss.Playing, nil)
	}

	// sidebar for errs
	d.hUpdateClientList()
	d.hRedrawFull(false)
}

var _ = ss.UserBack

func (d *Debugger) UserBackState(e *am.Event) {
	d.Mach.EvRemove1(e, ss.UserBack, nil)
}

var _ = ss.Back

func (d *Debugger) BackEnter(e *am.Event) bool {
	args := am.ParseArgs[A](e.Args)
	amount := max(args.Amount, 1)
	return d.C.CursorTx1-amount >= 0
}

func (d *Debugger) BackState(e *am.Event) {
	d.Mach.EvRemove1(e, ss.Back, nil)

	args := am.ParseArgs[A](e.Args)
	amount := max(args.Amount, 1)

	d.hSetCursor1(e, &A{
		Cursor1:    d.C.CursorTx1 - amount,
		FilterBack: true,
	})

	// sidebar for errs
	d.hUpdateClientList()
	d.hRedrawFull(false)
}

// ///// STEP BACK / FWD

var _ = ss.UserFwdMarker

func (d *Debugger) UserFwdMarkerState(e *am.Event) {
	d.Mach.EvRemove1(e, ss.UserFwdMarker, nil)
}

var _ = ss.FwdMarker

func (d *Debugger) FwdMarkerEnter(e *am.Event) bool {
	return len(d.markers) > 0
}

func (d *Debugger) FwdMarkerState(e *am.Event) {
	d.Mach.EvRemove1(e, ss.FwdMarker, nil)
	d.hFwdMarker(e)
}

var _ = ss.UserBackMarker

func (d *Debugger) UserBackMarkerState(e *am.Event) {
	d.Mach.EvRemove1(e, ss.UserBackMarker, nil)
}

var _ = ss.BackMarker

func (d *Debugger) BackMarkerEnter(e *am.Event) bool {
	return len(d.markers) > 0
}

func (d *Debugger) BackMarkerState(e *am.Event) {
	d.Mach.EvRemove1(e, ss.BackMarker, nil)
	d.hBackMarker(e)
}

var _ = ss.ToggleMark

func (d *Debugger) ToggleMarkState(e *am.Event) {
	tx := d.hCurrentTx()
	if tx == nil {
		return
	}
	if d.C.TxIsMarked(tx.ID) {
		d.C.TxMark(tx.ID, false)
	} else {
		d.C.TxMark(tx.ID, true)
	}

	d.hBuildMarkersIndex()

	// TODO notif status bar with marker number base-1

	// render
	d.hUpdateTimelineTx()
	d.hUpdateTimelineMarker()
	d.hUpdateToolbar()
	d.hDraw()
}

var _ = ss.Toolbar1Focused

func (d *Debugger) Toolbar1FocusedState(e *am.Event) {
	d.toolbars[0].SetBackgroundColor(d.hGetFocusColor())
	d.hUpdateToolbar()
}

func (d *Debugger) Toolbar1FocusedEnd(e *am.Event) {
	d.toolbars[0].SetBackgroundColor(cview.Styles.PrimitiveBackgroundColor)
	d.hUpdateToolbar()
}

var _ = ss.Toolbar2Focused

func (d *Debugger) Toolbar2FocusedState(e *am.Event) {
	d.toolbars[1].SetBackgroundColor(d.hGetFocusColor())
	d.hUpdateToolbar()
}

func (d *Debugger) Toolbar2FocusedEnd(e *am.Event) {
	d.toolbars[1].SetBackgroundColor(cview.Styles.PrimitiveBackgroundColor)
	d.hUpdateToolbar()
}

var _ = ss.Toolbar3Focused

func (d *Debugger) Toolbar3FocusedState(e *am.Event) {
	d.toolbars[2].SetBackgroundColor(d.hGetFocusColor())
	d.hUpdateToolbar()
}

func (d *Debugger) Toolbar3FocusedEnd(e *am.Event) {
	d.toolbars[2].SetBackgroundColor(cview.Styles.PrimitiveBackgroundColor)
	d.hUpdateToolbar()
}

var _ = ss.Toolbar4Focused

func (d *Debugger) Toolbar4FocusedState(e *am.Event) {
	d.toolbars[3].SetBackgroundColor(d.hGetFocusColor())
	d.hUpdateToolbar()
}

func (d *Debugger) Toolbar4FocusedEnd(e *am.Event) {
	d.toolbars[3].SetBackgroundColor(cview.Styles.PrimitiveBackgroundColor)
	d.hUpdateToolbar()
}

var _ = ss.AddressFocused

func (d *Debugger) AddressFocusedState(e *am.Event) {
	d.addressBar.SetBackgroundColor(d.hGetFocusColor())
	d.hUpdateToolbar()
}

func (d *Debugger) AddressFocusedEnd(e *am.Event) {
	d.addressBar.SetBackgroundColor(cview.Styles.PrimitiveBackgroundColor)
	d.hUpdateToolbar()
}

var _ = ss.TreeGroupsFocused

func (d *Debugger) TreeGroupsFocusedState(e *am.Event) {
	d.treeGroups.SetBackgroundColor(d.hGetFocusColor())
	d.hUpdateToolbar()
}

func (d *Debugger) TreeGroupsFocusedEnd(e *am.Event) {
	d.treeGroups.SetBackgroundColor(cview.Styles.PrimitiveBackgroundColor)
	d.hUpdateToolbar()
}

var _ = ss.TreeFilterFocused

func (d *Debugger) TreeFilterFocusedState(e *am.Event) {
	d.treeFilterOut.SetBackgroundColor(d.hGetFocusColor())
	d.hUpdateToolbar()
}

func (d *Debugger) TreeFilterFocusedEnd(e *am.Event) {
	d.treeFilterOut.SetBackgroundColor(cview.Styles.PrimitiveBackgroundColor)
	d.hUpdateToolbar()
}

// ///// CONNECTION

var _ = ss.ConnectEvent

func (d *Debugger) ConnectEventEnter(e *am.Event) bool {
	args := am.ParseArgs[A](e.Args)
	if args.MsgStruct == nil || args.ConnId == "" || args.MsgStruct.ID == "" {
		d.Mach.Log("Error: msg_struct malformed\n")
		return false
	}

	return true
}

func (d *Debugger) ConnectEventState(e *am.Event) {
	// initial structure data
	args := am.ParseArgs[A](e.Args)
	msg := args.MsgStruct
	connId := args.ConnId
	var c *Client

	// cleanup removes all previous clients if all are disconnected
	cleanup := false
	if d.params.CleanOnConnect {
		// remove old clients
		cleanup = d.hCleanOnConnect()
	}

	// update existing client
	if existing, ok := d.Clients[msg.ID]; ok {
		if existing.ConnId != "" && existing.ConnId == connId {
			d.Mach.Log("schema changed for %s", msg.ID)
			// TODO use MsgStructPatch
			// TODO keep old revisions
			existing.MsgStruct = msg
			c = existing
			c.ParseSchema()

		} else {
			d.Mach.Log("client %s already exists, overriding", msg.ID)
			d.hRemoveClient(existing.Id)
		}
	}

	// create a new client
	if c == nil {
		c = newClient(connId, msg)
		c.Connected.Store(true)
		d.Clients[msg.ID] = c
	}

	// re-select the last group
	if g := *d.selectedGroup.Load(); g != "" {
		if _, ok := c.MsgStruct.Groups[g]; ok {
			c.SelectedGroup = g
		}
	}

	if !cleanup {
		d.buildClientList(-1)
	}

	// rebuild the UI in case of a cleanup or connect under the same ID
	if cleanup || (d.C != nil && d.C.Id == msg.ID) {
		// select the new (and only) client
		d.C = c
		d.log.Clear()
		d.hUpdateTimelineTx()
		d.hUpdateTxBars()
		d.hUpdateBorderColor()
		d.buildClientList(0)
		// initial build of the schema tree
		d.hBuildSchemaTree()
		d.hUpdateTreeGroups()
		d.hUpdateViews(false)
	}

	// remove the last active client if over the limit
	// TODO prioritize disconns
	if len(d.Clients) > maxClients {
		var (
			lastActiveTime time.Time
			lastActiveID   string
		)
		// TODO get time from msgs
		for id, c := range d.Clients {
			active := c.LastActive()
			if active.After(lastActiveTime) || lastActiveID == "" {
				lastActiveTime = active
				lastActiveID = id
			}
		}
		d.Mach.EvAdd1(e, ss.RemoveClient, Pass(&A{
			ClientId: lastActiveID,
		}))
	}

	// if only 1 client connected, select it
	// if the only client in total, select it
	if len(d.Clients) == 1 || (d.params.SelectConnected &&
		d.hConnectedClients() == 1) {

		d.Mach.EvAdd1(e, ss.SelectingClient, Pass(&A{
			ClientId:      msg.ID,
			FromConnected: true,
		}))
		d.hPrependHistory(&types.MachAddress{MachId: msg.ID})

		// re-select the state
		if selected := *d.selectedState.Load(); selected != "" {
			d.Mach.EvAdd1(e, ss.StateNameSelected, Pass(&A{
				State: selected,
			}))
			// TODO Keep in StateNameSelected behind a flag
			d.hSelectTreeState(selected)
		}
	}

	// first client, tail mode
	if len(d.Clients) == 1 {
		d.Mach.EvAdd1(e, ss.TailMode, nil)
	}

	// graph
	if d.graph != nil {
		_ = d.graph.AddMachine(amgraph.MsgDbgToMach(msg))
		// TODO errors, check for dups, enable once stable
		// if err != nil {
		// d.Mach.EvAddErr(e, err, nil)
		// }
	}
	d.Mach.EvAdd1(e, ss.InitClient, Pass(&A{
		Id: msg.ID,
	}))

	// update graph
	d.hUpdateGraphHash()
	d.Mach.EvAdd1(e, ss.DiagramsGraphRendering, nil)

	d.hDraw()
}

var _ = ss.DisconnectEvent

func (d *Debugger) DisconnectEventEnter(e *am.Event) bool {
	if am.ParseArgs[A](e.Args).ConnId == "" {
		d.Mach.Log("Error: DisconnectEvent malformed\n")
		return false
	}

	return true
}

func (d *Debugger) DisconnectEventState(e *am.Event) {
	d.hUpdateGraphHash()

	connID := am.ParseArgs[A](e.Args).ConnId
	for _, c := range d.Clients {
		if c.ConnId != "" && c.ConnId == connID {
			// mark as disconnected
			c.Connected.Store(false)
			d.Mach.Log("client %s disconnected", c.Id)

			// remove pipes from other clients TODO optimize by following pipes
			for _, c2 := range d.Clients {
				// skip empty
				if len(c2.MsgTxsParsed) == 0 {
					continue
				}

				// TODO create a fake tx, dont overwrite
				lastTx := c2.MsgTxsParsed[len(c2.MsgTxsParsed)-1]
				lastTx.ReaderEntries = slices.DeleteFunc(lastTx.ReaderEntries,
					func(ptr *types.LogReaderEntryPtr) bool {
						entry := c2.GetReaderEntry(ptr.TxId, ptr.EntryIdx)
						return entry != nil && entry.Mach == c.Id
					})
			}

			break
		}
	}

	d.hUpdateBorderColor()
	d.hUpdateAddressBar()
	if d.Mach.Is1(ss.FilterDisconn) {
		d.buildClientList(-1)
	} else {
		d.hUpdateClientList()
	}
	d.hDraw()
}

// ///// CLIENTS

var _ = ss.ClientMsg

func (d *Debugger) ClientMsgEnter(e *am.Event) bool {
	a := am.ParseArgs[A](e.Args)
	return a.MsgsTx != nil && a.ConnIds != nil
}

func (d *Debugger) ClientMsgState(e *am.Event) {
	d.Mach.EvRemove1(e, ss.ClientMsg, nil)

	// TODO make it async via a dedicated goroutine, pushing results to
	//  async multi state ClientMsgDone (if possible)

	cArgs := am.ParseArgs[A](e.Args)
	msgs := cArgs.MsgsTx
	connIds := cArgs.ConnIds
	mach := d.Mach

	// GC in progress - save msgs and parse on next ClientMsgState
	if mach.Is1(ss.GcMsgs) {
		d.msgsDelayed = append(d.msgsDelayed, msgs...)
		d.msgsDelayedConns = append(d.msgsDelayedConns, connIds...)

		return
	}

	// parse pending msgs, if any
	if len(d.msgsDelayed) > 0 {
		msgs = slices.Concat(d.msgsDelayed, msgs)
		connIds = slices.Concat(d.msgsDelayedConns, connIds)
		d.msgsDelayed = nil
		d.msgsDelayedConns = nil
	}

	updateTailMode := false
	updateFirstTx := false
	selectedUpdated := false
	for i, msg := range msgs {

		// debug
		// for _, t := range slices.Concat(msg.LogEntries, msg.PreLogEntries) {
		// 	if strings.Contains(t.Text, "Template ConfigValid") {
		// 		fmt.Println(t.Text)
		// 	}
		// }

		// TODO check tokens
		machId := msg.MachineID
		c := d.Clients[machId]
		if _, ok := d.Clients[machId]; !ok {
			d.Mach.Log("Error: client not found: %s\n", machId)
			continue
		}

		if c.MsgStruct == nil {
			d.Mach.Log("Error: schema missing for %s, ignoring tx\n", machId)
			continue
		}

		// verify it's from the same client
		if c.ConnId != connIds[i] {
			d.Mach.Log("Error: conn_id mismatch for %s, ignoring tx\n", machId)
			continue
		}

		// append and parse the msg
		// TODO scalable storage (support filtering)
		idx := len(c.MsgTxs)
		c.MsgTxs = append(c.MsgTxs, msg)
		d.hParseMsg(c, idx)
		filterOK := d.hFilterTx(c, idx, d.hFiltersFromStates())
		if filterOK {
			c.MsgTxsFiltered = append(c.MsgTxsFiltered, idx)
		}

		if c == d.C {
			selectedUpdated = true
			err := d.hAppendLogEntry(idx)
			if err != nil {
				d.Mach.Log("Error: log append %s\n", err)
				// d.Mach.EvAddErr(e, err, nil)
				return
			}
			if d.Mach.Is1(ss.TailMode) {
				updateTailMode = true
			}

			// update Tx info on the first Tx
			if len(c.MsgTxs) == 1 {
				updateFirstTx = true
			}
		}
	}

	// update graph file
	amgraph.AddErrGraph(e, d.Mach,
		d.hUpdateGraphFile(e))

	// UI updates for the selected client
	if updateTailMode {
		// force the latest tx
		d.hSetCursor1(e, &A{
			Cursor1:    len(d.C.MsgTxs),
			FilterBack: true,
		})
		// sidebar for errs
		d.hUpdateViews(false)
	}

	// update Tx info on the first Tx
	if updateTailMode || updateFirstTx {
		d.hUpdateTxBars()
	}

	// timelines always change
	d.updateClientList()
	d.hUpdateTimelineTx()
	d.hUpdateMatrix()
	d.hUpdateAddressBar()

	if selectedUpdated {
		d.hDraw()
	}
}

// TODO move
func (d *Debugger) hUpdateGraphFile(e *am.Event) error {
	if !d.params.OutputGraph || d.graphFileMgml == nil || d.graphFileMd == nil {
		return nil
	}

	_ = d.graphFileMd.Truncate(0)
	_ = d.graphFileMgml.Truncate(0)

	// clone the current graph TODO optimize
	shot, err := d.graph.Clone()
	if err != nil {
		return err
	}
	inspect, err := shot.Inspect()
	if err != nil {
		return err
	}
	_, _ = d.graphFileMd.WriteAt([]byte(amgraph.Markdown(inspect)), 0)
	_, _ = d.graphFileMgml.WriteAt([]byte(amgraph.Markup(inspect)), 0)

	return nil
}

var _ = ss.RemoveClient

func (d *Debugger) RemoveClientEnter(e *am.Event) bool {
	cid := am.ParseArgs[A](e.Args).ClientId
	_, ok2 := d.Clients[cid]

	return cid != "" && ok2
}

func (d *Debugger) RemoveClientState(e *am.Event) {
	d.Mach.EvAdd1(e, ss.DiagramsGraphRendering, nil)

	cid := am.ParseArgs[A](e.Args).ClientId
	c := d.Clients[cid]

	// clean up
	delete(d.Clients, cid)
	d.hRemoveHistory(c.Id)
	// TODO optimize by removal
	d.hBuildMarkersIndex()

	// if currently selected, switch to the first one
	if c == d.C {
		for id := range d.Clients {
			d.Mach.EvAdd1(e, ss.SelectingClient, Pass(&A{
				ClientId: id,
			}))
			break
		}
		// if last client, unselect
		if len(d.Clients) == 0 {
			d.Mach.EvRemove1(e, ss.ClientSelected, nil)
		}
		d.buildClientList(-1)
	} else {
		d.buildClientList(d.clientList.GetCurrentItemIndex() - 1)
	}

	d.hDraw()
}

var _ = ss.SetGroup

func (d *Debugger) SetGroupEnter(e *am.Event) bool {
	group := am.ParseArgs[A](e.Args).Group
	if group == "" {
		return false
	}

	// extract
	group, _, _ = strings.Cut(group, ":")

	_, ok := d.C.MsgSchemaParsed.Groups[group]
	return group != "" && group != d.C.SelectedGroup && ok
}

func (d *Debugger) SetGroupState(e *am.Event) {
	group := am.ParseArgs[A](e.Args).Group
	c := d.C

	if group == "all" {
		c.SelectedGroup = ""
	} else {
		c.SelectedGroup = strings.Split(group, ":")[0]
	}
	d.selectedGroup.Store(&c.SelectedGroup)
	d.hBuildSchemaTree()
	d.hUpdateSchemaTree()
	// combined mutation TODO make sure log rebuilts without out-of-group
	d.Mach.EvAdd(e, S{
		ss.DiagramsMachRendering,
		ss.DiagramsStateRendering,
		ss.ToolToggled,
		ss.UpdateLogScheduled,
	},
		Pass(&A{
			FilterTxs:     true,
			LogRebuildEnd: len(c.MsgTxs),
		}))
	d.diagSkipGroup.Store(new(string))
	if d.params.OutputDiagGroup == types.ParamsOutDiagGroupSkip {
		d.diagSkipGroup.Store(&group)
	}
}

var _ = ss.SetFilterOut

func (d *Debugger) SetFilterOutState(e *am.Event) {
	filterOut := am.ParseArgs[A](e.Args).FilterOut

	// compile as case-insensitive by default, unless overridden inline
	var re *regexp.Regexp
	if filterOut != "" {
		var err error
		re, err = regexp.Compile("(?i)" + filterOut)
		if err != nil {
			d.Mach.Log("Error: invalid filter-out regexp: %s\n", err)
			return
		}
	}

	d.filterOutStr = filterOut
	d.filterOut.Store(re)
	if d.C == nil {
		return
	}

	d.hBuildSchemaTree()
	d.hUpdateSchemaTree()
	// combined mutation, like SetGroupState
	d.Mach.EvAdd(e, S{
		ss.DiagramsMachRendering,
		ss.DiagramsStateRendering,
		ss.ToolToggled,
		ss.UpdateLogScheduled,
	},
		Pass(&A{
			FilterTxs:     true,
			LogRebuildEnd: len(d.C.MsgTxs),
		}))
}

var _ = ss.SelectingClient

func (d *Debugger) SelectingClientEnter(e *am.Event) bool {
	cid := am.ParseArgs[A](e.Args).ClientId
	// same client
	if d.C != nil && cid == d.C.Id && d.Mach.Is1(ss.ClientSelected) {
		return false
	}
	// does the client exist?
	_, ok2 := d.Clients[cid]

	return len(d.Clients) > 0 && cid != "" && ok2
}

func (d *Debugger) SelectingClientState(e *am.Event) {
	// TODO support tx ID
	args := am.ParseArgs[A](e.Args)
	clientID := args.ClientId
	group := args.Group
	fromConnected := args.FromConnected
	fromPlaying := slices.Contains(e.Transition().StatesBefore(), ss.Playing)

	if d.Clients[clientID] == nil {
		// TODO handle err, remove state
		d.Mach.Log("Error: client not found: %s\n", clientID)

		return
	}

	ctx := d.Mach.NewStateCtx(ss.SelectingClient)
	// select the new default client
	d.C = d.Clients[clientID]
	// re-feed the whole log and pass the context to allow cancelation
	logRebuildEnd := len(d.C.LogMsgs)
	// remain in TailMode after the selection
	wasTailMode := slices.Contains(e.Transition().StatesBefore(), ss.TailMode)

	if group != "" {
		d.C.SelectedGroup = group
	}

	// TODO extract SelectingClientFiltered
	// TODO Remove selecting with a timeout (in case it fails)
	d.Mach.Fork(ctx, e, func() {
		// start with prepping the data
		d.hFilterClientTxs()

		// scroll to the same place as the prev client
		// TODO continue in SelectingClientFilteredState
		d.Mach.Eval("SelectingClientState", func() {
			match := false
			if !wasTailMode {
				match = d.hScrollToTime(e, d.lastScrolledTxTime, true)
			}

			// or scroll to the last one
			if !match {
				d.hSetCursor1(e, &A{
					Cursor1:    len(d.C.MsgTxs),
					FilterBack: true,
				})
			}
		}, ctx)
		if ctx.Err() != nil {
			return // expired
		}

		// TODO diagrams?

		// scroll client list item into view
		d.Mach.Eval("SelectingClientState", func() {
			selOffset := d.hGetSidebarCurrClientIdx()
			offset, _ := d.clientList.GetOffset()
			_, _, _, lines := d.clientList.GetInnerRect()
			if selOffset-offset > lines {
				d.clientList.SetCurrentItem(selOffset)
				d.updateClientList()
			}
		}, ctx)
		if ctx.Err() != nil {
			return // expired
		}

		// rebuild the whole log
		target := am.S{ss.ClientSelected, ss.BuildingLog}
		if wasTailMode {
			target = append(target, ss.TailMode)
		}

		d.Mach.EvAdd(e, target, Pass(&A{
			FromConnected: fromConnected,
			FromPlaying:   fromPlaying,
			LogRebuildEnd: logRebuildEnd,
		}))
	})
}

var _ = ss.ClientSelected

func (d *Debugger) ClientSelectedState(e *am.Event) {
	args := am.ParseArgs[A](e.Args)
	ctx := d.Mach.NewStateCtx(ss.ClientSelected)
	fromConnected := args.FromConnected
	fromPlaying := args.FromPlaying

	if ctx.Err() != nil {
		d.Mach.Log("Error: context expired\n")
		return // expired
	}

	d.Mach.EvAdd(e, S{ss.DiagramsMachRendering, ss.DiagramsStateRendering}, nil)

	// catch up with new log msgs
	for i := max(0, d.logRebuildEnd-1); i < len(d.C.LogMsgs); i++ {
		err := d.hAppendLogEntry(i)
		if err != nil {
			d.Mach.Log("Error: log rebuild %s\n", err)
		}
	}

	// initial build of the schema tree
	d.hBuildSchemaTree()
	d.hUpdateTreeGroups()
	d.hUpdateTimelineTx()
	d.hUpdateTxBars()
	d.hUpdateClientList()
	_ = d.hExportMach()
	if d.Mach.Is1(ss.TreeLogView) || d.Mach.Is1(ss.TreeMatrixView) {
		d.hUpdateSchemaTree()
	}

	// update views
	if d.Mach.Is1(ss.TreeLogView) {
		d.Mach.EvAdd1(e, ss.UpdateLogScheduled, nil)
	}
	if d.Mach.Is1(ss.MatrixView) || d.Mach.Is1(ss.TreeMatrixView) {
		d.hUpdateMatrix()
	}

	// first client connected, set tail mode
	if fromConnected && len(d.Clients) == 1 {
		d.Mach.EvAdd1(e, ss.TailMode, nil)
	} else if fromPlaying {
		d.Mach.EvAdd1(e, ss.Playing, nil)
	}

	// re-select the state
	if selected := *d.selectedState.Load(); selected != "" {
		d.Mach.EvAdd1(e, ss.StateNameSelected, Pass(&A{
			State: selected,
		}))
		// TODO Keep in StateNameSelected behind a flag
		d.hSelectTreeState(selected)
	}
	d.selectedClient.Store(&d.C.Id)
	d.selectedSchemaHash.Store(&d.C.MsgSchemaParsed.Hash)

	d.hUpdateBorderColor()
	d.hUpdateAddressBar()
	d.hScheduleJsonlUpdate()
	d.hDraw()
}

func (d *Debugger) ClientSelectedEnd(e *am.Event) {
	idx := d.Mach.Index1(ss.SelectingClient)
	// clean up, except when switching to SelectingClient
	if !e.Mutation().IsCalled(idx) {
		d.C = nil
	}
	d.selectedClient.Store(new(string))
	d.selectedSchemaHash.Store(new(string))

	d.log.Clear()
	d.treeRoot.ClearChildren()
	d.hRedrawFull(true)
}

var _ = ss.HelpDialog

func (d *Debugger) HelpDialogState(e *am.Event) {
	// re-render for mem stats
	d.hUpdateHelpDialog()
	d.hUpdateFocusableOrder()
	d.hUpdateToolbar()
	d.LayoutRoot.ShowPanel(DialogHelp)
	d.hDraw()
	d.Mach.EvAdd1(e, ss.AfterFocus, Pass(&A{
		FocusPrimitive: d.helpDialogLeft,
	}))
}

func (d *Debugger) HelpDialogEnd(e *am.Event) {
	d.LayoutRoot.HidePanel(DialogHelp)
	d.Mach.EvRemove1(e, ss.DialogFocused, nil)
}

var _ = ss.ExportDialog

func (d *Debugger) ExportDialogState(e *am.Event) {
	d.LayoutRoot.ShowPanel(DialogExport)
	d.hDraw()
	d.Mach.EvAdd(e, am.S{ss.UpdateFocus, ss.DialogFocused}, nil)
}

func (d *Debugger) ExportDialogEnd(e *am.Event) {
	d.LayoutRoot.HidePanel(DialogExport)
	d.Mach.EvRemove1(e, ss.DialogFocused, nil)
}

var _ = ss.DialogFocused

func (d *Debugger) DialogFocusedEnd(e *am.Event) {
	tx := e.Transition()
	diff := am.StatesDiff(states.DebuggerGroups.Dialog, tx.TargetStates())
	if len(diff) == len(states.DebuggerGroups.Dialog) {
		// all dialogs closed, show main
		d.hUpdateToolbar()

		// focus prev one
		_, state := d.hBoxFromPrimitive(d.preModalFocus)
		if state != "" {
			d.Mach.EvAdd(e, am.S{ss.UpdateFocus, state}, nil)
		}

		d.hDraw()
	}
}

var _ = ss.MatrixView

func (d *Debugger) MatrixViewState(e *am.Event) {
	d.hDrawViews()
	d.hUpdateToolbar()
}

func (d *Debugger) MatrixViewEnd(e *am.Event) {
	d.hDrawViews()
	d.hUpdateToolbar()
}

var _ = ss.TreeMatrixView

func (d *Debugger) TreeMatrixViewState(e *am.Event) {
	d.hDrawViews()
	d.hUpdateToolbar()
}

func (d *Debugger) TreeMatrixViewEnd(e *am.Event) {
	d.hDrawViews()
	d.hUpdateToolbar()
}

var _ = ss.MatrixRain

func (d *Debugger) MatrixRainEnter(e *am.Event) bool {
	states := e.Transition().TimeIndexAfter()

	return states.Any1(ss.TreeMatrixView, ss.MatrixView) &&
		states.Is1(ss.ClientSelected)
}

func (d *Debugger) MatrixRainState(e *am.Event) {
	d.hDrawViews()
	d.hUpdateToolbar()
}

var _ = ss.ScrollToTx

func (d *Debugger) ScrollToTxEnter(e *am.Event) bool {
	stArgs := am.ParseArgs[A](e.Args)
	cursor, id := stArgs.CursorTx1, stArgs.TxId
	c := d.C

	return c != nil && (id != "" && c.TxIndex(id) > -1 ||
		cursor > 0 && len(c.MsgTxs) >= cursor)
}

// ScrollToTxState scrolls to a specific transition (cursor position 1-based).

func (d *Debugger) ScrollToTxState(e *am.Event) {
	defer d.Mach.EvRemove1(e, ss.ScrollToTx, nil)
	args := am.ParseArgs[A](e.Args)
	cursor1 := args.CursorTx1
	trim := args.TrimHistory

	if args.TxId != "" {
		cursor1 = d.C.TxIndex(args.TxId) + 1
	}

	d.hSetCursor1(e, &A{
		Cursor1:     cursor1,
		TrimHistory: trim,
	})
	d.updateClientList()
	d.hRedrawFull(false)
}

var _ = ss.NarrowLayout

func (d *Debugger) NarrowLayoutExit(e *am.Event) bool {
	// always allow to exit
	after := e.Transition().TimeIndexAfter()
	if after.Not1(ss.Start) {
		return true
	}

	return after.Not1(ss.UserNarrowLayout)
}

func (d *Debugger) NarrowLayoutState(e *am.Event) {
	d.hUpdateToolbar()
	d.hUpdateLayout()
	d.buildClientList(-1)
	d.hRedrawFull(false)
}

func (d *Debugger) NarrowLayoutEnd(e *am.Event) {
	d.Mach.EvAdd1(e, ss.ClientListVisible, nil)
}

var _ = ss.ScrollToMarker

func (d *Debugger) ScrollToMarkerEnter(e *am.Event) bool {
	cursor := am.ParseArgs[A](e.Args).CursorMarker1
	return cursor > 0 && cursor <= len(d.markers)
}

// ScrollToMarkerState scrolls to a specific marker (1-based index).
func (d *Debugger) ScrollToMarkerState(e *am.Event) {
	d.Mach.EvRemove1(e, ss.ScrollToMarker, nil)

	cursor1 := am.ParseArgs[A](e.Args).CursorMarker1
	marker := d.markers[cursor1-1]
	go d.GoToMachAddress(&types.MachAddress{
		MachId: marker.ClientId,
		TxId:   marker.TxId,
	}, false, true)
}

var _ = ss.ToggleTool

func (d *Debugger) ToggleToolEnter(e *am.Event) bool {
	return am.ParseArgs[A](e.Args).ToolName.Value != ""
}

func (d *Debugger) ToggleToolState(e *am.Event) {
	// TODO split the state into an async one
	// TODO refac to FilterToggledState
	tool := am.ParseArgs[A](e.Args).ToolName

	// tool is a filter and needs re-filter txs
	filterTxs := false
	buildClientList := false

	switch tool {
	// TODO move logic after toggle to handlers

	case types.ToolFilterCanceledTx:
		d.Mach.EvToggle1(e, ss.FilterCanceledTx, nil)
		filterTxs = true

	case types.ToolFilterQueuedTx:
		d.Mach.EvToggle1(e, ss.FilterQueuedTx, nil)
		filterTxs = true

	case types.ToolFilterAutoTx:
		d.Mach.EvToggle1(e, ss.FilterAutoTx, nil)
		switch d.Mach.Switch(am.S{ss.FilterAutoTx, ss.FilterAutoCanceledTx}) {
		case ss.FilterAutoTx:
			d.Mach.EvAdd1(e, ss.FilterAutoCanceledTx, nil)
		case ss.FilterAutoCanceledTx:
			d.Mach.EvRemove1(e, ss.FilterAutoTx, nil)
		default:
			d.Mach.EvAdd1(e, ss.FilterAutoTx, nil)
		}
		filterTxs = true

	case types.ToolFilterEmptyTx:
		d.Mach.EvToggle1(e, ss.FilterEmptyTx, nil)
		filterTxs = true

	case types.ToolFilterHealth:
		d.Mach.EvToggle1(e, ss.FilterHealth, nil)
		filterTxs = true

	case types.ToolFilterOutGroup:
		d.Mach.EvToggle1(e, ss.FilterOutGroup, nil)
		filterTxs = true

	case types.ToolFilterChecks:
		d.Mach.EvToggle1(e, ss.FilterChecks, nil)
		filterTxs = true

	case types.ToolFilterErrs:
		d.Mach.EvToggle1(e, ss.FilterErrs, nil)
		filterTxs = true

	case types.ToolFilterRpcMachs:
		d.Mach.EvToggle1(e, ss.FilterRpcMachs, nil)
		buildClientList = true

	case types.ToolFilterDisconn:
		d.Mach.EvToggle1(e, ss.FilterDisconn, nil)
		buildClientList = true

	case types.ToolNarrowLayout:
		if d.Mach.Is1(ss.UserNarrowLayout) {
			d.Mach.EvRemove(e, S{ss.UserNarrowLayout, ss.NarrowLayout}, nil)
		} else {
			d.Mach.EvAdd1(e, ss.UserNarrowLayout, nil)
		}

	case types.ToolLogTimestamps:
		d.Mach.EvToggle1(e, ss.LogTimestamps, nil)
		filterTxs = true

	case types.ToolFilterTraces:
		// TODO rebuild the whole log buffer
		d.Mach.EvToggle1(e, ss.FilterTraces, nil)

	case types.ToolLog:
		d.params.Filters.LogLevel = (d.params.Filters.LogLevel + 1) % 6
		d.hUpdateSchemaLogGrid()
		d.Mach.EvAdd1(e, ss.UpdateFocus, nil)

	case types.ToolDiagrams:
		switch d.params.OutputDiagrams {
		case types.ParamsOutputDiagramsNone:
			d.params.OutputDiagrams = types.ParamsOutputDiagramsOne
		case types.ParamsOutputDiagramsOne:
			d.params.OutputDiagrams = types.ParamsOutputDiagramsTwo
		case types.ParamsOutputDiagramsTwo:
			d.params.OutputDiagrams = types.ParamsOutputDiagramsThree
		case types.ParamsOutputDiagramsThree:
			d.params.OutputDiagrams = types.ParamsOutputDiagramsNone
		}
		if d.params.OutputDiagrams != types.ParamsOutputDiagramsNone {
			d.Mach.EvAddErrState(e, ss.ErrDiagrams, d.hInitDiagFiles(), nil)
		}
		d.paramsSave()
		d.Mach.EvAdd(e, S{
			ss.DiagramsGraphRendering,
			ss.DiagramsMachRendering,
			ss.DiagramsStateRendering,
		}, nil)

	case types.ToolOutputTx:
		d.params.OutputTx = !d.params.OutputTx
		if d.params.OutputTx {
			_ = d.hInitTxFile()
		} else {
			_ = d.hCloseTxFile()
		}

	case types.ToolOutputMach:
		d.params.OutputMach = !d.params.OutputMach
		if d.params.OutputMach {
			_ = d.hInitMachFile()
			_ = d.hExportMach()
		} else {
			_ = d.hCloseMachFile()
		}

	case types.ToolDiagramsTx:
		switch d.params.OutputDiagTx {
		case types.ParamsOutDiagTxNone:
			d.params.OutputDiagTx = types.ParamsOutDiagTxCalled
		case types.ParamsOutDiagTxCalled:
			d.params.OutputDiagTx = types.ParamsOutDiagTxMutated
		case types.ParamsOutDiagTxMutated:
			d.params.OutputDiagTx = types.ParamsOutDiagTxTouched
		case types.ParamsOutDiagTxTouched:
			d.params.OutputDiagTx = types.ParamsOutDiagTxRelations
		case types.ParamsOutDiagTxRelations:
			d.params.OutputDiagTx = types.ParamsOutDiagTxNone
		}

		// render
		if d.params.OutputDiagrams != types.ParamsOutputDiagramsNone {
			_ = d.hInitDiagFiles()
			d.Mach.EvAdd(e, S{
				ss.DiagramsGraphRendering,
				ss.DiagramsMachRendering,
				ss.DiagramsStateRendering,
			}, nil)
			if tx := d.hCurrentTx(); tx != nil {
				ctx := am.EvToCtx(d.Mach.Context(), e)
				d.hDiagramsStepsRendering(ctx, tx, d.hCurrentTxParsed())
			}
		} else {
			d.hCloseDiagFiles()
		}

	case types.ToolDiagramsGroup:
		switch d.params.OutputDiagGroup {
		case types.ParamsOutDiagGroupNone:
			d.params.OutputDiagGroup = types.ParamsOutDiagGroupHide
		case types.ParamsOutDiagGroupHide:
			d.params.OutputDiagGroup = types.ParamsOutDiagGroupSkip
		case types.ParamsOutDiagGroupSkip:
			d.params.OutputDiagGroup = types.ParamsOutDiagGroupNone
		}
		d.Mach.EvAdd1(e, ss.DiagramsMachRendering, nil)

	case types.ToolCallLog:
		d.params.OutputCallLog = !d.params.OutputCallLog
		if !d.params.OutputCallLog {
			d.hCloseCallLogFiles()
		} else {
			// process whole call log
		}

	case types.ToolOutputLog:
		d.params.OutputLog = !d.params.OutputLog
		if !d.params.OutputLog {
			d.hCloseLogFile()
		} else {
			d.hInitLogFile()
			d.Mach.EvAddErr(e, d.hOutputLogFile(d.Mach.Context()), nil)
		}

	case types.ToolTimelines:
		switch d.params.ViewTimelines {
		case types.ParamsViewTimelinesNone:
			d.params.ViewTimelines = types.ParamsViewTimelinesOne
		case types.ParamsViewTimelinesOne:
			d.params.ViewTimelines = types.ParamsViewTimelinesTwo
		case types.ParamsViewTimelinesTwo:
			d.params.ViewTimelines = types.ParamsViewTimelinesNone
		}
		d.hSyncOptsTimelines()

	case types.ToolReader:
		if d.Mach.Is1(ss.LogReaderEnabled) &&
			d.Mach.Any1(ss.MatrixView, ss.TreeMatrixView) {

			d.Mach.EvAdd1(e, ss.TreeLogView, nil)
		} else if d.Mach.Not1(ss.LogReaderEnabled) {
			d.Mach.EvAdd1(e, ss.LogReaderEnabled, nil)
		} else {
			d.Mach.EvRemove1(e, ss.LogReaderEnabled, nil)
		}

	case types.ToolReaderGroup:
		d.Mach.EvToggle1(e, ss.FilterReaderGroup, nil)
		d.params.FilterReaderGroup = d.Mach.Is1(ss.FilterReaderGroup)
		d.hUpdateLogReader(e)

	case types.ToolRain:
		d.Mach.EvAdd1(e, ss.ToolRain, nil)

	case types.ToolLogWrap:
		d.params.ViewLogWrap = !d.params.ViewLogWrap
		d.log.SetWrap(d.params.ViewLogWrap)

	case types.ToolHelp:
		d.Mach.EvToggle1(e, ss.HelpDialog, nil)

	case types.ToolPlay:
		if d.Mach.Is1(ss.Paused) {
			d.Mach.EvAdd1(e, ss.Playing, nil)
		} else {
			d.Mach.EvAdd1(e, ss.Paused, nil)
		}

	case types.ToolTail:
		d.Mach.EvToggle1(e, ss.TailMode, nil)

	case types.ToolWeb:
		go func() {
			err := openURL("http://" + d.params.AddrHttp)
			d.Mach.EvAddErr(e, err, nil)
		}()

	case types.ToolPrev:
		d.Mach.EvAdd1(e, ss.UserBack, nil)

	case types.ToolNext:
		d.Mach.EvAdd1(e, ss.UserFwd, nil)

	case types.ToolMark:
		d.Mach.EvAdd1(e, ss.ToggleMark, nil)

	case types.ToolNextMarker:
		d.Mach.EvAdd1(e, ss.UserFwdMarker, nil)

	case types.ToolPrevMarker:
		d.Mach.EvAdd1(e, ss.UserBackMarker, nil)

	case types.ToolJumpPrev:
		// TODO state
		go d.hJumpBackKey(nil)

	case types.ToolNextClient:
		d.hSwitchClient(e, 1)

	case types.ToolPrevClient:
		d.hSwitchClient(e, -1)

	case types.ToolJumpNext:
		// TODO state
		go d.hJumpFwdKey(nil)

	case types.ToolFirst:
		d.hToolFirstTx(e)

	case types.ToolLast:
		d.hToolLastTx(e)

	case types.ToolExpand:
		// TODO refresh toolbar on focus changes, reflect expansion state
		d.hToolExpand()

	case types.ToolMatrix:
		d.hToolMatrix()

	case types.ToolExport:
		d.Mach.EvAdd(e, am.S{ss.ExportDialog, ss.DialogFocused}, nil)
	}

	d.Mach.EvAdd1(e, ss.ToolToggled, Pass(&A{
		FilterTxs:       filterTxs,
		BuildClientList: buildClientList,
	}))
}

var _ = ss.ToolToggled

func (d *Debugger) ToolToggledState(e *am.Event) {
	defer d.Mach.EvRemove1(e, ss.ToolToggled, nil)
	tArgs := am.ParseArgs[A](e.Args)
	filterTxs := tArgs.FilterTxs
	buildClientList := tArgs.BuildClientList
	d.paramsSave()

	if filterTxs {
		d.hFilterClientTxs()
	}

	// TODO skip on dialogs
	if d.C != nil {

		// TODO scroll the log to prev position

		// stay on the last one
		if d.Mach.Is1(ss.TailMode) {
			d.hSetCursor1(e, &A{
				Cursor1:    len(d.C.MsgTxs),
				FilterBack: true,
			})
		}

		// rebuild the whole log to reflect the UI changes
		d.Mach.EvAdd1(e, ss.BuildingLog, Pass(&A{
			LogRebuildEnd: len(d.C.MsgTxs),
		}))
		// TODO optimization: param to avoid this
		d.Mach.EvAdd1(e, ss.UpdateLogScheduled, nil)

		if filterTxs {
			d.hSetCursor1(e, &A{
				Cursor1:    d.C.CursorTx1,
				FilterBack: true,
			})
		}
	}

	if buildClientList {
		// TODO immediate via i
		d.buildClientList(-1)
	} else {
		d.updateClientList()
	}
	d.hUpdateToolbar()
	d.hUpdateTimelineTx()
	d.hUpdateMatrix()
	d.hUpdateTxBars()
	d.hDraw()
}

var _ = ss.SwitchingClientTx

func (d *Debugger) SwitchingClientTxState(e *am.Event) {
	mach := d.Mach
	args := am.ParseArgs[A](e.Args)
	clientID := args.ClientId
	cursorTx := args.CursorTx1
	ctx := d.Mach.NewStateCtx(ss.SwitchingClientTx)

	d.Mach.Fork(ctx, e, func() {
		if d.C != nil && d.C.Id != clientID {
			amhelp.EvAdd1Async(ctx, e, mach, ss.ClientSelected,
				ss.SelectingClient, Pass(&A{
					ClientId: clientID,
				}))
			if ctx.Err() != nil {
				return // expired
			}
		}

		amhelp.EvAdd1Sync(ctx, e, mach, ss.ScrollToTx, Pass(&A{
			CursorTx1:   cursorTx,
			TrimHistory: true,
		}))
		if ctx.Err() != nil {
			return // expired
		}

		d.Mach.Add1(ss.SwitchedClientTx, nil)
	})
}

var _ = ss.SwitchedClientTx

func (d *Debugger) SwitchedClientTxState(e *am.Event) {
	d.Mach.EvRemove1(e, ss.SwitchedClientTx, nil)
}

var _ = ss.ScrollToMutTx

func (d *Debugger) ScrollToMutTxState(e *am.Event) {
	d.Mach.EvRemove1(e, ss.ScrollToMutTx, nil)

	// TODO validate in Enter
	smArgs := am.ParseArgs[A](e.Args)
	state := smArgs.State
	fwd := smArgs.Fwd

	c := d.C
	if c == nil {
		return
	}
	step := -1
	if fwd {
		step = 1
	}

	for i := c.CursorTx1 + step; i > 0 && i < len(c.MsgTxs)+1; i = i + step {

		msgIdx := i - 1
		parsed := c.MsgTxsParsed[msgIdx]
		tx := c.MsgTxs[msgIdx]

		// check mutations and canceled
		if !slices.Contains(c.IndexesToStates(parsed.StatesAdded), state) &&
			!slices.Contains(c.IndexesToStates(parsed.StatesRemoved), state) &&
			!slices.Contains(tx.CalledStateNames(c.MsgStruct.StatesIndex), state) {

			continue
		}

		// skip filtered out
		if d.hFiltersActive() && !slices.Contains(c.MsgTxsFiltered, msgIdx) {
			continue
		}

		// scroll to this tx
		d.Mach.EvAdd1(e, ss.ScrollToTx, Pass(&A{
			CursorTx1:   i,
			TrimHistory: true,
		}))
		break
	}
}

var _ = ss.Exception

func (d *Debugger) ExceptionEnter(e *am.Event) bool {
	// ignore eval timeouts, but log them
	a := am.ParseArgs[am.AException](e.Args)
	if errors.Is(a.Err, am.ErrEvalTimeout) {
		if !e.IsCheck {
			d.Mach.Log(a.Err.Error())
		}

		return false
	}

	return true
}

// ExceptionState creates a log file with the error and stack trace, after
// calling the super exception handler.
func (d *Debugger) ExceptionState(e *am.Event) {
	d.ExceptionHandler.ExceptionState(e)
	args := am.ParseArgs[am.AException](e.Args)

	if d.Mach != nil {
		d.hUpdateBorderColor()
	}

	// create / append the err log file
	s := fmt.Sprintf("\n\n%s\n%s\n\n%s", time.Now(), args.Err, args.ErrTrace)
	path := filepath.Join(d.params.OutputDir, "am-dbg-err.log")
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o644)
	if err != nil {
		d.Mach.Log("Error: %s\n", err)
		return
	}
	_, err = f.Write([]byte(s))
	if err1 := f.Close(); err1 != nil && err == nil {
		d.Mach.Log("Error: %s\n", err1)
		return
	}
}

var _ = ss.GcMsgs

func (d *Debugger) GcMsgsEnter(e *am.Event) bool {
	return AllocMem() > uint64(d.params.MaxMemMb)*1024*1024
}

func (d *Debugger) GcMsgsState(e *am.Event) {
	// TODO GC log reader entries
	// TODO GC tx steps before GCing transitions
	defer d.Mach.EvRemove1(e, ss.GcMsgs, nil)
	ctx := d.Mach.NewStateCtx(ss.GcMsgs)

	// unblock

	// get oldest clients
	clients := maps.Values(d.Clients)
	slices.SortFunc(clients, func(c1, c2 *Client) int {
		if len(c1.MsgTxs) == 0 || len(c2.MsgTxs) == 0 {
			return 0
		}
		if (*c1.MsgTxs[0].Time).After(*c2.MsgTxs[0].Time) {
			return 1
		} else {
			return -1
		}
	})

	runtime.GC()
	mem1 := AllocMem()
	d.Mach.Log(utils.Fmt.Sprintf("Alloc mem: %d MBs\n", mem1/1024/1024))

	// check TTL of client log msgs >lvl 2
	// TODO remember the tip of cleaning (date) and binary find it, then
	//  continue
	for _, c := range clients {
		for i, logMsg := range c.LogMsgs {
			htime := c.MsgTxs[i].Time
			if htime.Add(d.params.LogOpsTtl).After(time.Now()) {
				continue
			}

			// TODO optimize
			var repl []*am.LogEntry
			for _, log := range logMsg {
				if log == nil {
					continue
				}
				if log.Level <= am.LogChanges {
					repl = append(repl, log)
				}
			}

			// override
			c.LogMsgs[i] = repl
		}
	}

	runtime.GC()
	mem2 := AllocMem()
	if mem1 > mem2 {
		d.Mach.Log(utils.Fmt.Sprintf("GC logs shaved %d MBs\n",
			(mem1-mem2)/1024/1024))
	}

	round := 0
	for AllocMem() > uint64(d.params.MaxMemMb)*1024*1024 {
		if ctx.Err() != nil {
			d.Mach.Log("GC: context expired")
			break
		}
		if round > 100 {
			d.Mach.EvAddErr(e, errors.New("too many GC rounds"), nil)
			break
		}
		d.Mach.Log("GC tx round %d", round)
		round++

		// delete a half per client
		for _, c := range clients {
			if ctx.Err() != nil {
				d.Mach.Log("GC: context expired")
				break
			}
			idx := len(c.MsgTxs) / 2
			c.MsgTxs = c.MsgTxs[idx:]
			c.MsgTxsParsed = c.MsgTxsParsed[idx:]
			c.LogMsgs = c.LogMsgs[idx:]

			// empty cache
			c.ClearCache()
			// TODO GC c.logReader
			// TODO refresh c.errors (extract from hParseMsg)s

			// adjust the current client
			if d.C == c {

				// rebuild the whole log
				d.Mach.EvAdd1(e, ss.BuildingLog, Pass(&A{
					LogRebuildEnd: len(c.MsgTxs),
				}))
				c.CursorTx1 = int(math.Max(0, float64(c.CursorTx1-idx)))
				// re-filter
				if d.hFiltersActive() {
					d.hFilterClientTxs()
				}
			}

			// delete small clients
			if len(c.MsgTxs) < msgMaxThreshold {
				d.Mach.EvAdd1(e, ss.RemoveClient, Pass(&A{
					ClientId: c.Id,
				}))
			} else {
				c.MTimeSum = 0
				for _, m := range c.MsgTxsParsed {
					c.MTimeSum += m.TimeSum
				}
			}
		}

		runtime.GC()
	}
	mem3 := AllocMem()
	if mem1 > mem3 {
		d.Mach.Log(utils.Fmt.Sprintf("GC in total shaved %d MBs",
			(mem1-mem3)/1024/1024))
	}

	d.hBuildMarkersIndex()
	d.hRedrawFull(false)
}

var _ = ss.LogReaderVisible

func (d *Debugger) LogReaderVisibleState(e *am.Event) {
	d.hUpdateSchemaLogGrid()
	d.Mach.EvAdd1(e, ss.UpdateFocus, nil)
}

func (d *Debugger) LogReaderVisibleEnd(e *am.Event) {
	d.hUpdateSchemaLogGrid()
	d.Mach.EvAdd1(e, ss.UpdateFocus, nil)
}

// TODO remove?
var _ = ss.SetCursor

func (d *Debugger) SetCursorState(e *am.Event) {
	d.hSetCursor1(e, am.ParseArgs[A](e.Args))
}

var _ = ss.ClientListVisible

func (d *Debugger) ClientListVisibleState(e *am.Event) {
	ctx := d.Mach.NewStateCtx(ss.ClientListVisible)
	// TODO via relations
	d.Mach.EvAdd1(e, ss.UpdateFocus, nil)
	d.buildClientList(-1)
	d.hUpdateLayout()
	d.Mach.Fork(ctx, e, func() {
		if !amhelp.Wait(ctx, sidebarUpdateDebounce) {
			return
		}
		d.Mach.Eval("ClientListVisibleState", func() {
			d.hDrawClientList()
		}, ctx)
	})
}

func (d *Debugger) ClientListVisibleEnd(e *am.Event) {
	// TODO via relations
	d.Mach.EvAdd1(e, ss.UpdateFocus, nil)
}

var _ = ss.TimelineTxHidden

func (d *Debugger) TimelineTxHiddenState(e *am.Event) {
	d.hUpdateLayout()
	d.Mach.EvAdd1(e, ss.UpdateFocus, nil)
}

func (d *Debugger) TimelineTxHiddenEnd(e *am.Event) {
	d.hUpdateLayout()
	d.Mach.EvAdd1(e, ss.UpdateFocus, nil)
}

var _ = ss.TimelineMarkersHidden

func (d *Debugger) TimelineMarkersHiddenEnd(e *am.Event) {
	d.hUpdateLayout()
	d.Mach.EvAdd1(e, ss.UpdateFocus, nil)
}

func (d *Debugger) TimelineMarkersHiddenState(e *am.Event) {
	d.hUpdateLayout()
	d.Mach.EvAdd1(e, ss.UpdateFocus, nil)
}

var _ = ss.UpdateFocus

func (d *Debugger) UpdateFocusState(e *am.Event) {
	old := d.focusablePrims
	oldFocused := d.Focused
	d.hUpdateFocusableOrder()
	d.hUpdateBorderColor()

	var focused cview.Primitive
	// change focus (or not) when changing view types
	focusedState := d.Mach.Switch(states.DebuggerGroups.Focused)
	switch focusedState {
	case ss.ClientListFocused:
		focused = d.clientList
	case ss.AddressFocused:
		focused = d.addressBar
	case ss.TreeFocused:
		focused = d.tree
	case ss.TreeGroupsFocused:
		focused = d.treeGroups
	case ss.TreeFilterFocused:
		focused = d.treeFilterOut
	case ss.LogFocused:
		focused = d.log
	case ss.LogReaderFocused:
		focused = d.logReader
	case ss.MatrixFocused:
		focused = d.matrix
	case ss.TimelineTxsFocused:
		focused = d.timelineTxs
	case ss.TimelineMarkersFocused:
		focused = d.timelineMarkers
	case ss.Toolbar1Focused:
		focused = d.toolbars[0]
	case ss.Toolbar2Focused:
		focused = d.toolbars[1]
	case ss.Toolbar3Focused:
		focused = d.toolbars[2]
	case ss.Toolbar4Focused:
		focused = d.toolbars[3]
	case ss.DialogFocused:
		switch {
		case d.Mach.Is1(ss.HelpDialog):
			focused = d.helpDialogLeft
		case d.Mach.Is1(ss.ExportDialog):
			focused = d.exportDialog
		}
	}

	// the focused state may point to a panel hidden by a layout change (narrow
	// layout, hidden log / reader / timeline, matrix view, closed dialog)
	if focused == nil || !slices.Contains(d.focusablePrims, focused) {
		_, oldState := d.hBoxFromPrimitive(oldFocused)
		focused = d.hFocusNeighbour(focusedState)
		if focused == nil || !slices.Contains(d.focusablePrims, focused) {
			focused = d.hFocusNeighbour(oldState)
		}

		// fallback to the nearest index from the previous order
		if focused == nil || !slices.Contains(d.focusablePrims, focused) {
			if len(d.focusablePrims) == 0 {
				focused = nil
			} else {
				idx := slices.Index(old, oldFocused)
				if idx < 0 {
					idx = 0
				}
				idx = min(idx, len(d.focusablePrims)-1)
				focused = d.focusablePrims[idx]
			}
		}

		if focused != nil {
			_, state := d.hBoxFromPrimitive(focused)
			d.Mach.EvAdd1(e, state, nil)
		}
	}

	d.App.SetFocus(focused)
}

// hFocusNeighbour returns the nearest visible panel for a focus state whose
// panel got hidden by a layout change.
func (d *Debugger) hFocusNeighbour(state string) cview.Primitive {
	view := d.Mach.Switch(states.DebuggerGroups.Views)

	// log and reader live only in the tree-log view
	switch view {
	case ss.MatrixView:
		switch state {
		case ss.TreeFocused, ss.TreeGroupsFocused, ss.TreeFilterFocused,
			ss.LogFocused, ss.LogReaderFocused:
			return d.matrix
		}
	case ss.TreeMatrixView:
		switch state {
		case ss.LogFocused, ss.LogReaderFocused:
			return d.matrix
		}
	}

	switch state {
	case ss.ClientListFocused:
		return d.treeGroups
	case ss.TreeGroupsFocused:
		return d.tree
	case ss.LogFocused:
		if d.Mach.Is1(ss.LogReaderVisible) {
			return d.logReader
		}
		return d.tree
	case ss.LogReaderFocused:
		if d.params.Filters.LogLevel != am.LogNothing {
			return d.log
		}
		return d.tree
	case ss.TimelineMarkersFocused:
		if d.Mach.Not1(ss.TimelineTxHidden) {
			return d.timelineTxs
		}
		return d.toolbars[0]
	case ss.TimelineTxsFocused:
		return d.toolbars[0]
	case ss.MatrixFocused:
		return d.tree
	}

	return nil
}

var _ = ss.AfterFocus

func (d *Debugger) AfterFocusEnter(e *am.Event) bool {
	p := am.ParseArgs[A](e.Args).FocusPrimitive
	if p == nil {
		return false
	}

	b, _ := d.hBoxFromPrimitive(p)

	// skip when focus impossible
	return slices.Contains(d.focusable, b)
}

func (d *Debugger) AfterFocusState(e *am.Event) {
	afArgs := am.ParseArgs[A](e.Args)
	focused := afArgs.FocusPrimitive
	mouse := afArgs.MouseFocus
	focused.GetFocusable()

	d.Focused = focused
	if d.Mach.Not1(ss.DialogFocused) {
		d.preModalFocus = focused
	}

	// correct state from mouse focus
	if mouse {
		_, state := d.hBoxFromPrimitive(focused)
		d.Mach.EvAdd1(e, state, nil)
	}

	// update the log highlight on focus change
	if d.Mach.Is1(ss.TreeLogView) && d.Mach.Not1(ss.LogReaderFocused) {
		d.Mach.EvAdd1(e, ss.UpdateLogScheduled, nil)
	}

	d.hUpdateClientList()
	d.hUpdateStatusBar()
	d.hUpdateTimelineTx()

	// cview draws right after the Tab key is captured, before the queued focus
	// mutation runs, so redraw once the new focus is applied
	d.hDraw()
}

var _ = ss.ToolRain

func (d *Debugger) ToolRainState(e *am.Event) {
	if d.Mach.Is1(ss.MatrixRain) {
		d.Mach.EvAdd1(e, ss.TreeLogView, nil)
	} else {
		d.Mach.EvAdd(e, am.S{ss.MatrixRain, ss.TreeMatrixView}, nil)
		// TODO force redraw to get rect size, not ideal
		d.redrawCallback = func() {
			go func() {
				time.Sleep(16 * time.Millisecond)
				d.Mach.Eval("ToolRainState", func() {
					d.hDrawViews()
				}, nil)
			}()
		}
	}
}

var _ = am.StateAny

// AnyState is a global final handler
func (d *Debugger) AnyState(e *am.Event) {
	tx := e.Transition()

	// redraw on auto states
	// TODO this should be done better
	if tx.IsAuto() && tx.IsAccepted.Load() {
		d.hUpdateTxBars()
		d.hDraw()
	}
}

var _ = ss.FilterCanceledTx

func (d *Debugger) FilterCanceledTxEnd(e *am.Event) {
	// show empty when showing canceled
	d.Mach.EvRemove1(e, ss.FilterEmptyTx, nil)
}

var _ = ss.FilterQueuedTx

func (d *Debugger) FilterQueuedTxEnd(e *am.Event) {
	// show empty when showing queued
	d.Mach.EvRemove1(e, ss.FilterEmptyTx, nil)
}

var _ = ss.MatrixRainSelected

func (d *Debugger) MatrixRainSelectedState(e *am.Event) {
	ctx := d.Mach.NewStateCtx(ss.MatrixRainSelected)
	mrArgs := am.ParseArgs[A](e.Args)
	row := mrArgs.Row
	column := mrArgs.Column
	currTxRow := mrArgs.CurrTxRow
	c := d.C
	index := c.MsgStruct.StatesIndex
	// _, _, _, height := d.matrix.GetInnerRect()

	// select state name
	if column >= 0 && column < len(index) {
		d.Mach.EvAdd1(e, ss.StateNameSelected, Pass(&A{
			State: index[column],
		}))
	}

	// scroll to another?
	if row == currTxRow || row == -1 {
		return
	}

	diff := row - currTxRow
	idx := c.FilterIndexByCursor1(c.CursorTx1) + diff
	if idx == -1 {
		return
	}

	row = c.MsgTxsFiltered[idx] + 1

	// unblock
	d.Mach.Fork(ctx, e, func() {
		// scroll
		ok := amhelp.Add1Sync(ctx, d.Mach, ss.ScrollToTx, Pass(&A{
			CursorTx1:   row,
			TrimHistory: true,
		}))
		if ctx.Err() != nil {
			return // expired
		}
		if ok {
			return
		}

		// update layout
		d.Mach.Eval("MatrixRainSelectedState", func() {
			d.hUpdateMatrixRain()
			d.updateClientList()
			d.hRedrawFull(false)
		}, ctx)
	})
}

var _ = ss.Resized

func (d *Debugger) ResizedState(e *am.Event) {
	ctx := d.Mach.NewStateCtx(ss.Resized)

	d.lastResize = d.Mach.Time(nil).Sum(nil)
	d.hUpdateNarrowLayout()

	// rebuild log
	if d.Mach.Not1(ss.ClientSelected) {
		return
	}

	// TODO loose logRebuildEnd and include as relation
	d.Mach.EvAdd1(e, ss.BuildingLog, Pass(&A{
		LogRebuildEnd: len(d.C.MsgTxs),
	}))
	d.Mach.Fork(ctx, e, func() {
		<-d.Mach.When1(ss.LogBuilt, ctx)
		if ctx.Err() != nil {
			return // expired
		}
		// force a redraw TODO bug?
		d.hDraw()
	})
}

var _ = ss.SshServer

func (d *Debugger) SshServerEnter(e *am.Event) bool {
	return d.params.UiSsh && d.params.AddrSsh != ""
}

func (d *Debugger) SshServerState(e *am.Event) {
	ctx := d.Mach.NewStateCtx(ss.SshServer)

	handler := func(sess ssh.Session) {
		addr := sess.RemoteAddr().String()
		if _, _, isPty := sess.Pty(); !isPty {
			_ = sess.Close()
			return
		}

		screen, err := NewSessionScreen(sess)
		if err == nil {
			err = screen.Init()
		}
		if err != nil {
			d.Mach.Log("SSH: %s", err)
			_ = sess.Close()
			return
		}

		d.Mach.Log("new SSH session " + addr)
		client := d.screenMux.Attach(screen,
			func() { _ = sess.Close() },
			tclive.AttachOpts{DetachOnCtrlQ: true})

		select {
		case <-client.Done():
		case <-ctx.Done():
			d.screenMux.Detach(client)
		}
	}

	d.Mach.Fork(ctx, e, func() {
		if ctx.Err() != nil {
			return // expired
		}
		optSrv := func(s *ssh.Server) error {
			d.sshSrv = s
			return nil
		}

		// show banner TODO optional
		_, port, _ := net.SplitHostPort(d.params.AddrSsh)
		p := d.params.Print
		p("SSH: listening on %s\n", d.params.AddrSsh)
		p("\n")
		p("Connect via:\n")
		p("$ ssh %s -p %s -o UserKnownHostsFile=/dev/null "+
			"-o StrictHostKeyChecking=no\n", d.listenHost, port)
		p("\n")
		d.Mach.EvAddErr(
			e, ssh.ListenAndServe(d.params.AddrSsh, handler, optSrv), nil,
		)
	})
}

func (d *Debugger) SshServerEnd(e *am.Event) {
	if d.sshSrv != nil {
		_ = d.sshSrv.Close()
	}
}

var _ = ss.Loading

func (d *Debugger) LoadingState(e *am.Event) {
	ctx := d.Mach.NewStateCtx(ss.Loading)
	mach := d.Mach

	mach.Fork(ctx, e, func() {
		i := 0
		for ctx.Err() == nil {
			i++
			mach.Eval(ss.Loading+am.SuffixState, func() {
				d.loadingPos = i
				d.hUpdateStatusBar()
			}, ctx)
			d.hDraw(d.statusBarLeft)
			i = i % 9
			time.Sleep(100 * time.Millisecond)

			// check if valid TODO push when leaving states
			if !d.Mach.Any1(states.DebuggerGroups.Loading...) {
				d.Mach.EvRemove1(e, ss.Loading, nil)
			}
		}
	})
}

func (d *Debugger) LoadingExit(e *am.Event) bool {
	return !d.Mach.Any1(states.DebuggerGroups.Loading...)
}

func (d *Debugger) LoadingEnd(e *am.Event) {
	d.hUpdateStatusBar()
	d.hDraw(d.statusBarLeft)
}

var _ = ss.UpdateTraces

func (d *Debugger) UpdateTracesState(e *am.Event) {
	mach := d.Mach
	ctx := mach.NewStateCtx(ss.UpdateTraces)
	d.hUpdateTraces(ctx)
}
