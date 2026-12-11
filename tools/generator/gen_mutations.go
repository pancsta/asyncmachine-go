package generator

import (
	"errors"
	"fmt"
	"go/ast"
	"go/constant"
	"go/token"
	"go/types"
	"slices"
	"sort"
	"strconv"

	"golang.org/x/tools/go/packages"

	am "github.com/pancsta/asyncmachine-go/pkg/machine"
)

// StateMutations contains the states directly added and removed by transition
// handlers, grouped by the handler's source state.
type StateMutations = am.StateMutations

// mutation describes a machine method which mutates states.
type mutation struct {
	add       bool
	exception bool
	// stateArg is the index of the state argument, -1 if there is none.
	stateArg int
}

var mutations = map[string]mutation{
	"Add":     {add: true, stateArg: 0},
	"Add1":    {add: true, stateArg: 0},
	"EvAdd":   {add: true, stateArg: 1},
	"EvAdd1":  {add: true, stateArg: 1},
	"Remove":  {add: false, stateArg: 0},
	"Remove1": {add: false, stateArg: 0},
	"EvRemove": {
		add: false, stateArg: 1,
	},
	"EvRemove1": {
		add: false, stateArg: 1,
	},

	// error mutations always add Exception
	"AddErr":        {add: true, exception: true, stateArg: -1},
	"EvAddErr":      {add: true, exception: true, stateArg: -1},
	"AddErrState":   {add: true, exception: true, stateArg: 0},
	"EvAddErrState": {add: true, exception: true, stateArg: 1},
}

// ExtractStateMutations parses the package in dir and returns all states which
// the transition handlers of typeName directly add or remove on their own
// machine. Only states from the passed state list are considered.
func ExtractStateMutations(
	dir, typeName string, states am.S,
) (*StateMutations, error) {
	cfg := &packages.Config{
		Mode: packages.NeedName | packages.NeedFiles |
			packages.NeedCompiledGoFiles | packages.NeedImports |
			packages.NeedTypes | packages.NeedTypesInfo | packages.NeedSyntax,
		Dir: dir,
	}
	pkgs, err := packages.Load(cfg, ".")
	if err != nil {
		return nil, fmt.Errorf("load %s: %w", dir, err)
	}
	if len(pkgs) == 0 {
		return nil, fmt.Errorf("load %s: no packages", dir)
	}

	var errs []error
	for _, pkg := range pkgs {
		for _, pkgErr := range pkg.Errors {
			errs = append(errs, pkgErr)
		}
	}
	if len(errs) > 0 {
		return nil, fmt.Errorf("load %s: %w", dir, errors.Join(errs...))
	}

	c := &mutationsCollector{
		info:   pkgs[0].TypesInfo,
		states: states,
		add:    make(map[string]map[string]struct{}),
		remove: make(map[string]map[string]struct{}),
	}

	for _, file := range pkgs[0].Syntax {
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Body == nil || recvTypeName(fn) != typeName {
				continue
			}

			source, _ := am.IsHandler(states, fn.Name.Name)
			if source == "" || !slices.Contains(states, source) {
				continue
			}

			c.collect(source, fn.Body)
		}
	}

	return &StateMutations{
		Add:    mutationsMap(c.add),
		Remove: mutationsMap(c.remove),
	}, nil
}

type mutationsCollector struct {
	info   *types.Info
	states am.S
	add    map[string]map[string]struct{}
	remove map[string]map[string]struct{}
}

func (c *mutationsCollector) collect(source string, body *ast.BlockStmt) {
	ast.Inspect(body, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		sel, ok := call.Fun.(*ast.SelectorExpr)
		if !ok {
			return true
		}

		mut, ok := mutations[sel.Sel.Name]
		if !ok || !isOwnMachine(c.info, sel.X) {
			return true
		}

		if mut.exception && slices.Contains(c.states, am.StateException) {
			c.addState(c.add, source, am.StateException)
		}
		if mut.stateArg < 0 || mut.stateArg >= len(call.Args) {
			return true
		}

		targets := exprStates(c.info, call.Args[mut.stateArg], c.states)
		if mut.add {
			for _, target := range targets {
				c.addState(c.add, source, target)
			}
		} else {
			for _, target := range targets {
				c.addState(c.remove, source, target)
			}
		}

		return true
	})
}

func (c *mutationsCollector) addState(
	mutations map[string]map[string]struct{}, source, target string,
) {
	if mutations[source] == nil {
		mutations[source] = make(map[string]struct{})
	}
	mutations[source][target] = struct{}{}
}

// recvTypeName returns the method receiver type name, without a pointer.
func recvTypeName(fn *ast.FuncDecl) string {
	if fn.Recv == nil || len(fn.Recv.List) != 1 {
		return ""
	}
	return typeName(fn.Recv.List[0].Type)
}

func typeName(expr ast.Expr) string {
	switch t := expr.(type) {
	case *ast.Ident:
		return t.Name
	case *ast.StarExpr:
		return typeName(t.X)
	case *ast.IndexExpr:
		return typeName(t.X)
	case *ast.IndexListExpr:
		return typeName(t.X)
	case *ast.ParenExpr:
		return typeName(t.X)
	default:
		return ""
	}
}

// isOwnMachine checks if expr refers to the handler's own machine: a .Mach
// field, a local alias of it, or Event.Machine(). Other machines reachable via
// fields (eg Consumer) are excluded, even though they have the same type.
func isOwnMachine(info *types.Info, expr ast.Expr) bool {
	switch e := expr.(type) {
	case *ast.SelectorExpr:
		if e.Sel.Name != "Mach" {
			return false
		}
	case *ast.CallExpr:
		sel, ok := e.Fun.(*ast.SelectorExpr)
		if !ok || sel.Sel.Name != "Machine" {
			return false
		}
	case *ast.Ident:
		// local alias, eg mach := c.Mach
	default:
		return false
	}

	return isMachineType(info.TypeOf(expr))
}

func isMachineType(typ types.Type) bool {
	if typ == nil {
		return false
	}
	if ptr, ok := typ.(*types.Pointer); ok {
		typ = ptr.Elem()
	}
	named, ok := typ.(*types.Named)
	if !ok {
		return false
	}
	obj := named.Obj()

	return obj.Name() == "Machine" && obj.Pkg() != nil &&
		obj.Pkg().Path() == pkgMachine
}

// exprStates returns all state names from an expression, limited to states.
func exprStates(info *types.Info, expr ast.Expr, states am.S) []string {
	var ret []string
	add := func(name string) {
		if slices.Contains(states, name) && !slices.Contains(ret, name) {
			ret = append(ret, name)
		}
	}

	switch e := expr.(type) {
	case *ast.SelectorExpr:
		add(e.Sel.Name)
	case *ast.Ident:
		if tv, ok := info.Types[e]; ok && tv.Value != nil &&
			tv.Value.Kind() == constant.String {
			add(constant.StringVal(tv.Value))
		} else {
			add(e.Name)
		}
	case *ast.BasicLit:
		if e.Kind == token.STRING {
			if name, err := strconv.Unquote(e.Value); err == nil {
				add(name)
			}
		}
	case *ast.CompositeLit:
		for _, elt := range e.Elts {
			for _, name := range exprStates(info, elt, states) {
				add(name)
			}
		}
	case *ast.ParenExpr:
		for _, name := range exprStates(info, e.X, states) {
			add(name)
		}
	}

	return ret
}

func mutationsMap(mutations map[string]map[string]struct{}) map[string]am.S {
	ret := make(map[string]am.S, len(mutations))
	for source, targets := range mutations {
		list := make(am.S, 0, len(targets))
		for target := range targets {
			list = append(list, target)
		}
		sort.Strings(list)
		ret[source] = list
	}
	return ret
}
