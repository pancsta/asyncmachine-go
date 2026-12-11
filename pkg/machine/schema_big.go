//go:build !tinygo

package machine

import (
	"reflect"
	"slices"
)

// NewStates inits the *StatesDef struct by assigning state names to string
// values and storing the name order.
func NewStates[G States](states G) G {
	// read and assign names of all the embedded structs
	names := S{}
	groups := map[string][]int{}
	v := reflect.ValueOf(&states).Elem()
	order := []string{}
	nestedGroups := []string{}
	parseStateNames(
		v, &names, "self", groups, &order, "", 0, &nestedGroups)

	// add the aggregate nested groups, but only if there are nested schemas
	if len(nestedGroups) > 0 {
		nested := []int{}
		for _, name := range nestedGroups {
			nested = append(nested, groups[name]...)
		}
		slices.Sort(nested)
		nested = slices.Compact(nested)
		groups["nested"] = nested

		selfNested := slices.Concat(groups["self"], nested)
		slices.Sort(selfNested)
		groups["self+nested"] = selfNested

		if idx := slices.Index(order, "self"); idx >= 0 {
			order = slices.Insert(order, idx+1, "nested", "self+nested")
		}
	}

	states.SetNames(names)
	states.SetStateGroups(groups, order)

	return states
}

// parseStateNames parses a states struct recursively. Level 0 is the root
// schema, level 1 is a top-level nested schema, and so on.
func parseStateNames(
	v reflect.Value, names *S, group string, groups map[string][]int,
	order *[]string, prefix string, level int, nestedGroups *[]string,
) {
	// self and root embedded groups, plus top-level nested schemas
	if group != "StatesBase" && (level == 0 || level == 1) {
		if addStateGroup(group, groups, order) && level == 1 {
			*nestedGroups = append(*nestedGroups, group)
		}
	}
	t := v.Type()
	for i := 0; i < t.NumField(); i++ {

		field := t.Field(i)
		value := v.Field(i)
		kind := field.Type.Kind()

		// nested struct (inherit states with a prefix)
		if !field.Anonymous && kind == reflect.Pointer &&
			field.Type.Elem().Kind() == reflect.Struct {

			if value.IsNil() {
				elem := reflect.New(field.Type.Elem())
				value.Set(elem)
			}

			nextPrefix := prefix + field.Name
			setStatesPrefix(value.Elem(), nextPrefix)

			nextGroup := group
			if level == 0 {
				nextGroup = nextPrefix
			}

			parseStateNames(
				value.Elem(), names, nextGroup, groups, order, nextPrefix,
				level+1, nestedGroups)

		} else if field.Anonymous && kind == reflect.Pointer &&
			// embedded struct (inherit states)
			field.Type.Elem().Kind() == reflect.Struct {

			if value.IsNil() {
				elem := reflect.New(field.Type.Elem())
				value.Set(elem)
			}

			nextGroup := group
			if field.Name == "StatesBase" || field.Name == "StatesBaseNested" {
				nextGroup = "StatesBase"
			} else if prefix == "" {
				nextGroup = field.Name
			}

			parseStateNames(value.Elem(), names, nextGroup, groups, order,
				prefix, level, nestedGroups)

		} else if value.CanSet() && kind == reflect.String {
			// nested Exception is global, don't create a prefixed state
			if group == "StatesBase" && prefix != "" {
				value.SetString(StateException)
				continue
			}

			// local state name
			stateName := prefix + field.Name
			value.SetString(stateName)
			if !slices.Contains(*names, stateName) {
				if group != "StatesBase" {
					groups[group] = append(groups[group], len(*names))
				}
				*names = append(*names, stateName)
			}
		}
	}
}

// setStatesPrefix sets the nesting prefix on a states definition's base.
func setStatesPrefix(v reflect.Value, prefix string) {
	base := v.FieldByName("StatesBase")
	if !base.IsValid() {
		base = v.FieldByName("StatesBaseNested")
	}
	if !base.IsValid() || base.Kind() != reflect.Pointer {
		return
	}
	if base.IsNil() {
		base.Set(reflect.New(base.Type().Elem()))
	}
	if setter, ok := base.Interface().(interface{ setPrefix(string) }); ok {
		setter.setPrefix(prefix)
	}
}

// addStateGroup adds a new group to the map and order, if not present.
func addStateGroup(name string, groups map[string][]int, order *[]string) bool {
	if _, ok := groups[name]; ok {
		return false
	}
	groups[name] = []int{}
	*order = append(*order, name)

	return true
}

// NewStateGroups inits a *GroupsDef struct with state lists and optionally
// inherits from parent *GroupsDefs instances.
func NewStateGroups[G any](groups G, mixins ...any) G {
	// init nil embeds
	v := reflect.ValueOf(&groups).Elem()
	initNilEmbeds(v)

	// assign values from parent mixins into the local instance
	for i := range mixins {
		copyFields(mixins[i], &groups)
	}

	return groups
}

func initNilEmbeds(v reflect.Value) {
	t := v.Type()
	for i := 0; i < t.NumField(); i++ {

		field := t.Field(i)
		value := v.Field(i)
		kind := field.Type.Kind()

		if field.Anonymous && kind == reflect.Pointer &&
			field.Type.Elem().Kind() == reflect.Struct {

			if value.IsNil() {
				elem := reflect.New(field.Type.Elem())
				value.Set(elem)
			}
			initNilEmbeds(value.Elem())
		}
	}
}

func copyFields(src, dst interface{}) {
	if src == nil {
		return
	}
	srcVal := reflect.ValueOf(src)
	dstVal := reflect.ValueOf(dst)

	if srcVal.Kind() == reflect.Pointer {
		srcVal = srcVal.Elem()
	}
	if dstVal.Kind() == reflect.Pointer {
		dstVal = dstVal.Elem()
	}

	for i := 0; i < srcVal.NumField(); i++ {
		name := srcVal.Type().Field(i).Name
		srcField := srcVal.Field(i)
		dstField := dstVal.FieldByName(name)

		if srcField.Kind() == reflect.Struct {
			copyFields(srcField.Addr().Interface(), dstField.Addr().Interface())
		} else {
			if dstField.CanSet() {
				dstField.Set(srcField)
			}
		}
	}
}
