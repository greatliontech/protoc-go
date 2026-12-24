package protogen

import (
	"fmt"
	"strings"

	"pgregory.net/rapid"
)

// ScaleFrac maps a uint16 draw monotonically onto [0, n) (returning 0 when n <= 1)
// without modulo wrap-around when n shrinks.
func ScaleFrac(frac uint16, n int) int {
	if n <= 1 {
		return 0
	}
	return int((uint64(frac) * uint64(n)) >> 16)
}

// FracGen generates a shrink-monotonic uint16 fixed-point fraction over
// [0, 65535] for ScaleFrac. Composing nibble- and byte-width draws avoids
// rapid.Uint16()'s geometric bit-length bias (which places ~75% of 16-bit draws
// below 4096 and collapses ScaleFrac onto index 0) while shrinking cleanly to 0.
func FracGen() *rapid.Generator[uint16] {
	return rapid.Custom(func(rt *rapid.T) uint16 {
		hi := rapid.Uint16Range(0, 15).Draw(rt, "hi")
		mid := rapid.Uint16Range(0, 15).Draw(rt, "mid")
		lo := rapid.Uint16Range(0, 255).Draw(rt, "lo")
		return (hi << 12) | (mid << 8) | lo
	})
}

// ActionStep records one executed transition in a RepeatActions state-machine run.
type ActionStep struct {
	Index  int
	Action string
	Detail string
}

// ActionRecorder captures the ordered sequence of non-skipped state-machine
// actions executed during a single rapid property check.
type ActionRecorder struct {
	steps         []ActionStep
	pendingDetail string
	inAction      bool
}

// Annotate attaches human-readable detail (such as arguments drawn inside the
// action) to the currently executing RepeatActions step.
func (r *ActionRecorder) Annotate(detail string) {
	if r == nil || !r.inAction {
		return
	}
	r.pendingDetail = detail
}

// Annotatef formats and attaches human-readable detail to the currently
// executing RepeatActions step.
func (r *ActionRecorder) Annotatef(format string, args ...any) {
	if r == nil || !r.inAction {
		return
	}
	r.pendingDetail = fmt.Sprintf(format, args...)
}

// Len reports the number of committed action steps recorded so far.
func (r *ActionRecorder) Len() int {
	if r == nil {
		return 0
	}
	return len(r.steps)
}

// Steps returns a defensive copy of all committed action steps.
func (r *ActionRecorder) Steps() []ActionStep {
	if r == nil || len(r.steps) == 0 {
		return nil
	}
	out := make([]ActionStep, len(r.steps))
	copy(out, r.steps)
	return out
}

// ActionNames returns the ordered action names of all committed steps.
func (r *ActionRecorder) ActionNames() []string {
	if r == nil || len(r.steps) == 0 {
		return nil
	}
	out := make([]string, len(r.steps))
	for i, s := range r.steps {
		out[i] = s.Action
	}
	return out
}

// FormatTrace renders the recorded steps as a numbered multi-line trace for
// diagnostic failure messages.
func (r *ActionRecorder) FormatTrace() string {
	if r == nil || len(r.steps) == 0 {
		return "(empty trace)"
	}
	var b strings.Builder
	for i, s := range r.steps {
		if i > 0 {
			b.WriteByte('\n')
		}
		if s.Detail != "" {
			fmt.Fprintf(&b, "%d: %s(%s)", s.Index, s.Action, s.Detail)
		} else {
			fmt.Fprintf(&b, "%d: %s", s.Index, s.Action)
		}
	}
	return b.String()
}

// RepeatActions executes a stateful transition machine via rt.Repeat, running
// check (when non-nil) before the first transition and after every non-skipped
// transition while recording every non-skipped action in the returned
// ActionRecorder.
func RepeatActions(
	rt *rapid.T,
	check func(*rapid.T),
	actions map[string]func(*rapid.T),
) *ActionRecorder {
	return RepeatActionsWithRecorder(rt, new(ActionRecorder), check, actions)
}

// RepeatActionsWithRecorder executes a stateful transition machine via
// rt.Repeat using a caller-supplied ActionRecorder so actions can call
// rec.Annotate or rec.Annotatef while executing.
func RepeatActionsWithRecorder(
	rt *rapid.T,
	rec *ActionRecorder,
	check func(*rapid.T),
	actions map[string]func(*rapid.T),
) *ActionRecorder {
	if rec == nil {
		rec = new(ActionRecorder)
	}
	wrapped := make(map[string]func(*rapid.T), len(actions)+1)
	namedCount := 0
	for name, fn := range actions {
		if name == "" || fn == nil {
			continue
		}
		namedCount++
		actionName := name
		actionFn := fn
		wrapped[actionName] = func(stepT *rapid.T) {
			rec.inAction = true
			rec.pendingDetail = ""
			committed := false
			defer func() {
				detail := rec.pendingDetail
				rec.inAction = false
				rec.pendingDetail = ""
				if !committed && stepT.Failed() {
					rec.steps = append(rec.steps, ActionStep{
						Index:  len(rec.steps),
						Action: actionName,
						Detail: detail,
					})
				}
			}()
			actionFn(stepT)
			committed = true
			rec.steps = append(rec.steps, ActionStep{
				Index:  len(rec.steps),
				Action: actionName,
				Detail: rec.pendingDetail,
			})
		}
	}
	if namedCount == 0 {
		panic("protogen.RepeatActions: at least one named non-nil action is required")
	}
	if check != nil {
		wrapped[""] = check
	} else if existingCheck := actions[""]; existingCheck != nil {
		wrapped[""] = existingCheck
	}
	rt.Repeat(wrapped)
	return rec
}
