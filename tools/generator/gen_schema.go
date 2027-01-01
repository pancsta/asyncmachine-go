// Package generator generates state-machine schemas, grafana dashboards, and
// AI agent skills.
package generator

// TODO rewrite:
//  - repeated cli params
//  - AST
//  - embed pkg/states/states_utils.go
//  	- optional with pkg/states/global

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"reflect"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"unicode"

	"github.com/dave/jennifer/jen"
	"gopkg.in/yaml.v3"

	amhelp "github.com/pancsta/asyncmachine-go/pkg/helpers"
	am "github.com/pancsta/asyncmachine-go/pkg/machine"
	ssam "github.com/pancsta/asyncmachine-go/pkg/states"
	"github.com/pancsta/asyncmachine-go/tools/generator/cli"
	"github.com/pancsta/asyncmachine-go/tools/generator/states"
)

const (
	pkgMachine          = "github.com/pancsta/asyncmachine-go/pkg/machine"
	pkgStates           = "github.com/pancsta/asyncmachine-go/pkg/states"
	pkgRpcStates        = "github.com/pancsta/asyncmachine-go/pkg/rpc/states"
	pkgWorkerPoolStates = "github.com/pancsta/asyncmachine-go/pkg/x/" +
		"workerpool/states"
	pkgClusterStates = "github.com/pancsta/asyncmachine-go/pkg/cluster/states"
	pkgGlobal        = "github.com/pancsta/asyncmachine-go/pkg/states/global"
)

var (
	ssG = states.GeneratorStates
	sgG = states.GeneratorGroups
)

type SchemaGenerator struct {
	Mach *am.Machine

	Name string
	// N is the first letter of Name
	N           string
	Global      bool
	NoReflect   bool
	States      []string
	StatesAuto  []string
	StatesMulti []string
	Groups      []string
	// State1 -> Rel -> State2,State3
	Relations [][3]string
	StateTags map[string][]string
}

// TODO return err
func (g *SchemaGenerator) parseParams(p cli.SchemaParams) {
	g.StateTags = make(map[string][]string)

	for _, item := range p.Inherit {
		for _, inherit := range strings.Split(item, ",") {
			inherit = strings.TrimSpace(inherit)
			if inherit == "" {
				continue
			}
			// TODO enum, merge with CLI
			switch inherit {
			case "basic":
				g.Mach.Add1(ssG.InheritBasic, nil)
			case "connected":
				g.Mach.Add1(ssG.InheritConnected, nil)
			case "disposed":
				g.Mach.Add1(ssG.InheritDisposed, nil)
			case "rpc/statesrc":
				g.Mach.Add1(ssG.InheritRpcStateSource, nil)
			case "workerpool/worker":
				g.Mach.Add1(ssG.InheritNodeWorker, nil)
			case "cluster":
				g.Mach.Add1(ssG.InheritCluster, nil)
			default:
				// TODO err
				panic(fmt.Sprintf("unknown inherit: %s", inherit))
			}
		}
	}

	// states
	var rawStates []string
	if p.States != "" {
		rawStates = append(rawStates, strings.Split(p.States, ",")...)
	}
	rawStates = append(rawStates, p.State...)

	reTag := regexp.MustCompile(`#([a-zA-Z0-9_\-\/]+)`)

	for _, state := range rawStates {
		state = strings.TrimSpace(state)
		if state == "" {
			continue
		}

		var tags []string
		matches := reTag.FindAllStringSubmatch(state, -1)
		for _, match := range matches {
			if len(match) > 1 && match[1] != "" {
				tags = append(tags, match[1])
			}
		}
		state = reTag.ReplaceAllString(state, "")

		// multi, auto, relations
		props := strings.Split(state, ":")
		name := capitalizeFirstLetter(props[0])
		g.States = append(g.States, name)

		if len(tags) > 0 {
			g.StateTags[name] = tags
		}

		if len(props) < 2 {
			continue
		}
		props = props[1:]

		for _, prop := range props {
			if prop == "" {
				continue
			}
			switch prop {
			case "auto":
				g.StatesAuto = append(g.StatesAuto, name)
			case "multi":
				g.StatesMulti = append(g.StatesMulti, name)
			default:
				// Require(
				if !strings.Contains(prop, "(") {
					fmt.Printf("wrong format")
					os.Exit(1)
				}

				rel := strings.Split(strings.TrimRight(prop, ")"), "(")
				if len(rel[0]) == 0 || len(rel[1]) == 0 {
					fmt.Printf("wrong format")
					os.Exit(1)
				}
				relName := capitalizeFirstLetter(rel[0])
				relStates := rel[1]

				g.Relations = append(g.Relations, [3]string{name, relName, relStates})
			}
		}
	}

	// groups
	var rawGroups []string
	if p.Groups != "" {
		rawGroups = append(rawGroups, strings.Split(p.Groups, ",")...)
	}
	rawGroups = append(rawGroups, p.Group...)

	for _, group := range rawGroups {
		group = strings.TrimSpace(group)
		if group == "" {
			continue
		}
		g.Groups = append(g.Groups, capitalizeFirstLetter(group))
		g.Mach.Add1(ssG.GroupsLocal, nil)
	}

	g.Name = capitalizeFirstLetter(p.Name)
	g.N = string(g.Name[0])
	g.Global = p.Global
	g.NoReflect = p.NoReflect
}

var _ = ssG.Inherit

func (g *SchemaGenerator) InheritEnter(e *am.Event) bool {
	return g.Mach.Any1(sgG.Inherit...)
}

var _ = ssG.Groups

func (g *SchemaGenerator) GroupsEnter(e *am.Event) bool {
	return g.Mach.Any1(ssG.GroupsInherited, ssG.GroupsLocal)
}

// Output renders the generated schema file using github.com/dave/jennifer.
func (g *SchemaGenerator) Output() string {
	ssN := "ss" + g.N
	sgN := "sg" + g.N

	f := jen.NewFile("states")

	f.ImportAlias(pkgMachine, "am")
	if g.Mach.Any1(ssG.InheritBasic, ssG.InheritConnected, ssG.InheritDisposed) {
		f.ImportAlias(pkgStates, "ssam")
	}
	if g.Mach.Is1(ssG.InheritRpcStateSource) {
		f.ImportAlias(pkgRpcStates, "ssrpc")
	}
	if g.Mach.Is1(ssG.InheritNodeWorker) {
		f.ImportAlias(pkgWorkerPoolStates, "sswp")
	}
	if g.Mach.Is1(ssG.InheritCluster) {
		f.ImportAlias(pkgClusterStates, "ssc")
	}
	if g.Global {
		f.ImportAlias(pkgGlobal, ".")
		// --global replaces the local states_utils.go (S, SAdd, ...) with a
		// dot-import of pkg/states/global. jennifer only auto-registers imports
		// that are referenced via Qual, but this one must always be present even
		// if this particular file ends up not using any of its symbols (e.g. no
		// groups/relations), so force it and fix up the alias below.
		f.Anon(pkgGlobal)
	}

	g.genStatesDef(f)
	g.genGroupsDef(f)
	g.genSchemaVar(f, ssN)
	g.genExports(f, ssN, sgN)
	g.genConstructor(f)

	out := f.GoString()
	if g.Global {
		out = strings.Replace(out, `_ "`+pkgGlobal+`"`, `. "`+pkgGlobal+`"`, 1)
	}
	if g.NoReflect {
		out = "//go:build !tinygo && !noreflect\n\n" +
			"//go:generate go run ./gen\n\n" + out
	}

	return out
}

// genStatesDef renders the {Name}StatesDef struct.
func (g *SchemaGenerator) genStatesDef(f *jen.File) {
	f.Commentf("%sStatesDef contains all the states of the [%s] state-machine.",
		g.Name, g.Name)

	f.Type().Id(g.Name + "StatesDef").StructFunc(func(s *jen.Group) {
		s.Op("*").Qual(pkgMachine, "StatesBase")
		s.Line()

		for _, state := range g.States {
			s.Id(state).String()
		}

		firstInherit := true
		addInherit := func(comment, path, typ string) {
			if firstInherit {
				s.Line()
				firstInherit = false
			}
			s.Comment(comment)
			s.Op("*").Qual(path, typ)
		}

		if g.Mach.Is1(ssG.InheritBasic) {
			addInherit(
				"inherit from BasicStatesDef", pkgStates, "BasicStatesDef",
			)
		}
		if g.Mach.Is1(ssG.InheritConnected) {
			addInherit(
				"inherit from ConnectedStatesDef", pkgStates, "ConnectedStatesDef",
			)
		}
		if g.Mach.Is1(ssG.InheritDisposed) {
			addInherit(
				"inherit from DisposedStatesDef", pkgStates, "DisposedStatesDef",
			)
		}
		if g.Mach.Is1(ssG.InheritRpcStateSource) {
			addInherit(
				"inherit from rpc/StateSourceStatesDef", pkgRpcStates,
				"StateSourceStatesDef",
			)
		}
		if g.Mach.Is1(ssG.InheritNodeWorker) {
			addInherit(
				"inherit from workerpool/StateSourceStatesDef", pkgWorkerPoolStates,
				"StateSourceStatesDef",
			)
		}
		if g.Mach.Is1(ssG.InheritCluster) {
			addInherit(
				"inherit from cluster/ClusterStatesDef", pkgClusterStates,
				"ClusterStatesDef",
			)
		}
	})
}

// genGroupsDef renders the {Name}GroupsDef struct.
func (g *SchemaGenerator) genGroupsDef(f *jen.File) {
	f.Commentf("%sGroupsDef contains all the state groups [%s] state-machine.",
		g.Name, g.Name)

	f.Type().Id(g.Name + "GroupsDef").StructFunc(func(s *jen.Group) {
		if g.Mach.Is1(ssG.InheritConnected) {
			s.Op("*").Qual(pkgStates, "ConnectedGroupsDef")
		}
		if g.Mach.Is1(ssG.InheritNodeWorker) {
			s.Op("*").Qual(pkgWorkerPoolStates, "WorkerGroupsDef")
		}
		if g.Mach.Is1(ssG.InheritCluster) {
			s.Op("*").Qual(pkgClusterStates, "ClusterGroupsDef")
		}
		for _, group := range g.Groups {
			s.Id(strings.Split(group, "(")[0]).Add(g.idS())
		}
	})
}

// idS resolves the S type/identifier: package-qualified (dot-imported) when
// the schema is generated with --global, otherwise a plain local identifier
// coming from the package-local states_utils.go. Both render as the bare
// "S" token; only the import registration differs.
func (g *SchemaGenerator) idS() *jen.Statement {
	if g.Global {
		return jen.Qual(pkgGlobal, "S")
	}
	return jen.Id("S")
}

// multiLit renders a bracketed, comma-separated, always-multiline list of
// items. Unlike jen.Values/jen.Call, this keeps one item per line even when
// items carry their own leading comment, so comments stay attached to the
// right item once gofmt reflows the call/literal.
func multiLit(open, close string, items ...jen.Code) *jen.Statement {
	return jen.Custom(jen.Options{
		Open:      open,
		Close:     close,
		Separator: ",",
		Multi:     true,
	}, items...)
}

// genSchemaVar renders the {Name}Schema var, merging inherited schemas (if
// any) with the local one.
// TODO support short single-indent form
//
//	  var LaygenPageSchema = ssam.BasicSchema.
//		  Merge(ssam.ConnectedSchema).
//		  Merge(ssam.DisposedSchema).Merge(am.Schema{
//	    ss.State: ...
func (g *SchemaGenerator) genSchemaVar(f *jen.File, ssN string) {
	f.Commentf("%sSchema represents all relations and properties of [%sStates].",
		g.Name, g.Name)

	schemaLit := jen.Qual(pkgMachine, "Schema").
		Add(multiLit("{", "}", g.stateEntries(ssN)...))
	if !g.Mach.Is1(ssG.Inherit) {
		f.Var().Id(g.Name + "Schema").Op("=").Add(schemaLit)
		return
	}

	var mergeArgs []jen.Code
	addInherit := func(comment string, code jen.Code) {
		mergeArgs = append(mergeArgs, jen.Comment(comment).Line().Add(code))
	}

	if g.Mach.Is1(ssG.InheritBasic) {
		addInherit("inherit from BasicSchema",
			jen.Qual(pkgStates, "BasicSchema"))
	}
	if g.Mach.Is1(ssG.InheritConnected) {
		addInherit("inherit from ConnectedSchema",
			jen.Qual(pkgStates, "ConnectedSchema"))
	}
	if g.Mach.Is1(ssG.InheritDisposed) {
		addInherit("inherit from DisposedSchema",
			jen.Qual(pkgStates, "DisposedSchema"))
	}
	if g.Mach.Is1(ssG.InheritRpcStateSource) {
		addInherit("inherit from rpc/StateSourceSchema",
			jen.Qual(pkgRpcStates, "StateSourceSchema"))
	}
	if g.Mach.Is1(ssG.InheritNodeWorker) {
		addInherit("inherit from workerpool/WorkerSchema",
			jen.Qual(pkgWorkerPoolStates, "WorkerSchema"))
	}
	if g.Mach.Is1(ssG.InheritCluster) {
		addInherit("inherit from cluster/ClusterSchema",
			jen.Qual(pkgClusterStates, "ClusterSchema"))
	}
	mergeArgs = append(mergeArgs, schemaLit)

	f.Var().Id(g.Name+"Schema").Op("=").
		Qual(pkgMachine, "Schema").Values().Dot("Merge").
		Add(multiLit("(", ")", mergeArgs...))
}

// stateEntries renders the ordered ss{N}.State: {...} entries of a schema
// literal.
func (g *SchemaGenerator) stateEntries(ssN string) []jen.Code {
	var entries []jen.Code
	for _, state := range g.States {
		entries = append(entries,
			jen.Id(ssN).Dot(state).Op(":").Add(g.stateValue(ssN, state)))
	}
	return entries
}

// stateValue renders the {Auto, Multi, <relations>, Tags} value of a single
// state.
func (g *SchemaGenerator) stateValue(ssN, state string) jen.Code {
	var props []jen.Code

	if slices.Contains(g.StatesAuto, state) {
		props = append(props, jen.Id("Auto").Op(":").True())
	}
	if slices.Contains(g.StatesMulti, state) {
		props = append(props, jen.Id("Multi").Op(":").True())
	}
	for _, rel := range g.Relations {
		if rel[0] != state {
			continue
		}
		props = append(props, g.relationValue(ssN, rel))
	}
	if tags, ok := g.StateTags[state]; ok && len(tags) > 0 {
		var tagLits []jen.Code
		for _, tag := range tags {
			tagLits = append(tagLits, jen.Lit(tag))
		}
		props = append(props,
			jen.Id("Tags").Op(":").Index().String().Values(tagLits...))
	}

	return multiLit("{", "}", props...)
}

// relationValue renders a single Require/Add/Remove/etc relation, either to
// other states, or to a group (optionally extended with extra states).
func (g *SchemaGenerator) relationValue(ssN string, rel [3]string) jen.Code {
	sgN := "sg" + g.N
	source := strings.Split(rel[2], ";")

	// relation to a group TODO >1
	if strings.HasPrefix(source[0], "_") {
		group := jen.Id(sgN).Dot(source[0][1:])
		var extra []jen.Code
		if len(source) > 1 {
			extra = append(extra, g.statesLit(ssN, source[1:]))
		}
		return jen.Id(rel[1]).Op(":").Add(group).Dot("Add").Call(extra...)
	}

	// relation to states only
	return jen.Id(rel[1]).Op(":").Add(g.statesLit(ssN, source))
}

// statesLit renders an S{ss{N}.State1, ss{N}.State2, ...} literal.
func (g *SchemaGenerator) statesLit(ssN string, targets []string) jen.Code {
	var items []jen.Code
	for _, target := range targets {
		items = append(items, jen.Id(ssN).Dot(target))
	}
	return g.idS().Values(items...)
}

// genExports renders the EXPORTS AND GROUPS var block.
func (g *SchemaGenerator) genExports(f *jen.File, ssN, sgN string) {
	f.Comment("EXPORTS AND GROUPS")

	f.Var().DefsFunc(func(v *jen.Group) {
		v.Id(ssN).Op("=").Qual(pkgMachine, "NewStates").
			Call(jen.Id(g.Name + "StatesDef").Values())

		newGroupsArgs := []jen.Code{
			jen.Id(g.Name + "GroupsDef").
				Add(multiLit("{", "}", g.groupsDefEntries(ssN)...)),
		}
		if g.Mach.Is1(ssG.InheritConnected) {
			newGroupsArgs = append(newGroupsArgs,
				jen.Qual(pkgStates, "ConnectedGroups"))
		}
		if g.Mach.Is1(ssG.InheritNodeWorker) {
			newGroupsArgs = append(newGroupsArgs,
				jen.Qual(pkgWorkerPoolStates, "WorkerGroups"))
		}
		if g.Mach.Is1(ssG.InheritCluster) {
			newGroupsArgs = append(newGroupsArgs,
				jen.Qual(pkgClusterStates, "ClusterGroups"))
		}
		v.Id(sgN).Op("=").Qual(pkgMachine, "NewStateGroups").Call(newGroupsArgs...)

		v.Line()
		v.Commentf("%sStates contains all the states for the [%s] state-machine.",
			g.Name, g.Name)
		v.Id(g.Name + "States").Op("=").Id(ssN)
		v.Commentf(
			"%sGroups contains all the state groups for the [%s] state-machine.",
			g.Name, g.Name,
		)
		v.Id(g.Name + "Groups").Op("=").Id(sgN)
	})
}

// groupsDefEntries renders the ordered Group: S{...} entries of a
// {Name}GroupsDef literal.
func (g *SchemaGenerator) groupsDefEntries(ssN string) []jen.Code {
	var entries []jen.Code
	for _, group := range g.Groups {
		if strings.Contains(group, "(") {
			data := strings.Split(strings.TrimRight(group, ")"), "(")
			states := strings.Split(data[1], ";")
			entries = append(entries,
				jen.Id(data[0]).Op(":").Add(g.statesLit(ssN, states)))
		} else {
			entries = append(entries, jen.Id(group).Op(":").Add(g.idS().Values()))
		}
	}
	return entries
}

// genConstructor renders the New{Name} constructor function.
func (g *SchemaGenerator) genConstructor(f *jen.File) {
	f.Commentf("New%s creates a new [%s] state-machine in the most basic form.",
		g.Name, g.Name)

	f.Func().Id("New"+g.Name).
		Params(jen.Id("ctx").Qual("context", "Context")).
		Op("*").Qual(pkgMachine, "Machine").
		Block(
			jen.Return(jen.Qual(pkgMachine, "New").
				Call(jen.Id("ctx"), jen.Id(g.Name+"Schema"), jen.Nil())),
		)
}

func NewSchemaGenerator(
	ctx context.Context, param cli.SchemaParams,
) (*SchemaGenerator, error) {
	g := &SchemaGenerator{}
	mach, err := am.NewCommon(ctx, "gen", states.GeneratorSchema, ssG.Names(),
		g, nil, nil)
	if err != nil {
		return nil, err
	}
	// TODO env var?
	// amhelp.MachDebugEnv(mach)

	g.Mach = mach
	g.parseParams(param)

	return g, nil
}

func GenUtilsFile() string {
	return ssam.UtilsFile
}

func capitalizeFirstLetter(s string) string {
	if len(s) == 0 {
		return s
	}
	return string(unicode.ToUpper(rune(s[0]))) + s[1:]
}

// SCHEMA FROM FILE

// SchemaFileToParams reads the YAML schema file specified in params and
// converts it to StatesParams.
func SchemaFileToParams(params cli.SchemaFileParams) (cli.SchemaParams, error) {
	var err error
	if params.File != "" {
		params.FileContent, err = os.ReadFile(params.File)
		if err != nil {
			return cli.SchemaParams{},
				fmt.Errorf("reading YAML schema file %s: %w", params.File, err)
		}
	}

	// Check if this is an am.Serialized machine export
	var ser am.Serialized
	if err := yaml.Unmarshal(params.FileContent, &ser); err == nil &&
		len(ser.StateNames) > 0 {
		p := params.SchemaParamsCommon
		if p.Name == "" && ser.ID != "" {
			p.Name = ser.ID
		}
		return cli.SchemaParams{
			SchemaParamsCommon: p,
			States:             strings.Join(ser.StateNames, ","),
		}, nil
	}

	var schema am.Schema
	if err := yaml.Unmarshal(params.FileContent, &schema); err != nil {
		return cli.SchemaParams{}, fmt.Errorf("parsing YAML schema: %w", err)
	}
	if len(schema) == 0 {
		return cli.SchemaParams{}, errors.New("empty YAML schema")
	}

	// state order
	stateNames := stateNames(params.FileContent)
	if len(stateNames) == 0 {
		stateNames = slices.Collect(maps.Keys(schema))
	}

	var stateTokens []string
	for _, stateName := range stateNames {
		st, ok := schema[stateName]
		if !ok {
			continue
		}

		token := genState(stateName, st)
		stateTokens = append(stateTokens, token)
	}

	statesStr := strings.Join(stateTokens, ",")

	return cli.SchemaParams{
		SchemaParamsCommon: params.SchemaParamsCommon,
		States:             statesStr,
	}, nil
}

func genState(stateName string, st am.State) string {
	parts := []string{stateName}
	if st.Auto {
		parts = append(parts, "auto")
	}
	if st.Multi {
		parts = append(parts, "multi")
	}
	if len(st.Require) > 0 {
		req := strings.Join(st.Require, ";")
		parts = append(parts, fmt.Sprintf("Require(%s)", req))
	}
	if len(st.Add) > 0 {
		add := strings.Join(st.Add, ";")
		parts = append(parts, fmt.Sprintf("Add(%s)", add))
	}
	if len(st.Remove) > 0 {
		rem := strings.Join(st.Remove, ";")
		parts = append(parts, fmt.Sprintf("Remove(%s)", rem))
	}
	if len(st.After) > 0 {
		aft := strings.Join(st.After, ";")
		parts = append(parts, fmt.Sprintf("After(%s)", aft))
	}
	res := strings.Join(parts, ":")
	for _, tag := range st.Tags {
		tag = strings.TrimPrefix(tag, "#")
		if tag != "" {
			res += "#" + tag
		}
	}
	return res
}

func stateNames(yamlData []byte) []string {
	// read YAML key order
	var root yaml.Node
	var stateNames []string
	if err := yaml.Unmarshal(yamlData, &root); err == nil {
		var mapNode *yaml.Node
		if root.Kind == yaml.DocumentNode && len(root.Content) > 0 {
			mapNode = root.Content[0]
		} else if root.Kind == yaml.MappingNode {
			mapNode = &root
		}
		if mapNode != nil && mapNode.Kind == yaml.MappingNode {
			for i := 0; i < len(mapNode.Content); i += 2 {
				name := strings.TrimSpace(mapNode.Content[i].Value)
				if name != "" {
					stateNames = append(stateNames, name)
				}
			}
		}
	}
	return stateNames
}

type S = am.S

func WriteSchemaV3(pkg string, schema string) error {
	if pkg == "" {
		pkg = os.Getenv("GOPACKAGE")
	}
	path := strings.Split(pkg, "/")
	name := path[len(path)-1] + ".gen.go"
	return os.WriteFile(name, []byte(schema), 0o644)
}

type SchemaV3 struct {
	ExportName string
	States     am.States
	Schema     am.Schema
	Groups     any
}

// GenSchemaV3 generates a status v1 schema from an initialized v2 schema.
func GenSchemaV3(schemas []SchemaV3) string {
	// gen intro
	f := jen.NewFile("states")

	// Add the build tag at the very top of the file
	f.HeaderComment("Code generated by am-gen; DO NOT EDIT.")
	f.HeaderComment("//go:build tinygo || noreflect")

	amPath := "github.com/pancsta/asyncmachine-go/pkg/machine"
	f.ImportAlias(amPath, "am")

	// type S = am.S
	f.Comment("S is a type alias for a list of state names.")
	f.Type().Id("S").Op("=").Qual(amPath, "S")

	f.Line()

	suffixes := []string{}

	for _, input := range schemas {
		exportName := input.ExportName
		states := input.States
		schema := input.Schema
		groups := input.Groups
		suffixStart := ToSuffix(exportName)
		suffix := suffixStart
		i := 2
		for slices.Contains(suffixes, suffix) {
			suffix = suffixStart + strconv.Itoa(i)
			i++
		}
		suffixes = append(suffixes, suffix)

		// definitions
		genStatesDef := []jen.Code{}
		genGroupsDef := []jen.Code{}
		genSchema := jen.Dict{}

		// exports
		genStatesInit := jen.Dict{}
		genGroupsInit := jen.Dict{}

		// values init()
		genStateNames := []jen.Code{}
		genGroupsMap := jen.Dict{}
		genGroupsNames := []jen.Code{}

		// states and schema

		for _, name := range states.Names() {
			genStateNames = append(genStateNames, jen.Lit(name))
			if name != am.StateException {
				genStatesDef = append(genStatesDef, jen.Id(name).String())
				genStatesInit[jen.Id(name)] = jen.Lit(name)
			}

			gen := jen.Dict{}
			state := schema[name]
			if state.Auto {
				gen[jen.Id("Auto")] = jen.Lit(true)
			}
			if state.Multi {
				gen[jen.Id("Multi")] = jen.Lit(true)
			}
			if state.Add != nil {
				genRels := []jen.Code{}
				for _, rel := range state.Add {
					if slices.Contains(states.Names(), rel) {
						genRels = append(genRels, jen.Id("ss"+suffix).Dot(rel))

						// dynamic binding
					} else {
						genRels = append(genRels, jen.Lit(rel))
					}
				}
				gen[jen.Id("Add")] = jen.Id("S").Values(genRels...)
			}
			if state.Require != nil {
				genRels := []jen.Code{}
				for _, rel := range state.Require {
					if slices.Contains(states.Names(), rel) {
						genRels = append(genRels, jen.Id("ss"+suffix).Dot(rel))

						// dynamic binding
					} else {
						genRels = append(genRels, jen.Lit(rel))
					}
				}
				gen[jen.Id("Require")] = jen.Id("S").Values(genRels...)
			}
			if state.Remove != nil {
				genRels := []jen.Code{}
				for _, rel := range state.Remove {
					if slices.Contains(states.Names(), rel) {
						genRels = append(genRels, jen.Id("ss"+suffix).Dot(rel))

						// dynamic binding
					} else {
						genRels = append(genRels, jen.Lit(rel))
					}
				}
				gen[jen.Id("Remove")] = jen.Id("S").Values(genRels...)
			}
			if state.After != nil {
				genRels := []jen.Code{}
				for _, rel := range state.After {
					if slices.Contains(states.Names(), rel) {
						genRels = append(genRels, jen.Id("ss"+suffix).Dot(rel))

						// dynamic binding
					} else {
						genRels = append(genRels, jen.Lit(rel))
					}
				}
				gen[jen.Id("After")] = jen.Id("S").Values(genRels...)
			}

			genSchema[jen.Id("ss"+suffix).Dot(name)] = jen.Values(gen)
		}

		// groups

		for _, group := range ExtractGroupsOrdered(groups) {
			name := group.Name
			gStates := group.States
			genGroupsDef = append(genGroupsDef, jen.Id(name).Id("S"))
			genInit := []jen.Code{}
			for _, state := range gStates {
				genInit = append(genInit, jen.Id("ss"+suffix).Dot(state))
			}
			genMap := []jen.Code{}
			for _, state := range gStates {
				genMap = append(genMap, jen.Lit(slices.Index(states.Names(), state)))
			}
			genGroupsInit[jen.Id(name)] = jen.Id("S").Values(genInit...)
			genGroupsMap[jen.Lit(name)] = jen.Values(genMap...)
			genGroupsNames = append(genGroupsNames, jen.Lit(name))
		}

		// GENERATE
		f.Comment("// ///// ///// /////")
		f.Line()
		f.Comment("// ///// " + strings.ToUpper(spaceCase(exportName)))
		f.Line()
		f.Comment("// ///// ///// /////")
		f.Line()

		// type FileStatesDef struct { ... }
		f.Comment(exportName + "StatesDef contains states for " + exportName + ".")
		genStatesDef = slices.Concat(
			[]jen.Code{jen.Op("*").Qual(amPath, "StatesBase")}, genStatesDef)
		f.Type().Id(exportName + "StatesDef").Struct(genStatesDef...)

		f.Line()

		// type FileGroupsDef struct { ... }
		f.Comment(exportName +
			"GroupsDef contains all the state groups of the " +
			exportName + " state schema.")
		f.Type().Id(exportName + "GroupsDef").Struct(genGroupsDef...)

		f.Line()

		// var FileSchema = am.Schema{ ... }
		f.Comment(exportName +
			"Schema represents all relations and properties of " +
			exportName + "States.")
		f.Var().Id(exportName+"Schema").Op("=").
			Qual(amPath, "Schema").Values(genSchema)

		f.Line()

		// exports
		f.Comment("EXPORTS AND GROUPS")
		statesBase := jen.Op("&").Qual(amPath, "StatesBase")
		genStatesInit[jen.Id("StatesBase")] = statesBase.Values(jen.Dict{
			jen.Id("Exception"): jen.Lit("Exception"),
		})
		f.Var().Defs(
			jen.Id("ss"+suffix).Op("=").
				Id(exportName+"StatesDef").Values(genStatesInit),
			jen.Id("sg"+suffix).Op("=").
				Id(exportName+"GroupsDef").Values(genGroupsInit),
			jen.Line(),
			jen.Comment(exportName+"States contains all the states for the "+
				exportName+" state schema."),
			jen.Id(exportName+"States").Op("=").Id("ss"+suffix),
			jen.Line(),
			jen.Comment(exportName+"Groups contains all the state groups for the "+
				exportName+" state schema."),
			jen.Id(exportName+"Groups").Op("=").Id("sg"+suffix),
		)

		f.Line()

		// func init() { ... }
		f.Func().Id("init").Params().Block(
			// Note: I preserved your exact string values here, even though
			// they contain "CreatingExpense" etc. from the previous schema instance.
			jen.Id("ss"+suffix).Dot("SetNames").
				Call(jen.Id("S").Values(genStateNames...)),
			jen.Id("groups").Op(":=").Map(jen.String()).
				Index().Int().Values(genGroupsMap),
			jen.Id("ss"+suffix).Dot("SetStateGroups").Call(
				jen.Id("groups"),
				jen.Index().String().Values(genGroupsNames...),
			),
		)
	}

	// combine
	return fmt.Sprintf("%#v", f)
}

// Group is a state group extracted from a groups struct.
type Group struct {
	Name   string
	States S
}

// ExtractGroups takes any struct and recursively extracts []string fields.
func ExtractGroups(obj any) map[string]S {
	result := make(map[string]S)

	// Start the recursive extraction
	extract(reflect.ValueOf(obj), result, nil)

	return result
}

// ExtractGroupsOrdered is like ExtractGroups, but preserves the struct
// declaration order (embedded fields first).
func ExtractGroupsOrdered(obj any) []Group {
	result := make(map[string]S)
	order := []string{}

	// Start the recursive extraction
	extract(reflect.ValueOf(obj), result, &order)

	groups := make([]Group, 0, len(order))
	for _, name := range order {
		groups = append(groups, Group{
			Name:   name,
			States: result[name],
		})
	}

	return groups
}

func extract(v reflect.Value, result map[string]S, order *[]string) {
	// 1. Dereference pointers and interfaces to get to the underlying value
	for v.Kind() == reflect.Pointer || v.Kind() == reflect.Interface {
		if v.IsNil() {
			return // Skip nil pointers entirely to avoid panics
		}
		v = v.Elem()
	}

	// 2. We only care about traversing structs
	if v.Kind() != reflect.Struct {
		return
	}

	t := v.Type()

	// 3. Iterate through all fields of the struct
	for i := 0; i < v.NumField(); i++ {
		fieldVal := v.Field(i)
		fieldType := t.Field(i)

		// Skip unexported fields (lowercase names) as they cannot be accessed
		if !fieldVal.CanInterface() {
			continue
		}

		// Dereference field if it's a pointer to check its underlying type
		valToInspect := fieldVal
		for valToInspect.Kind() == reflect.Pointer ||
			valToInspect.Kind() == reflect.Interface {
			if valToInspect.IsNil() {
				break
			}
			valToInspect = valToInspect.Elem()
		}

		if !valToInspect.IsValid() {
			continue
		}

		// 4. If the field is a struct itself, recurse into it
		if valToInspect.Kind() == reflect.Struct {
			extract(valToInspect, result, order)
			continue
		}

		// 5. If it's not a struct, check if it is exactly a []string
		if slice, ok := valToInspect.Interface().(S); ok {
			if _, exists := result[fieldType.Name]; !exists && order != nil {
				*order = append(*order, fieldType.Name)
			}
			result[fieldType.Name] = slice
		}
	}
}

// ///// ///// /////

// ///// HANDLERS

// ///// ///// /////

func WriteHandlers(schema string) error {
	path := strings.Split(os.Getenv("GOPACKAGE"), "/")
	name := path[len(path)-1] + ".gen.go"
	return os.WriteFile(name, []byte(schema), 0o644)
}

type Handlers struct {
	States   S
	Handlers any
	// Mutations optionally contains state mutations extracted from the handler
	// source.
	Mutations *StateMutations
}

type Args struct {
	// Id     string
	// IdRpc  string
	// Val    any
	// ValRpc any
}

func GenHandlers(pkg string, _ *Args, handlers ...Handlers) string {
	// header

	if pkg == "" {
		pkg = os.Getenv("GOPACKAGE")
	}

	f := jen.NewFile(pkg)
	f.HeaderComment("Code generated by am-gen; DO NOT EDIT.")

	amPath := "github.com/pancsta/asyncmachine-go/pkg/machine"
	f.ImportAlias(amPath, "am")

	// handlers

	for _, h := range handlers {

		states := h.States

		v := reflect.ValueOf(h.Handlers)
		if v.Kind() != reflect.Pointer || v.Elem().Kind() != reflect.Struct {
			panic("GenHandlers expects a pointer to a struct")
		}

		name := reflect.TypeOf(h.Handlers).Elem().Name()
		negs := jen.Dict{}
		finals := jen.Dict{}
		methods, err := amhelp.ListHandlers(h.Handlers, states)
		if err != nil {
			panic(err)
		}

		for _, name := range methods {
			isFinal := strings.HasSuffix(name, am.SuffixState) ||
				strings.HasSuffix(name, am.SuffixEnd)
			if isFinal {
				finals[jen.Lit(name)] = jen.Id("h").Dot(name)
			} else {
				negs[jen.Lit(name)] = jen.Id("h").Dot(name)
			}
		}

		// func MachineHandlersNegotiations(h *MachineHandlers)
		// map[string]am.HandlerNegotiation { ... }
		f.Func().Id(name+"Negotiations").
			Params(jen.Id("h").Op("*").Id(name)).
			Map(jen.String()).Qual(amPath, "HandlerNegotiation").
			Block(
				jen.Return(
					jen.Map(jen.String()).Qual(amPath, "HandlerNegotiation").Values(negs),
				),
			)

		f.Line()

		// func MachineHandlersFinals(h *MachineHandlers)
		// map[string]am.HandlerFinal { ... }
		f.Func().Id(name+"Finals").
			Params(jen.Id("h").Op("*").Id(name)).
			Map(jen.String()).Qual(amPath, "HandlerFinal").
			Block(
				jen.Return(
					jen.Map(jen.String()).Qual(amPath, "HandlerFinal").Values(finals),
				),
			)

		if h.Mutations != nil {
			f.Line()

			// func MachineHandlersMutations(h *MachineHandlers) *am.StateMutations
			f.Func().Id(name+"Mutations").
				Params(jen.Id("h").Op("*").Id(name)).
				Op("*").Qual(amPath, "StateMutations").
				Block(
					jen.Return(
						jen.Op("&").Qual(amPath, "StateMutations").Values(
							jen.Dict{
								jen.Id("Add"):    mutationsMapCode(amPath, h.Mutations.Add),
								jen.Id("Remove"): mutationsMapCode(amPath, h.Mutations.Remove),
							},
						),
					),
				)
			f.Line()
		}
	}

	// Output the generated code
	return fmt.Sprintf("%#v", f)
}

// mutationsMapCode renders a map[string]am.S literal with sorted keys.
func mutationsMapCode(amPath string, mutations map[string]am.S) jen.Code {
	dict := jen.Dict{}
	sources := make([]string, 0, len(mutations))
	for source := range mutations {
		sources = append(sources, source)
	}
	sort.Strings(sources)

	for _, source := range sources {
		targets := make([]jen.Code, 0, len(mutations[source]))
		for _, target := range mutations[source] {
			targets = append(targets, jen.Lit(target))
		}
		dict[jen.Lit(source)] = jen.Values(targets...)
	}

	return jen.Map(jen.String()).Qual(amPath, "S").Values(dict)
}

// ///// ///// /////

// ///// UTILS

// ///// ///// /////

// ExportedFields returns a slice of exported field names for a given struct.
func ExportedFields(obj interface{}) []string {
	var fieldNames []string

	// 1. Get the type of the interface
	t := reflect.TypeOf(obj)

	// 2. If it's a pointer, dereference it to get the underlying type
	if t.Kind() == reflect.Pointer {
		t = t.Elem()
	}

	// 3. Make sure we are actually dealing with a struct
	if t.Kind() != reflect.Struct {
		return fieldNames // Return empty slice if not a struct
	}

	// 4. Iterate over all fields in the struct type
	for i := 0; i < t.NumField(); i++ {
		field := t.Field(i)

		// 5. Skip unexported fields (lowercase) because a generated
		// mapper usually can't (and shouldn't) access them.
		if !field.IsExported() {
			continue
		}

		fieldNames = append(fieldNames, field.Name)
	}

	return fieldNames
}

func ToSuffix(s string) string {
	var builder strings.Builder

	for _, r := range s {
		if unicode.IsUpper(r) {
			builder.WriteRune(r) // Keep it uppercase
		}
	}

	return builder.String()
}

var camelCaseRe = regexp.MustCompile(`([a-z0-9])([A-Z])`)

func spaceCase(s string) string {
	// Insert a space between lowercase/number and uppercase letters
	spaced := camelCaseRe.ReplaceAllString(s, "$1 $2")

	// Convert the entire result to lowercase
	return strings.ToLower(spaced)
}
