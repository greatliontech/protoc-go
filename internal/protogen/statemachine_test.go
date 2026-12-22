package protogen_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/greatliontech/protoc-go/internal/protogen"
	"pgregory.net/rapid"
)

func TestActionRecorderNilSafetyAndPanicOnEmptyMap(t *testing.T) {
	t.Parallel()

	var nilRec *protogen.ActionRecorder
	nilRec.Annotate("ignored")
	nilRec.Annotatef("ignored %d", 1)
	if nilRec.Len() != 0 || nilRec.Steps() != nil || nilRec.ActionNames() != nil {
		t.Fatalf("nil ActionRecorder returned non-empty state")
	}
	if got := nilRec.FormatTrace(); got != "(empty trace)" {
		t.Fatalf("nil ActionRecorder.FormatTrace() = %q", got)
	}

	var emptyRec protogen.ActionRecorder
	// Annotate outside an active RepeatActions callback is a safe no-op.
	emptyRec.Annotate("outside")
	emptyRec.Annotatef("outside %d", 2)
	if emptyRec.FormatTrace() != "(empty trace)" {
		t.Fatalf("empty ActionRecorder.FormatTrace() = %q", emptyRec.FormatTrace())
	}

	panicked := false
	func() {
		defer func() {
			if recover() != nil {
				panicked = true
			}
		}()
		protogen.RepeatActions(nil, nil, map[string]func(*rapid.T){"": func(*rapid.T) {}})
	}()
	if !panicked {
		t.Fatalf("expected RepeatActions with zero named actions to panic")
	}
}

func TestRepeatActionsSkipsInvariantsAndAnnotations(t *testing.T) {
	t.Parallel()

	rapid.Check(t, func(rt *rapid.T) {
		var items []int
		checkCalls := 0
		rec := new(protogen.ActionRecorder)

		protogen.RepeatActionsWithRecorder(rt, rec, func(checkT *rapid.T) {
			checkCalls++
			for i, v := range items {
				if v < 0 {
					checkT.Fatalf("negative item at %d: %d\n%s", i, v, rec.FormatTrace())
				}
			}
		}, map[string]func(*rapid.T){
			"push": func(stepT *rapid.T) {
				v := rapid.IntRange(0, 20).Draw(stepT, "val")
				rec.Annotatef("v=%d", v)
				items = append(items, v)
			},
			"pop": func(stepT *rapid.T) {
				if len(items) == 0 {
					stepT.SkipNow()
				}
				rec.Annotate("ok")
				items = items[:len(items)-1]
			},
		})

		if checkCalls != rec.Len()+1 {
			rt.Fatalf("checkCalls = %d, want rec.Len()+1 = %d", checkCalls, rec.Len()+1)
		}
		steps := rec.Steps()
		names := rec.ActionNames()
		if len(steps) != len(names) {
			rt.Fatalf("Steps len %d != ActionNames len %d", len(steps), len(names))
		}
		for i, st := range steps {
			if st.Index != i || st.Action != names[i] || st.Detail == "" {
				rt.Fatalf("unexpected step %d: %+v", i, st)
			}
		}
		if rec.Len() > 0 && !strings.Contains(rec.FormatTrace(), "0: ") {
			rt.Fatalf("unexpected FormatTrace output:\n%s", rec.FormatTrace())
		}
	})
}

func TestRepeatActionsShrinksToMinimalFailingTransitionSequence(t *testing.T) {
	t.Chdir(t.TempDir())

	var shrunkNames []string
	var shrunkTrace string
	capTB := &shrinkCaptureTB{name: "TestStateMachineShrink"}

	rapid.Check(capTB, func(rt *rapid.T) {
		armed := false
		rec := new(protogen.ActionRecorder)
		defer func() {
			shrunkNames = rec.ActionNames()
			shrunkTrace = rec.FormatTrace()
		}()

		protogen.RepeatActionsWithRecorder(rt, rec, nil, map[string]func(*rapid.T){
			"noop": func(*rapid.T) {},
			"noise": func(stepT *rapid.T) {
				_ = rapid.IntRange(0, 100).Draw(stepT, "noise")
			},
			"arm": func(*rapid.T) {
				armed = true
			},
			"disarm": func(*rapid.T) {
				armed = false
			},
			"fire": func(stepT *rapid.T) {
				if !armed {
					stepT.SkipNow()
				}
				rec.Annotate("boom")
				stepT.Fatalf("fired while armed")
			},
		})
	})

	if !capTB.Failed() {
		t.Fatalf("expected deliberate state-machine failure")
	}
	want := []string{"arm", "fire"}
	if !slices.Equal(shrunkNames, want) {
		t.Fatalf("RepeatActions shrunk to %v, want minimal %v\ntrace:\n%s", shrunkNames, want, shrunkTrace)
	}
	if !strings.Contains(shrunkTrace, "1: fire(boom)") {
		t.Fatalf("failing step annotation missing from FormatTrace:\n%s", shrunkTrace)
	}
}
