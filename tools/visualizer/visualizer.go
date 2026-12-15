package visualizer

import (
	"bufio"
	"context"
	_ "embed"
	"encoding/gob"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/PuerkitoBio/goquery"
	"github.com/andybalholm/brotli"
	"github.com/orsinium-labs/enum"
	"gopkg.in/yaml.v3"

	amgraph "github.com/pancsta/asyncmachine-go/pkg/graph"
	amhelp "github.com/pancsta/asyncmachine-go/pkg/helpers"
	am "github.com/pancsta/asyncmachine-go/pkg/machine"
	ssrpc "github.com/pancsta/asyncmachine-go/pkg/rpc/states"
	ssam "github.com/pancsta/asyncmachine-go/pkg/states"
	"github.com/pancsta/asyncmachine-go/tools/debugger/server"
	"github.com/pancsta/asyncmachine-go/tools/visualizer/states"
)

var ss = states.VisualizerStates

//go:embed diagram.html
var HtmlDiagram []byte

// D2Layout is a D2 layout engine name for SVG/PNG output.
type D2Layout enum.Member[string]

var (
	// D2LayoutNone writes the .d2 source only and skips layout, SVG and PNG.
	D2LayoutNone = D2Layout{"none"}
	// D2LayoutElk is the ELK layout engine.
	D2LayoutElk = D2Layout{"elk"}
	// D2LayoutDagre is the Dagre layout engine.
	D2LayoutDagre = D2Layout{"dagre"}
	// D2LayoutTala is the native TALA layout and edge-routing engine.
	D2LayoutTala = D2Layout{"tala"}

	// D2Layouts contains all D2 layout engines.
	D2Layouts = enum.New(
		D2LayoutNone, D2LayoutElk, D2LayoutDagre, D2LayoutTala)
)

// String returns the name of the layout engine.
func (l D2Layout) String() string {
	return l.Value
}

// MarshalText implements encoding.TextMarshaler.
func (l D2Layout) MarshalText() ([]byte, error) {
	return []byte(l.Value), nil
}

// UnmarshalText implements encoding.TextUnmarshaler.
func (l *D2Layout) UnmarshalText(b []byte) error {
	res := D2Layouts.Parse(strings.ToLower(strings.TrimSpace(string(b))))
	if res == nil {
		return fmt.Errorf("invalid D2 layout %q", b)
	}
	*l = *res

	return nil
}

func PresetSingle(r *Renderer) {
	r.RenderDefaults()

	r.RenderStart = false
	r.RenderDistance = 0
	r.RenderDepth = 0
	r.RenderStates = true
	r.RenderDetailedPipes = true
	r.RenderRelations = true
	r.RenderInherited = true
	r.RenderConns = true
	r.RenderParentRel = true
	r.RenderHalfConns = true
	r.RenderHalfPipes = true
}

func PresetBird(r *Renderer) {
	PresetSingle(r)

	r.RenderDistance = 3
	r.RenderInherited = false
}

func PresetMap(r *Renderer) {
	r.RenderDefaults()

	r.RenderNestSubmachines = true
	r.RenderPipes = true
	r.RenderConns = true

	r.RenderStates = false
	r.RenderStart = false
	r.RenderReady = false
	r.RenderException = false
	r.RenderTags = false
	r.RenderDepth = 0
	r.RenderRelations = false
}

// ///// ///// /////

// ///// VISUALIZER

// ///// ///// /////

type Visualizer struct {
	Mach *am.Machine
	R    *Renderer

	Graph *amgraph.Graph

	// renderJob is the currently rendered machine. Access only from the machine
	// queue.
	renderJob *svgJob
}

// New creates a new Visualizer - state machine, RPC server, and a renderer.
func New(ctx context.Context, name string) (*Visualizer, error) {
	vis := &Visualizer{}
	mach, err := am.NewCommon(ctx, "vis-"+name, states.VisualizerSchema,
		ss.Names(), vis, nil, nil)
	if err != nil {
		return nil, err
	}
	_ = amhelp.MachDebugEnv(mach)

	gob.Register(server.Exportable{})
	gob.Register(am.Relation(0))

	g, err := amgraph.New(mach)
	if err != nil {
		return nil, err
	}

	// bind
	vis.R = NewRenderer(g, mach.Log)
	vis.Mach = mach
	vis.Graph = g

	return vis, nil
}

// HANDLERS

var _ = ss.ImportingData

// ImportingDataState imports telemetry data.
func (v *Visualizer) ImportingDataState(e *am.Event) {
	args := am.ParseArgs[A](e.Args)
	ctx := v.Mach.NewStateCtx(ss.ImportingData, e)

	v.Mach.Fork(ctx, e, func() {
		err := v.hImportData(args.Filename)
		if ctx.Err() != nil {
			return // expired
		}
		if err != nil {
			v.Mach.EvAddErrState(e, ss.ErrImporting, err, nil)
		} else {
			v.Mach.EvAdd1(e, ss.DataImported, nil)
		}
	})
}

var _ = ss.ImportingSchema

// ImportingSchemaState imports a schema.
func (v *Visualizer) ImportingSchemaState(e *am.Event) {
	args := am.ParseArgs[A](e.Args)
	ctx := v.Mach.NewStateCtx(ss.ImportingSchema, e)

	v.Mach.Fork(ctx, e, func() {
		err := v.hImportSchema(args.Filename)
		if ctx.Err() != nil {
			return // expired
		}
		if err != nil {
			v.Mach.EvAddErrState(e, ss.ErrImporting, err, nil)
		} else {
			v.Mach.EvAdd1(e, ss.SchemaImported, nil)
		}
	})
}

var _ = ss.RenderingMach

// RenderingMachState renders job SvgJob and updates it every job.freq.
func (v *Visualizer) RenderingMachState(e *am.Event) {
	job := am.ParseArgs[A](e.Args).SvgJob
	if job == nil {
		return
	}
	v.renderJob = job

	ctx := v.Mach.NewStateCtx(ss.RenderingMach, e)
	v.Mach.Fork(ctx, e, func() {
		if err := v.renderSvg(ctx, job); err != nil {
			v.Mach.AddErr(err, nil)
			v.Mach.Remove1(ss.RenderingMach, nil)
			return
		}
		job.machTimeSum = job.mach.Time(job.states).Sum(nil)

		// TODO perf: bind to AnyState, dont poll
		ticker := time.NewTicker(job.freq)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return // expired
			case <-ticker.C:
				if err := v.updateSvg(ctx, job); err != nil {
					v.Mach.AddErr(err, nil)
				}
			}
		}
	})
}

// RenderingMachEnd clears the current render job.
func (v *Visualizer) RenderingMachEnd(e *am.Event) {
	v.renderJob = nil
}

var _ = ss.ConnectEvent

func (v *Visualizer) ConnectEventEnter(e *am.Event) bool {
	// TODO port from (d *Debugger) ConnectEventEnter
	return true
}

func (v *Visualizer) ConnectEventState(e *am.Event) {
	// TODO port from (d *Debugger) ConnectEventState
}

var _ = ss.ClientMsg

func (v *Visualizer) ClientMsgEnter(e *am.Event) bool {
	// TODO port from (d *Debugger) ClientMsgEnter
	return true
}

func (v *Visualizer) ClientMsgState(e *am.Event) {
	// TODO port from (d *Debugger) ClientMsgState
}

// func (v *Visualizer) GoToMachAddrState(e *am.Event) {
// 	// TODO GoToMachAddrState time travels to the given address, and optionally
// 	// 	time. Without time, inherits the current time.
// 	// TODO parse URL to dbgtypes.MachAddress via Debugger.ReadyState
// }

// SUB HANDLERS

func (v *Visualizer) hImportData(filename string) error {
	// TODO show error msg (for dump old formats)
	v.Mach.Log("Importing data from %s\n", filename)

	// support URLs
	var reader *bufio.Reader
	u, err := url.Parse(filename)
	if err == nil && u.Host != "" {

		// download
		resp, err := http.Get(filename)
		if err != nil {
			return err
		}
		reader = bufio.NewReader(resp.Body)
	} else {

		// read from fs
		fr, err := os.Open(filename)
		if err != nil {
			return err
		}
		defer fr.Close()
		reader = bufio.NewReader(fr)
	}

	// decompress brotli
	brReader := brotli.NewReader(reader)

	// decode gob
	decoder := gob.NewDecoder(brReader)
	var res []*server.Exportable
	err = decoder.Decode(&res)
	if err != nil {
		return err
	}

	// init clients
	for _, data := range res {
		err := v.Graph.AddMachine(amgraph.MsgDbgToMach(data.MsgStruct))
		if err != nil {
			return err
		}
		v.Mach.Add1(ss.InitClient, am.A{"id": data.MsgStruct.ID})
	}

	// parse txs
	for _, data := range res {
		id := data.MsgStruct.ID
		// parse msgs
		for i := range data.MsgTxs {
			v.Graph.ParseMsgDbg(id, data.MsgTxs[i])
		}
	}

	return nil
}

// hImportSchema imports a machine schema from a YAML file and adds it to the
// graph.
func (v *Visualizer) hImportSchema(filename string) error {
	v.Mach.Log("Importing schema from %s\n", filename)

	data, err := os.ReadFile(filename)
	if err != nil {
		return err
	}

	var (
		schema am.Schema
		index  am.S
		id     string
	)

	// check if this is an am.Serialized machine export (mach.yml)
	if err := yaml.Unmarshal(data, &schema); err != nil {
		return fmt.Errorf("parsing YAML schema: %w", err)
	}
	if len(schema) == 0 {
		return fmt.Errorf("empty YAML schema in %s", filename)
	}

	// sanitize the schema
	parsed, parseErr := schema.Parse()
	if parseErr != nil {
		v.Mach.Log("Warning: %s\n", parseErr)
	}
	schema = parsed

	// state order, based on the YAML key order (for plain schemas)
	if len(index) == 0 {
		index = yamlStateNames(data)
	}
	var missing []string
	for _, name := range schema.Names() {
		if !slices.Contains(index, name) {
			missing = append(missing, name)
		}
	}
	slices.Sort(missing)
	index = slices.Concat(index, missing)
	if len(index) == 0 {
		return fmt.Errorf("no states in YAML schema %s", filename)
	}

	// machine ID from the filename base
	if id == "" {
		id = strings.TrimSuffix(filepath.Base(filename), filepath.Ext(filename))
	}

	// init client
	// state order follows the YAML key order, for deterministic output
	msg := &amgraph.Machine{
		Serialized: &am.Serialized{
			ID:         id,
			StateNames: index,
		},
		Schema: schema,
	}
	if err := v.Graph.AddMachine(msg); err != nil {
		return err
	}
	v.Mach.Add1(ss.InitClient, am.A{"id": id})

	return nil
}

// METHODS

// ImportData imports a telemetry dump and waits for the result.
func (v *Visualizer) ImportData(ctx context.Context, filename string) error {
	if v.Mach.Is1(ss.ImportingData) {
		return fmt.Errorf("import already in progress")
	}
	ok := amhelp.Add1Async(ctx, v.Mach, ss.DataImported,
		ss.ImportingData, am.Pass(&A{Filename: filename}))
	if !ok {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return am.ErrCanceled
	}

	return nil
}

// ImportSchema imports a machine schema and waits for the result.
func (v *Visualizer) ImportSchema(ctx context.Context, filename string) error {
	if v.Mach.Is1(ss.ImportingSchema) {
		return fmt.Errorf("import already in progress")
	}
	ok := amhelp.Add1Async(ctx, v.Mach, ss.SchemaImported,
		ss.ImportingSchema, am.Pass(&A{Filename: filename}))
	if !ok {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return am.ErrCanceled
	}

	return nil
}

// SetMachTime injects machine time (state ticks) into all imported machines,
// so that states with odd ticks render as active. Ticks are indexed by
// [amgraph.Machine.StateNames] (eg the YAML state order) and padded with zeros.
// Passing more ticks than there are states is an error.
func (v *Visualizer) SetMachTime(ticks am.Time) error {
	for id, c := range v.Graph.Machines {
		if len(ticks) > len(c.StateNames) {
			return fmt.Errorf(
				"machine time has %d ticks, but machine %s has %d states",
				len(ticks), id, len(c.StateNames))
		}

		padded := make(am.Time, len(c.StateNames))
		copy(padded, ticks)
		c.Serialized.Time = padded
		c.MTimeSum = 0
		for _, tick := range padded {
			c.MTimeSum += tick
		}
	}

	return nil
}

func (v *Visualizer) Machines() map[string]amgraph.Machine {
	ret := make(map[string]amgraph.Machine)
	for k, c := range v.Graph.Machines {
		ret[k] = *c
	}

	return ret
}

// MachToSvg renders an SVG of mach limited to states and updates it every
// freq using layout.
func (v *Visualizer) MachToSvg(ctx context.Context,
	mach am.Api, states am.S, path string, freq time.Duration, layout D2Layout,
) error {
	// TODO accept a shared gocron scheduler

	if mach == nil {
		return fmt.Errorf("nil machine")
	}
	if v.Mach.Is1(ss.RenderingMach) {
		return fmt.Errorf("already rendering")
	}
	if freq <= 0 {
		freq = time.Second
	}
	if layout == (D2Layout{}) {
		layout = D2LayoutTala
	}
	states = slices.Clone(states)
	if len(states) == 0 {
		states = nil
	}
	path = svgPath(mach.Id(), states, path)

	if err := v.hImportMach(mach); err != nil {
		return err
	}

	args := am.Pass(&A{
		SvgJob: &svgJob{
			machId: mach.Id(),
			mach:   mach,
			states: states,
			path:   path,
			layout: layout,
			freq:   freq,
		},
	})
	if !amhelp.AddSync(ctx, v.Mach, am.S{ss.Start, ss.RenderingMach}, args) {
		return am.ErrCanceled
	}

	return nil
}

// PRIVATE

// renderSvg renders sched from scratch and caches the SVG DOM.
func (v *Visualizer) renderSvg(
	ctx context.Context, sched *svgJob,
) error {
	// refresh the visualizer's graph
	if err := v.hImportMach(sched.mach); err != nil {
		return err
	}

	r := NewRenderer(v.Graph, v.Mach.Log)
	PresetSingle(r)
	r.RenderMachs = []string{sched.machId}
	r.RenderAllowlist = sched.states
	r.OutputFilename = strings.TrimSuffix(sched.path, ".svg")
	r.OutputMermaid = false
	r.OutputD2Svg = true
	r.OutputPng = false
	r.OutputD2Layout = sched.layout
	if err := r.GenDiagrams(ctx); err != nil {
		return err
	}

	f, err := os.Open(sched.path)
	if err != nil {
		return err
	}
	defer f.Close()

	dom, err := goquery.NewDocumentFromReader(f)
	if err != nil {
		return err
	}
	sched.dom = dom

	return nil
}

// updateSvg refreshes the diagram if the tracked ticks changed.
func (v *Visualizer) updateSvg(
	ctx context.Context, sched *svgJob,
) error {
	if ctx.Err() != nil {
		return nil
	}

	sum := sched.mach.Time(sched.states).Sum(nil)
	if sched.dom != nil && sum == sched.machTimeSum {
		return nil
	}

	// missing DOM cache, render from scratch
	if sched.dom == nil {
		if err := v.renderSvg(ctx, sched); err != nil {
			return err
		}
		sched.machTimeSum = sched.mach.Time(sched.states).Sum(nil)
		return nil
	}

	// update the cached DOM, no export needed
	index := sched.states
	if len(index) == 0 {
		index = sched.mach.StateNames()
	}
	err := UpdateCache(ctx, sched.path, sched.dom, &Filters{
		MachId: sched.machId,
		Index:  index,
		Active: sched.mach.ActiveStates(sched.states),
	})
	if err != nil {
		return err
	}
	sched.machTimeSum = sum

	return nil
}

// hImportMach mirrors mach into graph. TODO AI inline
func (v *Visualizer) hImportMach(mach am.Api) error {
	serialized, schema, err := mach.Export()
	if err != nil {
		return err
	}
	id := serialized.ID
	hash := amhelp.SchemaHash(schema)
	graph := v.Graph

	// update in place, unless the schema changed
	if gm, ok := graph.Machines[id]; ok && gm.SchemaHash == hash {
		gm.Serialized = serialized
		gm.MTimeSum = serialized.Time.Sum(nil)
		return nil
	}

	return graph.AddMachine(&amgraph.Machine{
		Serialized: serialized,
		SchemaHash: hash,
		Schema:     schema,
		Parent:     mach.ParentId(),
	})
}

// ///// ///// /////

// ///// RENDERER

// ///// ///// /////

// list of predefined (inherited) states
var pkgStates = []am.S{
	ssam.BasicStates.Names(),
	ssam.DisposedStates.Names(),
	ssam.ConnectedStates.Names(),
	ssam.DisposedStates.Names(),
	ssrpc.SharedStates.Names(),
}

type Renderer struct {
	graph *amgraph.Graph

	// config TODO extract
	// TODO add RenderLimit (hard limit on rendered machines, eg regexp +limit1)
	// TODO dimmed active color for multi states

	// Render only these machines as starting points.
	RenderMachs []string
	// Render only these states
	RenderAllowlist am.S
	// Render states as zoomed in (incl their rels)
	RenderZoom am.S
	// Render machine IDs as box titles.
	RenderMachTitles bool
	// Render only machines matching the regular expressions as starting points.
	RenderMachsRe []*regexp.Regexp
	// Skip rendering of these machines.
	RenderSkipMachs []string
	// TODO RenderSkipMachsRe       []regexp.Regexp
	// Distance to render from starting machines.
	RenderDistance int
	// How deep to render from starting machines. Same as RenderDistance, but only
	// for submachines.
	RenderDepth int

	// Render states bubbles.
	RenderStates bool
	// With RenderStates, false will hide Start, and without RenderStates true
	// will render Start.
	RenderStart bool
	// With RenderStates, false will hide Exception, and without RenderStates true
	// will render Exception.
	RenderException bool
	// With RenderStates, false will hide Ready, and without RenderStates true
	// will render Ready.
	RenderReady bool
	// Render states which have pipes being rendered, even if the state should
	// not be rendered.
	RenderPipeStates bool
	// Render group of pipes as mach->mach
	RenderPipes bool
	// Render pipes to non-rendered machines / states.
	RenderHalfPipes bool
	// Render detailed pipes as state -> state
	RenderDetailedPipes bool
	// Render relation between states. TODO After relation
	// TODO specific relations
	RenderRelations bool
	// Style currently active states. TODO style errors red
	RenderActive bool
	// Render the parent relation. Ignored when RenderNestSubmachines.
	RenderParentRel bool
	// Render submachines nested inside their parents. See also RenderDepth.
	RenderNestSubmachines bool
	// Render a tags box for machines having some.
	// TODO doesnt work?
	RenderTags bool
	// Render RPC connections
	RenderConns bool
	// Render RPC connections to non-rendered machines.
	RenderHalfConns bool
	// Render a parent relation to and from non-rendered machines.
	RenderHalfHierarchy bool
	// Render inherited states.
	RenderInherited bool
	// Mark inherited states. TODO refac to RenderMarkOwnStates
	RenderMarkInherited bool

	// Filename without an extension.
	OutputFilename string
	// Render a D2 svg in addition to the plain text version.
	OutputD2Svg bool
	// Render a Mermaid svg in addition to the plain text version.
	OutputMermaidSvg bool
	// Layout engine used for D2 SVG/PNG output: D2LayoutElk (default),
	// D2LayoutDagre, D2LayoutTala, or D2LayoutNone (write the .d2 source only).
	OutputD2Layout D2Layout
	// Also rasterize the diagram into a PNG (pure Go, no browser required).
	OutputPng bool

	// TODO refac to prefixes -d2-png, -d2-elk, -mermaid-elk

	// Output a D2 diagram (default)
	OutputD2 bool
	// Output a Mermaid diagram (basic support only).
	OutputMermaid bool

	// mach_id => ab
	// mach_id:state1 => ac
	// mach_id:state2 => ad
	// ...
	shortIdMap map[string]string
	lastId     string
	buf        strings.Builder
	adjMap     map[string]map[string]amgraph.Edge
	// rendered RPC connections. Key "source:target".
	renderedPipes map[string]struct{}
	// rendered RPC connections. Key "mach_id:mach_id".
	renderedConns map[string]struct{}
	// rendered parents relations
	renderedParents map[string]struct{}
	// machine already rendered (full or half)
	renderedMachs map[string]struct{}
	// skipped adjacent machs to render as half machines
	adjsMachsToRender []string
	log               func(msg string, args ...any)
}

func NewRenderer(
	graph *amgraph.Graph, logger func(msg string, args ...any),
) *Renderer {
	vis := &Renderer{
		log:   logger,
		graph: graph,

		// output defaults
		OutputD2:       true,
		OutputMermaid:  true,
		OutputD2Svg:    true,
		OutputD2Layout: D2LayoutElk,
	}

	vis.RenderDefaults()

	return vis
}

func (r *Renderer) RenderDefaults() {
	// ON

	r.RenderMachTitles = true
	r.RenderReady = true
	r.RenderStart = true
	r.RenderException = true
	r.RenderPipeStates = true
	r.RenderActive = true

	r.RenderStates = true
	r.RenderRelations = true
	r.RenderParentRel = true
	r.RenderPipes = true
	r.RenderTags = true
	r.RenderConns = true
	r.RenderInherited = true
	r.RenderMarkInherited = true

	r.RenderHalfConns = true
	r.RenderHalfHierarchy = true
	r.RenderHalfConns = true

	// OFF

	r.RenderNestSubmachines = false
	r.RenderDetailedPipes = false
	r.RenderDistance = -1
	r.RenderDepth = 10

	r.RenderMachs = nil
	r.RenderMachsRe = nil
}

func (r *Renderer) shortId(longId string) string {
	if _, ok := r.shortIdMap[longId]; ok {
		return r.shortIdMap[longId]
	}

	shortId := genId(r.lastId)
	r.lastId = shortId
	r.shortIdMap[longId] = shortId

	return r.lastId
}

func (r *Renderer) GenDiagrams(ctx context.Context) error {
	if r.OutputFilename == "" {
		r.OutputFilename = "am-vis"
	}

	r.log("DIAGRAM %s", r.OutputFilename)

	if r.OutputMermaid {
		if err := r.outputMermaid(ctx); err != nil {
			return fmt.Errorf("failed to generate mermaid: %w", err)
		}
	}

	if ctx.Err() != nil {
		return ctx.Err()
	}

	if r.OutputD2 {
		if err := r.outputD2(ctx); err != nil {
			return fmt.Errorf("failed to generate D2: %w", err)
		}
	}

	r.log("Done %s", r.OutputFilename)

	return nil
}

func (r *Renderer) outputMermaid(ctx context.Context) error {
	r.log("Generating mermaid\n")

	r.cleanBuffer()
	r.buf.WriteString(
		"%%{init: {'flowchart': {'defaultRenderer': 'elk'}} }%%\n",
	)
	r.buf.WriteString("flowchart LR\n")

	graphMap := r.graph.AdjacencyMap()

	if r.RenderActive {
		r.buf.WriteString("\tclassDef _active color:black,fill:yellow;\n")
	}

	for src, targets := range graphMap {
		src, err := r.graph.Vertex(src)
		if err != nil {
			return fmt.Errorf("failed to get vertex for source %s: %w", src, err)
		}

		// render machines
		if src.StateName == "" {
			_ = r.outputMermaidMach(ctx, src.MachId, targets)
		}
	}

	// generate mermaid
	mermaid := []byte(r.buf.String())
	err := os.WriteFile(r.OutputFilename+".mermaid", mermaid, 0o644)
	if err != nil {
		return fmt.Errorf("failed to write mermaid file: %w", err)
	}

	// render svg
	if r.OutputMermaidSvg {
		r.log("Generating svg\n%s\n")
		cmd := exec.CommandContext(ctx, "mmdc", "-i", r.OutputFilename+".mermaid",
			"-o", r.OutputFilename+".svg", "-b", "black", "-t", "dark", "-c",
			"am-vis.mermaid.json")
		err = cmd.Run()
		if err != nil {
			return fmt.Errorf("failed to execute mmdc command for svg: %w", err)
		}
	}

	r.log("Done")
	return nil
}

func (r *Renderer) outputMermaidMach(
	ctx context.Context, machId string, targets map[string]amgraph.Edge,
) error {
	// blacklist
	if slices.Contains(r.RenderSkipMachs, machId) {
		return nil
	}

	// allowlist
	if !r.isMachAllowed(machId) && !r.isMachCloseEnough(machId) {
		return nil
	}

	c := r.graph.Machines[machId]
	if c == nil {
		return fmt.Errorf("no client for mach %s", machId)
	}
	tags := ""
	if r.RenderTags && len(c.Tags) > 0 {
		// TODO linebreaks sometimes
		tags = "<br>#" + strings.Join(c.Tags, " #")
	}

	r.buf.WriteString("\tsubgraph " + r.shortId(machId) + "[" + machId +
		tags + "]\n")
	r.buf.WriteString("\t\tdirection TB\n")

	parent := ""
	pipes := ""
	conns := ""
	for _, edge := range targets {
		if ctx.Err() != nil {
			return nil // expired
		}

		target, err := r.graph.Vertex(edge.Target)
		if err != nil {
			return fmt.Errorf("failed to get vertex for target %s: %w", edge.Target,
				err)
		}
		data := edge.Properties.Data.(*amgraph.EdgeData)
		shortIdTarget := r.shortId(edge.Target)

		// states
		if r.RenderStates && data.MachHas != nil {
			r.buf.WriteString("\t\t" + shortIdTarget + "([" + target.StateName +
				"])\n")

			// relations
			if r.RenderRelations {
				state := c.Schema[target.StateName]

				for _, relState := range state.Require {
					r.buf.WriteString("\t\t" + shortIdTarget + " --o " +
						r.shortId(machId+":"+relState) + "\n")
				}
				for _, relState := range state.Add {
					r.buf.WriteString("\t\t" + shortIdTarget + " --> " +
						r.shortId(machId+":"+relState) + "\n")
				}
				for _, relState := range state.Remove {
					shortRelId := r.shortId(machId + ":" + relState)
					if shortRelId == shortIdTarget {
						continue
					}
					r.buf.WriteString("\t\t" + shortIdTarget + " --x " +
						shortRelId + "\n")
				}
			}
		}

		// parent
		if r.RenderParentRel && data.MachChildOf {
			parent = "\t" + r.shortId(edge.Source) + " ==o " + shortIdTarget + "\n"
		}

		// pipes
		if r.RenderPipes {
			for _, mp := range data.MachPipesTo {
				sym := ">"
				if mp.MutType == am.MutationRemove {
					sym = "x"
				}

				if r.RenderDetailedPipes {
					pipes += "\t%% " + edge.Source + ":" + mp.FromState +
						" --" + sym + " " + edge.Target + ":" + mp.ToState + "\n"
					pipes += "\t" + r.shortId(edge.Source+":"+mp.FromState) +
						" --" + sym + " " + r.shortId(edge.Target+":"+mp.ToState) + "\n"
				} else {
					tmp := "\t" + r.shortId(edge.Source) +
						" --> " + r.shortId(edge.Target) + "\n"
					if !strings.Contains(pipes, tmp) {
						pipes += tmp
					}
				}
			}
		}

		// RPC conns
		if r.RenderConns && data.MachConnectedTo {
			conns += "\t" + r.shortId(edge.Source) +
				" .-> " + shortIdTarget + "\n"
		}
	}

	if r.RenderActive {
		var active am.S
		for idx, tick := range c.Time {
			if !am.IsActiveTick(tick) {
				continue
			}
			name := c.StateNames[idx]
			shortId := r.shortId(machId + ":" + name)
			active = append(active, shortId)
		}

		if len(active) > 0 {
			r.buf.WriteString(
				"\t\tclass " + strings.Join(active, ",") + " _active;\n",
			)
		}
	}

	r.buf.WriteString("\tend\n")

	if parent != "" {
		r.buf.WriteString(parent)
	}

	if pipes != "" {
		r.buf.WriteString(pipes)
	}

	if conns != "" {
		r.buf.WriteString(conns)
	}

	r.buf.WriteString("\n\n")

	return nil
}

func (r *Renderer) stateHasRenderedPipes(machId, stateName string) bool {
	if !r.RenderPipeStates || !r.RenderDetailedPipes {
		return false
	}

	// all outbound links
	for _, edge := range r.adjMap[machId] {
		// all pipes (mach -> mach)
		for _, mp := range edge.Properties.Data.(*amgraph.EdgeData).MachPipesTo {
			if r.shouldRenderState(edge.Target, mp.ToState) {
				return true
			}
		}
	}

	return false
}

func (r *Renderer) cleanBuffer() {
	r.buf = strings.Builder{}
	r.lastId = ""
	r.shortIdMap = make(map[string]string)
	r.renderedPipes = map[string]struct{}{}
	r.renderedConns = map[string]struct{}{}
	r.renderedMachs = map[string]struct{}{}
	r.renderedParents = map[string]struct{}{}
	r.adjsMachsToRender = nil
}

// fullIdPath returns a slice of strings representing the complete hierarchy of
// IDs, starting from the given machId and traversing through its parents.
// TODO suport errs
func (r *Renderer) fullIdPath(machId string, shorten bool) []string {
	ret := []string{machId}
	if shorten {
		ret[0] = r.shortId(machId)
	}
	mach := r.graph.Machines[machId]
	for mach != nil && mach.Schema != nil && mach.Parent != "" {
		parent := mach.Parent
		if shorten {
			parent = r.shortId(parent)
		}
		// prepend
		ret = slices.Concat([]string{parent}, ret)
		// TODO check for mach is nil and log / err
		mach = r.graph.Machines[mach.Parent]
	}

	return ret
}

func (r *Renderer) shouldRenderMach(machId string) bool {
	if r.isMachAllowed(machId) {
		return true
	}

	if r.isMachCloseEnough(machId) {
		return true
	}

	if r.isMachShallowEnough(machId) {
		return true
	}

	// TODO check if any state from this mach is being rendered

	return false
}

// TODO RenderException renders on a map
func (r *Renderer) shouldRenderState(machId, state string) bool {
	if !r.shouldRenderMach(machId) {
		return false
	}
	allow := r.RenderAllowlist

	// special states
	if !r.RenderStates {
		// Start
		if r.RenderStart && state == ssam.BasicStates.Start {
			return true
		}
		// Ready
		if r.RenderReady && state == ssam.BasicStates.Ready {
			return true
		}
		// Exception
		if r.RenderException && state == am.StateException {
			return true
		}
	}

	// special states and allowlist
	if r.RenderStates {
		// Start
		if !r.RenderStart && state == ssam.BasicStates.Start {
			return false
		}
		// Ready
		if !r.RenderReady && state == ssam.BasicStates.Ready {
			return false
		}
		// Exception
		if !r.RenderException && state == am.StateException {
			return false
		}

		// states allowlist
		if len(allow) > 0 && !slices.Contains(allow, state) {
			return false
		}

		// TODO states skiplist
	}

	// inherited
	statesIndex := r.graph.Machines[machId].StateNames
	if !r.RenderInherited && IsStateInherited(state, statesIndex) {
		// Start
		if r.RenderStart && state == ssam.BasicStates.Start {
			return true
		}
		// Ready
		if r.RenderReady && state == ssam.BasicStates.Ready {
			return true
		}
		// Exception
		if r.RenderException && state == am.StateException {
			return true
		}

		// other inherited
		return false
	}

	return r.RenderStates
}

func (r *Renderer) isMachCloseEnough(machId string) bool {
	if r.RenderDistance == -1 {
		return true
	}

	for _, renderMachId := range r.renderMachIds() {
		path, err := r.graph.ShortestPath(machId, renderMachId)

		if err == nil && len(path) <= r.RenderDistance+1 {
			return true
		}
	}

	return false
}

func (r *Renderer) isMachShallowEnough(machId string) bool {
	if r.RenderDepth < 1 {
		return false
	}

	// check nesting in requested machines
	for _, renderMachId := range r.renderMachIds() {
		fullId := r.fullIdPath(machId, false)
		idxRender := slices.Index(fullId, renderMachId)
		idxMach := slices.Index(fullId, machId)
		if idxRender != -1 && idxMach-idxRender <= r.RenderDepth {
			return true
		}
	}
	if len(r.RenderMachs) > 0 || len(r.RenderMachsRe) > 0 {
		return false
	}

	// check root level
	depth := len(r.fullIdPath(machId, false))
	return depth <= r.RenderDepth
}

// isMachAllowed checks if mach ID is in the allowlist.
func (r *Renderer) isMachAllowed(id string) bool {
	if slices.Contains(r.renderMachIds(), id) {
		return true
	}

	// true when filters are nil
	return len(r.RenderMachs) == 0 && len(r.RenderMachsRe) == 0
}

func (r *Renderer) renderMachIds() []string {
	ret := slices.Clone(r.RenderMachs)

	for _, re := range r.RenderMachsRe {
		for _, client := range r.graph.Machines {
			if re.MatchString(client.ID) {
				ret = append(ret, client.ID)
			}
		}
	}

	// TODO cache
	return ret
}

// ///// ///// /////

// ///// FUNCS

// ///// ///// /////

// A contains args for the Visualizer states.
type A struct {
	am.ArgsBase `json:"-"`

	Filename string
	SvgJob   *svgJob
}

// ArgsPrefix returns the args prefix.
func (A) ArgsPrefix() string {
	return "vis"
}

// svgJob tracks a rendered machine and its SVG cache.
type svgJob struct {
	machId string
	mach   am.Api
	states am.S
	path   string
	layout D2Layout
	freq   time.Duration
	dom    *goquery.Document
	// machTimeSum is the sum of tracked state ticks at the last update.
	machTimeSum uint64
}

func IsStateInherited(state string, machStates am.S) bool {
	if state == am.StateException {
		return true
	}

	// check if all present from a group
	for _, states := range pkgStates {
		// check if the right group
		if !slices.Contains(states, state) {
			continue
		}
		// check if all present in mach
		if len(am.StatesDiff(states, machStates)) == 0 {
			return true
		}
	}

	return false
}

// yamlStateNames returns the top-level keys of a YAML document, in order.
func yamlStateNames(yamlData []byte) []string {
	var root yaml.Node
	var stateNames []string
	if err := yaml.Unmarshal(yamlData, &root); err != nil {
		return nil
	}

	var mapNode *yaml.Node
	if root.Kind == yaml.DocumentNode && len(root.Content) > 0 {
		mapNode = root.Content[0]
	} else if root.Kind == yaml.MappingNode {
		mapNode = &root
	}
	if mapNode == nil || mapNode.Kind != yaml.MappingNode {
		return nil
	}

	for i := 0; i < len(mapNode.Content); i += 2 {
		name := strings.TrimSpace(mapNode.Content[i].Value)
		if name != "" {
			stateNames = append(stateNames, name)
		}
	}

	return stateNames
}

// svgPath resolves and normalizes the SVG output path.
func svgPath(machId string, states am.S, path string) string {
	if path == "" {
		tracked := slices.Clone(states)
		slices.Sort(tracked)
		path = fmt.Sprintf("./%s-%s.svg", machId, tracked.Hash())
	}
	if !strings.HasSuffix(strings.ToLower(path), ".svg") {
		path += ".svg"
	}

	return path
}

// ///// ///// /////

// ///// CACHE

// ///// ///// /////

// Generates the characters used in the ID: "a-z" and "0-9".
var characters = "abcdefghijklmnopqrstuvwxyz0123456789"

func genId(lastId string) string {
	// If the ID is empty, start with the first character
	if lastId == "" {
		return string(characters[0])
	}

	runes := []rune(lastId)
	idx := len(runes) - 1

	for {
		// Increment the current character if it's not the last character in
		// `characters`.
		charPos := strings.IndexRune(characters, runes[idx])
		if charPos < len(characters)-1 {
			runes[idx] = rune(characters[charPos+1])
			return string(runes)
		}

		// Reset the current character and move to the next character to the left.
		runes[idx] = rune(characters[0])
		idx--

		// If no more characters to increment, prepend the first character.
		if idx < 0 {
			return string(characters[0]) + string(runes)
		}
	}
}

// Filters filter a rendered graph for the desired output.
type Filters struct {
	// Machine to filter TODO inline as map[string] to other fields
	MachId string
	// list of states to process
	Index am.S
	// currently active states (inactive = states - active)
	Active am.S
	// currently highlighted states (dimmed = states - highlighted)
	Highlighted am.S
	// currently visible states (hidden = states - visible)
	Visible am.S
	// currently selected states
	Selected am.S
	// {StateFrom, StateTo, [am.Relation.String()]}
	HighlightedRels [][3]string
}

func (f *Filters) Empty() bool {
	return f.Active == nil && f.Highlighted == nil &&
		f.Visible == nil && f.Selected == nil && f.HighlightedRels == nil
}

// UpdateCache updates [dom] according to [fragments], and saves to [filepath].
// Only single-machine diagrams are supported.
func UpdateCache(
	ctx context.Context, filepath string, dom *goquery.Document, filters *Filters,
) error {
	// TODO refac to class changes only

	for _, state := range filters.Index {
		if ctx.Err() != nil {
			return nil
		}

		isActive := slices.Contains(filters.Active, state)
		isStart := state == ssam.BasicStates.Start
		isReady := state == ssam.BasicStates.Ready
		isErr := state == am.StateException ||
			strings.HasPrefix(state, am.PrefixErr)
		isSelected := slices.Contains(filters.Selected, state)

		fillTxt := "#CDD6F4"
		classTxt := "text-bold fill-N1"

		strokeInner := "white"
		fillInner := "#45475A"
		classInner := "fill-B5"

		if isActive {
			fillTxt = "black"
			classTxt = "text-bold"

			strokeInner = "#5F5C5C"
			fillInner = colorActiveBg
			classInner = "stroke-B1"

			if isReady {
				fillInner = colorReadyBg
			} else if isStart {
				fillInner = colorStartBg
			} else if isErr {
				fillInner = colorErrBg
			}
		}

		// update

		// query TODO query class
		txt := dom.Find("g > text:contains(" + state + ")").
			// exact text match
			FilterFunction(func(i int, s *goquery.Selection) bool {
				return s.Text() == state
			})
		inner := txt.Prev()
		root := txt.Parent()

		// TODO get from classes
		cssTxt := "text-anchor: middle; font-size: 30px;"
		cssInner := ""
		if isSelected {
			cssTxt += "fill: black;"
			cssInner += "fill: " + colorSelected + ";"
		}
		if root.Is(".state-zoom") {
			cssTxt = "text-anchor: middle; font-size: 50px;"
			cssInner = "stroke-width:10;"
		}

		// colors
		txt.SetAttr("fill", fillTxt).
			SetAttr("class", classTxt).
			SetAttr("style", cssTxt)
		inner.Children().
			SetAttr("stroke", strokeInner).
			SetAttr("class", classInner).
			SetAttr("style", cssInner).
			First().
			SetAttr("fill", fillInner)

		// CSS TODO use attrs
		css := ""
		if filters.Highlighted != nil &&
			!slices.Contains(filters.Highlighted, state) {
			css += "opacity: 0.4;"
		}
		if filters.Visible != nil && !slices.Contains(filters.Visible, state) {
			css += "display: none;"
		}

		root.SetAttr("style", css)

		// TODO apply fragments to relation lines
		//  g > path.connection - attr "d" - start/end
	}

	// relations
	qAllRels := "g.add, g.rem, g.rem2, g.req"

	// highlight rels for highlited states
	if filters.HighlightedRels != nil {
		// dim all
		dom.Find(qAllRels).SetAttr("opacity", "0.2")

		// undim highlighted
		for _, rel := range filters.HighlightedRels {
			from := rel[0]
			to := rel[1]
			q := fmt.Sprintf("g.M_%s.F_%s.T_%s.", filters.MachId, from, to)
			switch rel[2] {
			case am.RelationAdd.String():
				dom.Find(q + "add").RemoveAttr("opacity")
			case am.RelationRemove.String():
				dom.Find(q + "rem, " + q + "rem2").RemoveAttr("opacity")
			case am.RelationRequire.String():
				dom.Find(q + "req").RemoveAttr("opacity")
			}
		}
	} else if filters.Highlighted != nil {
		// dim all
		dom.Find(qAllRels).SetAttr("opacity", "0.2")

		// undim highlighted
		for _, state := range filters.Highlighted {
			q := fmt.Sprintf("g.M_%s.F_%s, g.M_%s.T_%s",
				filters.MachId, state, filters.MachId, state)
			dom.Find(q).Each(func(i int, selection *goquery.Selection) {
				for _, state2 := range filters.Highlighted {
					if state == state2 {
						continue
					}

					if selection.HasClass("F_"+state2) ||
						selection.HasClass("T_"+state2) {

						selection.RemoveAttr("opacity")
						break
					}
				}
			})
		}
	} else {
		// reset
		dom.Find(qAllRels).RemoveAttr("opacity")
	}

	// hide rels for non-visible states
	if filters.Visible != nil {
		// hide all
		dom.Find(qAllRels).SetAttr("visibility", "hidden")

		// show visible
		for _, state := range filters.Visible {
			q := fmt.Sprintf("g.M_%s.F_%s, g.M_%s.T_%s",
				filters.MachId, state, filters.MachId, state)
			dom.Find(q).Each(func(i int, selection *goquery.Selection) {
				for _, state2 := range filters.Visible {
					if state == state2 {
						continue
					}

					if selection.HasClass("F_"+state2) ||
						selection.HasClass("T_"+state2) {

						selection.RemoveAttr("visibility")
						break
					}
				}
			})
		}
	} else {
		// reset
		dom.Find(qAllRels).RemoveAttr("visibility")
	}

	// mark rels for selected states
	// reset
	dom.Find("g.rem2 > path").SetAttr("stroke", colorRelRemove).
		SetAttr("style", "stroke-width: 4")
	dom.Find("g.rem > path").SetAttr("stroke", colorRelRemove).
		SetAttr("style", "stroke-width: 2")
	dom.Find("g.req > path").SetAttr("stroke", colorRelRequire).
		SetAttr("style", "stroke-width: 2")
	dom.Find("g.add > path").SetAttr("stroke", colorRelAdd).
		SetAttr("style", "stroke-width: 2")
	// reset relation zoom
	dom.Find("g.rel-zoom > path").
		SetAttr("style", "stroke-width: 10")

	// selected state
	if filters.Selected != nil {
		for _, state := range filters.Selected {
			q := fmt.Sprintf("g.M_%s.F_%s > path, g.M_%s.T_%s > path",
				filters.MachId, state, filters.MachId, state)
			dom.Find(q).SetAttr("stroke", colorSelected).
				SetAttr("style", "stroke-width: 5")
		}
	}

	// save the result
	if ctx.Err() != nil {
		return nil
	}
	html, err := goquery.OuterHtml(dom.Selection)
	if err != nil {
		return err
	}

	return os.WriteFile(filepath, []byte(html), 0o644)
}
