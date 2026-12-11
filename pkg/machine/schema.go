package machine

import (
	"errors"
	"maps"
	"runtime"
	"slices"
	"strings"
)

// ///// ///// /////

// ///// STATES

// ///// ///// /////

// StatesBaseNested is the base class for nested schema states definitions.
// Unlike [StatesBase], it has no [StatesBase.Exception] field, because
// Exception is a global state which should only be defined once per machine.
type StatesBaseNested struct {
	// TODO rename to SchemaStates

	// TODO Prefix, support prefixing index and struct field vals

	names       S
	groups      map[string][]int
	groupsOrder []string
	// prefix for nesting
	prefix string
}

var _ States = &StatesBaseNested{}

// StatesBase is the base class for schema states definition, providing compiler
// safety and holding order of state names, as well as groups.
type StatesBase struct {
	StatesBaseNested

	// Exception is the only built-in state and mean a global error. All errors
	// have to [State.Require] the Exception state. If [Machine.PanicToErr] is
	// true, Exception will receive it.
	Exception string
}

var _ States = &StatesBase{}

// Prefix returns the nesting prefix for this state definition.
func (b *StatesBaseNested) Prefix() string {
	return b.prefix
}

func (b *StatesBaseNested) Names() S {
	return b.names
}

func (b *StatesBaseNested) StateGroups() (map[string][]int, []string) {
	return b.groups, b.groupsOrder
}

func (b *StatesBaseNested) SetNames(names S) {
	b.names = slicesUniq(names)
}

func (b *StatesBaseNested) SetStateGroups(
	groups map[string][]int, order []string,
) {
	b.groups = groups
	b.groupsOrder = order
}

func (b *StatesBaseNested) setPrefix(prefix string) {
	b.prefix = prefix
}

// Nest prefixes schema's states with this schema's prefix, sets this schema's
// state names, and returns the nested schema.
func (b *StatesBaseNested) Nest(schema Schema, states S) Schema {
	ret, names := nestSchema(schema, b.Prefix(), states)
	b.SetNames(names)

	return ret
}

// States is the vase interface for schema states. TODO refac to SchemaStatesApi
type States interface {
	// Names returns the state names of the state machine.
	Names() S
	Prefix() string
	// Nest prefixes schema's states with this schema's prefix, sets this
	// schema's state names, and returns the nested schema.
	Nest(schema Schema, states S) Schema
	StateGroups() (map[string][]int, []string)
	SetNames(S)
	SetStateGroups(map[string][]int, []string)
}

// ///// ///// /////

// ///// SCHEMA

// ///// ///// /////

// Schema is a map of state names to state definitions.
type Schema map[string]State

// Merge merges multiple state structs into one, overriding the previous
// state definitions. No relation-level merging takes place.
func (s Schema) Merge(schemas ...Schema) Schema {
	// TODO mark all-but-last states as Inherited?
	// TODO example
	// TODO test
	// defaults
	l := len(schemas)
	switch l {
	case 0:
		return s
	}

	ret := s.Clone()
	for i := 0; i < l; i++ {
		maps.Copy(ret, schemas[i])
	}

	// rm noname states
	delete(ret, "")

	return ret.Clone()
}

// Prefix will prefix all state names with [prefix]. skipPrefixed will skip
// overlaps eg "FooFooName" will remain "FooName".
func (s Schema) Prefix(
	prefix string, skipPrefixed bool, optAllowlist, optSkiplist S,
) Schema {
	ret := Schema{}
	for name, s := range s {
		s = s.Clone()

		if len(optAllowlist) > 0 && !slices.Contains(optAllowlist, name) {
			continue
		} else if len(optSkiplist) > 0 && slices.Contains(optSkiplist, name) {
			continue
		}

		for i, r := range s.After {
			newName := r
			if !skipPrefixed || !strings.HasPrefix(name, prefix) {
				newName = prefix + r
			}
			s.After[i] = newName
		}
		for i, r := range s.Add {
			newName := r
			if !skipPrefixed || !strings.HasPrefix(name, prefix) {
				newName = prefix + r
			}
			s.Add[i] = newName
		}
		for i, r := range s.Remove {
			newName := r
			if !skipPrefixed || !strings.HasPrefix(name, prefix) {
				newName = prefix + r
			}
			s.Remove[i] = newName
		}
		for i, r := range s.Require {
			newName := r
			if !skipPrefixed || !strings.HasPrefix(name, prefix) {
				newName = prefix + r
			}
			s.Require[i] = newName
		}

		newName := name
		if !skipPrefixed || !strings.HasPrefix(name, prefix) {
			newName = prefix + name
		}

		// build
		ret[newName] = s
	}

	return ret
}

// Clone deep clones the states struct and returns a copy.
func (s Schema) Clone() Schema {
	ret := make(Schema)

	for name, state := range s {
		ret[name] = state.Clone()
	}

	return ret
}

// Parse sanitizes the schema and returns potential errors.
func (s Schema) Parse() (Schema, error) {
	// TODO capitalize states
	// TODO ErrFoo must require Exception

	parsed := s.Clone()
	states := slices.Collect(maps.Keys(s))
	var errs error
	for name, state := range s {

		// avoid self removal
		if slices.Contains(state.Remove, name) {
			state.Remove = slicesWithout(state.Remove, name)
		}

		// don't Remove if in Add
		for _, add := range state.Add {
			if slices.Contains(state.Remove, add) {
				state.Remove = slicesWithout(state.Remove, add)

				// check if exists
			} else if !slices.Contains(states, add) {
				state.Add = slicesWithout(state.Add, add)
			}
		}

		// avoid being after itself
		if slices.Contains(state.After, name) {
			state.After = slicesWithout(state.After, name)
		}

		// detect require-remove conflicts
		for _, required := range state.Require {
			if slices.Contains(state.Remove, required) {
				errs = errors.Join(errs, errorf(
					"%w: require-remove conflict for %s to %s",
					ErrSchema, name, required,
				))
			}
		}

		// remove references to non-existing states
		for _, n := range state.Remove {
			if !slices.Contains(states, n) {
				state.Remove = slicesWithout(state.Remove, n)
			}
		}
		for _, n := range state.After {
			if !slices.Contains(states, n) {
				state.After = slicesWithout(state.After, n)
			}
		}
		for _, n := range state.Remove {
			if !slices.Contains(states, n) {
				state.Remove = slicesWithout(state.Remove, n)
			}
		}

		parsed[name] = state
	}

	return parsed, errs
}

// FilterByTag returns a subset schema with states having the given tag.
func (s Schema) FilterByTag(tag string) Schema {
	ret := Schema{}
	for name, state := range s {
		if slices.Contains(state.Tags, tag) {
			ret[name] = state
		}
	}

	return ret
}

// FilterByTagKey returns a subset schema with states having a value tag
// prefixed with [key].
func (s Schema) FilterByTagKey(key string) Schema {
	ret := Schema{}
	for name, state := range s {
		for _, t := range state.Tags {
			if strings.HasPrefix(t, key+":") {
				ret[name] = state
				break
			}
		}
	}

	return ret
}

// Names is a random-order list of defined state names.
func (s Schema) Names() S {
	return slices.Collect(maps.Keys(s))
}

func (s Schema) AdjacentStates(state string) S {
	if _, ok := s[state]; !ok {
		return nil
	}
	data := s[state]

	return slices.Concat(data.Add, data.After, data.Require, data.Remove)
}

// Nest prefixes schema's states with prefix and returns the nested schema.
// Use [States.Nest] to also set the state names on the schema definition.
// Deprecated, use [States.Nest] instead.
func (s Schema) Nest(prefix string, states S) Schema {
	ret, _ := nestSchema(s, prefix, states)

	return ret
}

func nestSchema(s Schema, prefix string, states S) (Schema, S) {
	ret := Schema{}
	names := make(S, len(states))

	for i, state := range states {
		st := s[state]
		st.Require = prefixRels(prefix, states, st.Require)
		st.Add = prefixRels(prefix, states, st.Add)
		st.Remove = prefixRels(prefix, states, st.Remove)
		st.After = prefixRels(prefix, states, st.After)
		ret[prefix+state] = st
		names[i] = prefix + state
	}

	return ret, names
}

// Get a map index with a default ret value.
func (s Schema) Get(state string) State {
	ret, ok := s[state]
	if !ok {
		return State{}
	}
	return ret
}

func (s Schema) Implements(required Schema) bool {
	return s.Names().HasN(required.Names())
}

func (s Schema) HasStates(states S) bool {
	return s.Names().HasN(states)
}

func prefixRels(prefix string, states, rels S) S {
	if rels == nil {
		return nil
	}
	res := make(S, len(rels))
	for i, rel := range rels {
		// prefix only the states from this schema
		if !slices.Contains(states, rel) {
			res[i] = rel
			continue
		}

		res[i] = prefix + rel
	}

	return res
}

// ----- old

// SchemaMerge is deprecated, use [Schema.Merge].
func SchemaMerge(schemas ...Schema) Schema {
	l := len(schemas)
	switch l {
	case 0:
		return Schema{}
	case 1:
		return schemas[0]
	}

	ret := make(Schema)
	for i := 0; i < l; i++ {
		// TODO clone?
		maps.Copy(ret, schemas[i])
	}

	return ret.Clone()
}

// StatesByTag is deprecated, use
//
//	Schema.FilterByTag("").Names()
func StatesByTag(schema Schema, tag string) S {
	ret := S{}
	for name, s := range schema {
		for _, t := range s.Tags {
			if t == tag || strings.HasPrefix(t, tag+":") {
				ret = append(ret, name)
				break
			}
		}
	}

	return ret
}

// ///// ///// /////

// ///// ARGS

// ///// ///// /////

const APrefix = "_am"

// ArgsApi is the base interface for typed arguments.
type ArgsApi interface {
	// ArgsPrefix returns the argument prefix inside the [A] map. Should be
	// provided by the implementation.
	ArgsPrefix() string
	// ArgsState represents the state this argument struct belongs to.
	// Defaults to [StateAny].
	ArgsState() string

	// TODO enable in v0.20
	// ArgsPrefixNested returns both args prefix and the optional nesting prefix.
	// ArgsPrefixNested() string
	// TODO deep clone interface, optional
	// ArgsClone() G
}

// ArgsBase is the base implementation of [ArgsApi] interface.
type ArgsBase struct {
	ArgsApi
	// TODO enable in v0.20
	// prefixNested string
}

// TODO enable in v0.20
// func (a ArgsBase) Nest(nested string) ArgsBase {
// 	a.prefixNested = nested
// 	return a
// }

// TODO enable in v0.20
// func (a ArgsBase) PrefixNested() string {
// 	return a.ArgsState() + a.prefixNested
// }

// ArgsPrefix is a fallback to a stack trace hash of the implementation
// symbol. Each pkg should overwrite this method.
func (a ArgsBase) ArgsPrefix() string {
	buf := make([]byte, 4024)
	n := runtime.Stack(buf, false)
	stack := string(buf[:n])
	lines := strings.Split(stack, "\n")
	if len(lines) < 4 {
		// tinygo's runtime.Stack is a no-op, use a stable fallback
		return Hash("tinygo", 10)
	}
	hash := Hash(lines[3], 10)

	return hash
}

// ArgsState is the default Any state.
func (a ArgsBase) ArgsState() string {
	return StateAny
}

// Clone for deep cloning.
func (a ArgsBase) Clone() ArgsApi {
	// shallow clone
	return a
}

// pkg args

// Args for this pkg. Do not reuse.
type Args struct {
	ArgsBase
}

func (Args) ArgsPrefix() string {
	return APrefix
}

// -----

// ExceptionArgsPanic is an optional argument ["panic"] for the StateException
// state which describes a panic within a Transition handler.
type ExceptionArgsPanic struct {
	CalledStates S
	StatesBefore S
	Transition   *Transition
	LastStep     *Step
	StackTrace   string
}

type AException struct {
	Args
	Err      error `log:"err"`
	ErrTrace string
	Panic    *ExceptionArgsPanic

	// TODO handle
	Fn string `log:"fn"`

	// deadline

	TargetStates S
	CalledStates S
	TimeBefore   Time
	TimeAfter    Time
	Event        *Event
}

func (AException) ArgsState() string {
	return StateException
}

// ACheck with a CheckDone chan which gets closed by the machine once it's
// processed. Can cause chan leaks when misused. Only for Can* checks.
type ACheck struct {
	Args
	// TODO close these on dispose and deadline
	// TODO optimize: poll atomics instead of alloc chans (bench first)
	CheckDone chan struct{}
	// Was the mutation canceled?
	Canceled bool
}

// -----

// PassMerge merged one or more [A] into [A]. Technically a `map[string]any`
// merge.
func PassMerge(args ...A) A {
	ret := A{}
	for _, set := range args {
		for k, v := range set {
			ret[k] = v
		}
	}

	return ret
}

// Pass accepts pointers of [ArgsBase] to pass to the machine as [A].
func Pass(args ...ArgsApi) A {
	ret := A{}
	for _, a := range args {
		ret[ArgIndex(a)] = a
	}

	return ret
}

// ParseArgs is [ParseArgsCheck] but without the check.
func ParseArgs[G ArgsApi](args A) *G {
	v, _ := ParseArgsCheck[G](args)
	return v
}

// ParseArgsCheck parses [A] into typed arguments described by the
// passed generic
// type. Returns
func ParseArgsCheck[G ArgsApi](args A) (*G, bool) {
	var ret G
	idx := ArgIndex(ret)
	v, ok := args[idx].(*G)
	if !ok {
		// RPC support
		v2, ok := args[idx].(G)
		if !ok {
			// fallback
			return &ret, false
		}
		v = &v2
	}

	return v, true
}

// ArgIndex return an index of [arg] inside [A].
func ArgIndex(arg ArgsApi) string {
	// TODO arg.ArgsPrefixNested()
	ns := arg.ArgsPrefix()
	state := arg.ArgsState()
	return ns + "__" + state
}

// TODO
// func (e *Event) ArgsState(state string, def any) any {
// }
