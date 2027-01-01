package history

import (
	"context"
	"slices"
	"strconv"
	"strings"

	amhelp "github.com/pancsta/asyncmachine-go/pkg/helpers"
	am "github.com/pancsta/asyncmachine-go/pkg/machine"
)

// WasStateChain returns true if the states in chain were activated in order in
// the history. Each chain element is a single transition step; states activated
// at the same time can be encoded as one step with [am.ActiveNow], eg
// "Step2_SameTime". See [OptsStateChain] for tail and per-step timeout options;
// timeout expressions are evaluated against tick differences between matched
// steps i-1 and i.
func (m *BaseMemory) WasStateChain(
	ctx context.Context, chain am.S, opts *OptsStateChain,
) bool {
	if m == nil || len(chain) == 0 {
		return false
	}
	mem := m.memImpl
	if mem == nil {
		return false
	}
	if opts == nil {
		opts = &OptsStateChain{}
	}
	if ctx == nil {
		ctx = mem.Context()
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := mem.Sync(ctx); err != nil {
		return false
	}
	mach := mem.Machine()
	if mach == nil {
		return false
	}

	names := mach.StateNames()
	steps := make([]am.S, len(chain))
	var states am.S
	for i, step := range chain {
		if step == "" {
			return false
		}
		// exact match first for state names containing "_"
		if slices.Contains(names, step) {
			steps[i] = am.S{step}
		} else {
			steps[i] = strings.Split(step, "_")
		}
		for _, state := range steps[i] {
			if !slices.Contains(names, state) || !mem.IsTracked1(state) {
				return false
			}
		}
		states = states.Add(steps[i])
	}

	timeouts, ok := parseStepTimeouts(opts.StepTimeouts, len(steps))
	if !ok {
		return false
	}

	records, err := mem.FindLatest(ctx, false, 0, Query{})
	if err != nil {
		return false
	}
	active := make(map[string]bool, len(states))
	stepIdx := 0
	var prevRec *MemoryRecord
	// records are ordered newest to oldest
	for i := len(records) - 1; i >= 0 && stepIdx < len(steps); i-- {
		rec := records[i]
		if rec == nil || rec.Time == nil {
			continue
		}
		activated := make(map[string]bool, len(states))
		for _, state := range states {
			idx := mem.Index1(state)
			isActive := idx >= 0 && idx < len(rec.Time.MTimeTracked) &&
				am.IsActiveTick(rec.Time.MTimeTracked[idx])
			if isActive && !active[state] {
				activated[state] = true
			}
			active[state] = isActive
		}
		// all states of a step must be activated in the same transition
		matched := true
		for _, state := range steps[stepIdx] {
			if !activated[state] {
				matched = false
				break
			}
		}
		if matched && opts.MTimeSumMin > 0 &&
			rec.Time.MTimeSum < opts.MTimeSumMin {

			matched = false
		}
		if matched && opts.MTimeSumMax > 0 &&
			rec.Time.MTimeSum > opts.MTimeSumMax {

			matched = false
		}
		if !matched {
			continue
		}
		// per-step timeout is evaluated against the tick diff clock
		if len(timeouts) > 0 && timeouts[stepIdx] != "" {
			if prevRec == nil || prevRec.Time == nil {
				return false
			}
			clock := make(am.Clock)
			for ti, state := range mem.Config().TrackedStates {
				if ti >= len(rec.Time.MTimeTracked) ||
					ti >= len(prevRec.Time.MTimeTracked) {

					return false
				}
				cur := rec.Time.MTimeTracked[ti]
				prev := prevRec.Time.MTimeTracked[ti]
				if cur > prev {
					clock[state] = cur - prev
				}
			}
			ok, err := amhelp.EvalDynQuery(timeouts[stepIdx], clock)
			if err != nil || !ok {
				return false
			}
		}
		prevRec = rec
		stepIdx++
	}
	if stepIdx < len(steps) {
		return false
	}

	return !opts.TailIsActiveNow || mach.Is(steps[len(steps)-1])
}

// parseStepTimeouts parses "nil", "N * nil", and parenthesized CQL2 step
// expressions into per-step expressions (empty string = skip).
func parseStepTimeouts(s string, steps int) ([]string, bool) {
	s = strings.TrimSpace(s)
	if s == "" {
		return nil, true
	}

	var ret []string
	for i := 0; i < len(s); {
		for i < len(s) && isSpace(s[i]) {
			i++
		}
		if i >= len(s) {
			break
		}

		// parenthesized CQL2 expression
		if s[i] == '(' {
			start := i
			depth := 0
			inStr := false
			for i < len(s) {
				c := s[i]
				if inStr {
					if c == '\'' {
						if i+1 < len(s) && s[i+1] == '\'' {
							i += 2
							continue
						}
						inStr = false
					}
					i++
					continue
				}
				switch c {
				case '\'':
					inStr = true
				case '(':
					depth++
				case ')':
					depth--
					if depth == 0 {
						i++
						goto doneExpr
					}
				}
				i++
			}
		doneExpr:
			if depth != 0 || i <= start+1 || s[i-1] != ')' {
				return nil, false
			}
			expr := strings.TrimSpace(s[start+1 : i-1])
			if expr == "" {
				return nil, false
			}
			if err := amhelp.ValidateDynQuery(expr); err != nil {
				return nil, false
			}
			ret = append(ret, expr)
			continue
		}

		// nil or N * nil
		if strings.HasPrefix(s[i:], "nil") && isBoundary(s, i+3) {
			ret = append(ret, "")
			i += 3
			continue
		}
		j := i
		for j < len(s) && s[j] >= '0' && s[j] <= '9' {
			j++
		}
		if j == i {
			return nil, false
		}
		n, err := strconv.Atoi(s[i:j])
		if err != nil || n <= 0 {
			return nil, false
		}
		i = j
		for i < len(s) && isSpace(s[i]) {
			i++
		}
		if i >= len(s) || s[i] != '*' {
			return nil, false
		}
		i++
		for i < len(s) && isSpace(s[i]) {
			i++
		}
		if !strings.HasPrefix(s[i:], "nil") || !isBoundary(s, i+3) {
			return nil, false
		}
		i += 3
		for range n {
			ret = append(ret, "")
		}
	}

	if len(ret) != steps || ret[0] != "" {
		return nil, false
	}
	return ret, true
}

func isSpace(c byte) bool {
	return c == ' ' || c == '\t' || c == '\n' || c == '\r'
}

func isBoundary(s string, i int) bool {
	return i >= len(s) || isSpace(s[i])
}
