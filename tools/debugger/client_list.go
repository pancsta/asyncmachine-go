package debugger

// TODO refac to a tree

import (
	"context"
	"maps"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/gdamore/tcell/v2"
	"github.com/pancsta/cview"

	"github.com/pancsta/asyncmachine-go/internal/utils"

	amhelp "github.com/pancsta/asyncmachine-go/pkg/helpers"
	am "github.com/pancsta/asyncmachine-go/pkg/machine"
	ssam "github.com/pancsta/asyncmachine-go/pkg/states"
	"github.com/pancsta/asyncmachine-go/pkg/telemetry/dbg"
	"github.com/pancsta/asyncmachine-go/tools/debugger/states"
	"github.com/pancsta/asyncmachine-go/tools/debugger/types"
)

// buildClientList builds the clientList with the list of clients.
// selectedIndex: index of the selected item, -1 for the current one.
// TODO ReqBuildClientListState
func (d *Debugger) buildClientList(selectedIndex int) {
	if !d.buildCLScheduled.CompareAndSwap(false, true) {
		// debounce non-forced updates
		return
	}

	go func() {
		time.Sleep(sidebarUpdateDebounce)
		update := func() {
			d.hBuildClientList(selectedIndex)
			// draw after a debounce
			d.hDrawClientList()
		}
		// TODO avoid eval
		go d.Mach.Eval("hBuildClientList", update, nil)
	}()
}

// TODO BuildClientListState
func (d *Debugger) hBuildClientList(selectedIndex int) {
	defer d.buildCLScheduled.Store(false)

	// prev state
	selected := ""
	var item *cview.ListItem
	if selectedIndex == -1 {
		item = d.clientList.GetCurrentItem()
	} else if selectedIndex > -1 {
		item = d.clientList.GetItem(selectedIndex)
	}
	if item != nil {
		selected = item.GetReference().(*clientListRef).name
	}

	// re-gen all
	d.clientList.Clear()
	var list []string
	for _, c := range d.Clients {
		list = append(list, c.Id)
	}

	// sort a-z, with value numbers
	humanSort(list)

	pos := 0
	// TODO REWRITE to states
	for _, parent := range list {
		if d.hClientHasParent(parent) {
			continue
		}
		// skip disconns TODO dont skip children
		c := d.Clients[parent]
		if !c.Connected.Load() && d.Mach.Is1(ss.FilterDisconn) {
			continue
		}
		// skip rpc & relay TODO dont skip children
		if d.Mach.Is1(ss.FilterRpcMachs) && machIsRpc(c.MsgStruct) {
			continue
		}

		// create list item
		item := cview.NewListItem(parent)
		item.SetReference(&clientListRef{name: parent, lvl: 0})
		d.clientList.AddItem(item)

		if selected == "" && d.C != nil && d.C.Id == parent {
			// pre-select the current machine
			d.clientList.SetCurrentItem(pos)
		} else if selected == parent {
			// select the previously selected one
			d.clientList.SetCurrentItem(pos)
		}

		pos = d.hClientListChild(list, parent, pos, selected, 1)

		pos++
	}

	var totalSum uint64
	for _, c := range d.Clients {
		totalSum += c.MTimeSum
	}

	d.clientList.SetTitle(utils.Fmt.Sprintf(
		" Machines:%d T:%v ", len(d.Clients), totalSum,
	))

	d.hUpdateClientList()
}

func (d *Debugger) updateClientList() {
	if d.buildCLScheduled.Load() {
		return
	}

	// debounce
	if !d.updateCLScheduled.CompareAndSwap(false, true) {
		// debounce non-forced updates
		return
	}

	go func() {
		// TODO amhelp.Wait
		time.Sleep(sidebarUpdateDebounce)
		// canceled
		if !d.updateCLScheduled.CompareAndSwap(true, false) {
			// debounce non-forced updates
			return
		}

		d.Mach.Eval("updateClientList", func() {
			d.hUpdateClientList()
			d.hDrawClientList()
		}, nil)
	}()
}

func (d *Debugger) hDrawClientList() {
	if d.LayoutRoot == nil || d.Mach.Not1(ss.ClientListVisible) {
		return
	}
	if n, _ := d.LayoutRoot.GetFrontPanel(); n == "main" {
		d.hDraw(d.clientList)
	}
}

func (d *Debugger) hUpdateClientList() {
	defer d.buildCLScheduled.Store(false)
	if d.Mach.IsDisposed() || d.Mach.Is1(ss.SelectingClient) ||
		d.Mach.Is1(ss.HelpDialog) {
		return
	}

	_, _, width, _ := d.clientList.GetRect()
	maxLen := width - 13
	if maxLen < 5 {
		maxLen = 15
	}

	// count
	longestName := 0
	for _, item := range d.clientList.GetItems() {
		ref := item.GetReference().(*clientListRef)
		l := len(ref.name) + ref.lvl
		if l > longestName {
			longestName = l
		}
	}
	if longestName > maxLen {
		longestName = maxLen
	}

	txtFile := ""

	// update
	for i, item := range d.clientList.GetItems() {
		ref := item.GetReference().(*clientListRef)
		c := d.Clients[ref.name]
		if c == nil {
			// TODO happens with --clean-on-connect?
			// d.Mach.AddErr(fmt.Errorf("client %s doesnt exist", ref.name), nil)
			continue
		}

		spacePre := ""
		spacePost := " "
		hasParent := d.hClientHasParent(c.Id)
		if hasParent {
			spacePre = " "
		}

		name := strings.Repeat("-", ref.lvl) + spacePre + ref.name
		if len(name) > maxLen {
			name = name[:maxLen-2] + ".."
		}

		spaceCount := int(math.Max(0, float64(longestName+1-len(name))))
		namePad := name +
			strings.Repeat(" ", spaceCount) + spacePost
		label := d.hGetClientListLabel(namePad, c, i)
		item.SetMainText(label)

		// markdown file, column 0 marks the selected client
		if d.params.OutputClients {
			if !hasParent {
				txtFile += "\n"
			}
			marker := "  "
			if d.C != nil && d.C.Id == c.Id {
				marker = "* "
			}
			txtFile += marker +
				string(cview.StripTags([]byte(label), true, false)) + "\n"
			for _, tag := range c.MsgStruct.Tags {
				txtFile += "  " + strings.Repeat(" ", ref.lvl) + spacePre +
					"  #" + tag + "\n"
			}
		}
	}

	if len(d.Clients) > 0 {
		var totalSum uint64
		for _, c := range d.Clients {
			totalSum += c.MTimeSum
		}

		d.clientList.SetTitle(utils.Fmt.Sprintf(
			" Machines:%d T:%v ", len(d.Clients), totalSum,
		))
	} else {
		d.clientList.SetTitle(" Machines ")
	}

	// save to a file TODO skipped when file list not rendered
	if d.params.OutputClients {
		_, _ = d.clientListFile.Seek(0, 0)
		_ = d.clientListFile.Truncate(0)
		_, _ = d.clientListFile.Write([]byte(txtFile))
	}
}

type clientListRef struct {
	name string
	lvl  int
}

// TODO move

func (d *Debugger) hClientListChild(
	list []string, parent string, pos int, selected string,
	lvl int,
) int {
	for _, child := range list {
		c := d.Clients[child]

		// skip parents
		if !d.hClientHasParent(child) || c.MsgStruct.Parent != parent {
			continue
		}
		// skip disconns
		if !c.Connected.Load() && d.Mach.Is1(ss.FilterDisconn) {
			continue
		}
		// skip rpc & relay
		if d.Mach.Is1(ss.FilterRpcMachs) && machIsRpc(c.MsgStruct) {
			continue
		}

		// create list item
		item := cview.NewListItem(child)
		item.SetReference(&clientListRef{name: child, lvl: lvl})
		d.clientList.AddItem(item)

		if selected == "" && d.C != nil && d.C.Id == child {
			// pre-select the current machine
			d.clientList.SetCurrentItem(pos)
		} else if selected == child {
			// select the previously selected one
			d.clientList.SetCurrentItem(pos)
		}

		pos = 1 + d.hClientListChild(list, child, pos, selected, lvl+1)
	}
	return pos
}

func (d *Debugger) hClientHasParent(cid string) bool {
	c, ok := d.Clients[cid]
	if !ok || c.MsgStruct.Parent == "" {
		return false
	}
	_, ok = d.Clients[c.MsgStruct.Parent]

	return ok
}

func (d *Debugger) hGetClientListLabel(
	name string, c *Client, index int,
) string {
	isHovered := d.clientList.GetCurrentItemIndex() == index
	hasFocus := d.Mach.Is1(ss.ClientListFocused) &&
		!d.Mach.WillBeAny(states.DebuggerGroups.Focused)

	var currCTxIdx int
	var currCTx *dbg.DbgMsgTx
	// current tx of the selected client
	currSelTx := d.hCurrentTx()
	if currSelTx != nil {
		currTime := d.lastScrolledTxTime
		if currTime.IsZero() {
			currTime = *currSelTx.Time
		}
		currCTxIdx = c.TxAtHTime(currTime)
		if currCTxIdx != -1 {
			currCTx = c.MsgTxs[currCTxIdx]
		}
	}

	// Ready, Start, Error states indicators
	var state string
	isErrNow := false
	if currCTx != nil {
		index := c.MsgStruct.StatesIndex
		readyIdx := slices.Index(index, ssam.BasicStates.Ready)
		startIdx := slices.Index(index, ssam.BasicStates.Start)
		errIdx := slices.Index(index, am.StateException)
		isErrNow = errIdx != -1 && am.IsActiveTick(currCTx.Clocks[errIdx])
		if readyIdx != -1 && am.IsActiveTick(currCTx.Clocks[readyIdx]) {
			state = "R"
		} else if startIdx != -1 && am.IsActiveTick(currCTx.Clocks[startIdx]) {
			state = "S"
		}
		// push to the front
		if isErrNow {
			state = "E" + state
		}
	}
	if state == "" {
		state = " "
	}

	label := utils.Fmt.Sprintf("%s %s|%d", name, state, currCTxIdx+1)
	if currCTxIdx+1 < len(c.MsgTxs) {
		label += "+"
	}

	// mark selected
	if d.C != nil && c.Id == d.C.Id {
		label = "[::bu]" + label
	}

	if !c.Connected.Load() {
		if isHovered && !hasFocus {
			label = "[" + theme.Grey + "]" + label
		} else if !isHovered {
			label = "[" + theme.Grey + "]" + label
		} else {
			label = "[" + theme.BgPrimary + "]" + label
		}
	} else if isErrNow && c.Connected.Load() {
		label = "[" + theme.Err + "]" + label
	} else if c.HadErrSinceTx(currCTxIdx, 100) {
		label = "[" + theme.ErrRecent + "]" + label
	}

	return label
}

func (d *Debugger) hInitClientList() {
	// TODO refac to a tree component
	d.clientList = cview.NewList()
	d.clientList.SetTitle(" Machines ")
	d.clientList.SetBorder(true)
	d.clientList.ShowSecondaryText(false)
	d.clientList.SetSelectedFocusOnly(true)
	d.clientList.SetMainTextColor(tcell.GetColor(theme.Active))
	d.clientList.SetSelectedTextColor(tcell.GetColor(theme.White))
	d.clientList.SetSelectedBackgroundColor(tcell.GetColor(theme.Highlight2))
	d.clientList.SetHighlightFullLine(true)
	d.clientList.SetChangedFunc(func(index int, item *cview.ListItem) {
		// TODO deadlock from hBuildClientList
		// if d.Mach.EvalRunning() {
		// 	return
		// }
		go d.Mach.Eval("clientList.SetChangedFunc", func() {
			d.hUpdateClientList()
			// skip when hidden (narrow layout) or covered by a dialog
			d.hDrawClientList()
		}, nil)
	})
	// switch clients and handle history
	d.clientList.SetSelectedFunc(func(i int, listItem *cview.ListItem) {
		client := listItem.GetReference().(*clientListRef)
		clickedId := client.name

		// dont block the cview event loop
		go func() {
			selectedId := ""
			if c, _ := d.Client(); c != nil {
				selectedId = c.Id
			}
			if clickedId == selectedId {
				return
			}
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()

			amhelp.Add1Async(
				ctx, d.Mach, ss.ClientSelected,
				ss.SelectingClient, Pass(&A{
					ClientId: clickedId,
				}),
			)
			if ctx.Err() != nil {
				d.Mach.Log("timeout when selecting client %s", clickedId)
				return
			}
			// TODO do these in ClientSelectedState
			d.Mach.Eval("clientList.SetSelectedFunc2", func() {
				d.hPrependHistory(&types.MachAddress{MachId: clickedId})
				d.hUpdateAddressBar()
				d.hDraw(d.addressBar)
			}, ctx)
		}()
	})
	d.clientList.SetSelectedAlwaysVisible(true)
	d.clientList.SetScrollBarColor(tcell.GetColor(theme.Highlight2))
}

func (d *Debugger) hSwitchClient(e *am.Event, diff int) am.Result {
	// Follow the displayed order, including parents and children.
	items := d.clientList.GetItems()
	ids := make([]string, 0, len(items))
	for _, item := range items {
		ref, ok := item.GetReference().(*clientListRef)
		if ok && ref.name != "" {
			ids = append(ids, ref.name)
		}
	}
	// Fallback for an empty/unbuilt list.
	if len(ids) == 0 {
		ids = slices.Sorted(maps.Keys(d.Clients))
	}
	if len(ids) == 0 {
		return am.Canceled
	}

	i := -1
	if d.C != nil {
		i = slices.Index(ids, d.C.Id)
	}
	if i < 0 && diff < 0 {
		// Previous from a client which is not in the visible list goes last.
		i = 0
	}

	ii := (i + diff) % len(ids)
	if ii < 0 {
		ii += len(ids)
	}

	return d.Mach.EvAdd1(e, ss.SelectingClient, Pass(&A{
		ClientId: ids[ii],
	}))
}
