package protogen_test

import (
	"math"
	"slices"
	"strings"
	"testing"

	"github.com/greatliontech/protoc-go/internal/protogen"
	"pgregory.net/rapid"
)

func TestScaleFracBoundariesAndMonotonicity(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		frac uint16
		n    int
		want int
	}{
		{0, -17, 0},
		{math.MaxUint16, -1, 0},
		{0, 0, 0},
		{math.MaxUint16, 0, 0},
		{0, 1, 0},
		{32768, 1, 0},
		{math.MaxUint16, 1, 0},
		{0, 2, 0},
		{32767, 2, 0},
		{32768, 2, 1},
		{math.MaxUint16, 2, 1},
		{0, 100, 0},
		{math.MaxUint16, 100, 99},
		{math.MaxUint16, 65536, 65535},
	} {
		if got := protogen.ScaleFrac(tc.frac, tc.n); got != tc.want {
			t.Fatalf("ScaleFrac(%d, %d) = %d, want %d", tc.frac, tc.n, got, tc.want)
		}
	}

	rapid.Check(t, func(rt *rapid.T) {
		f1 := rapid.Uint16().Draw(rt, "f1")
		f2 := rapid.Uint16().Draw(rt, "f2")
		if f1 > f2 {
			f1, f2 = f2, f1
		}
		n1 := rapid.IntRange(-8, 1<<20).Draw(rt, "n1")
		n2 := rapid.IntRange(-8, 1<<20).Draw(rt, "n2")
		if n1 > n2 {
			n1, n2 = n2, n1
		}

		v11 := protogen.ScaleFrac(f1, n1)
		v21 := protogen.ScaleFrac(f2, n1)
		v12 := protogen.ScaleFrac(f1, n2)
		v22 := protogen.ScaleFrac(f2, n2)

		if n1 <= 1 {
			if v11 != 0 || v21 != 0 {
				rt.Fatalf("ScaleFrac(_, %d) = (%d, %d), want (0, 0)", n1, v11, v21)
			}
		} else {
			if v11 < 0 || v11 >= n1 || v21 < 0 || v21 >= n1 {
				rt.Fatalf("ScaleFrac out of [0, %d): (%d, %d)", n1, v11, v21)
			}
			if protogen.ScaleFrac(0, n1) != 0 {
				rt.Fatalf("ScaleFrac(0, %d) != 0", n1)
			}
			if n1 <= 65536 && protogen.ScaleFrac(math.MaxUint16, n1) != n1-1 {
				rt.Fatalf("ScaleFrac(MaxUint16, %d) != %d", n1, n1-1)
			}
		}

		if v11 > v21 {
			rt.Fatalf("non-monotonic in frac for n=%d: ScaleFrac(%d)=%d > ScaleFrac(%d)=%d", n1, f1, v11, f2, v21)
		}
		if v12 > v22 {
			rt.Fatalf("non-monotonic in frac for n=%d: ScaleFrac(%d)=%d > ScaleFrac(%d)=%d", n2, f1, v12, f2, v22)
		}
		if v11 > v12 {
			rt.Fatalf("non-monotonic in n for frac=%d: ScaleFrac(_, %d)=%d > ScaleFrac(_, %d)=%d", f1, n1, v11, n2, v12)
		}
		if v21 > v22 {
			rt.Fatalf("non-monotonic in n for frac=%d: ScaleFrac(_, %d)=%d > ScaleFrac(_, %d)=%d", f2, n1, v21, n2, v22)
		}
	})

	// Verify FracGen exercises high nibble, middle nibble, and low byte across
	// deterministic seeds and covers high-order buckets evenly.
	fracGen := protogen.FracGen()
	seenBuckets := make([]bool, 16)
	var orMask uint16
	for seed := 1; seed <= 64; seed++ {
		val := fracGen.Example(seed)
		orMask |= val
		seenBuckets[protogen.ScaleFrac(val, 16)] = true
	}
	covered := 0
	for _, ok := range seenBuckets {
		if ok {
			covered++
		}
	}
	if covered < 12 {
		t.Fatalf("FracGen deterministic seeds 1..64 covered only %d/16 buckets", covered)
	}
	if orMask&0xF000 == 0 || orMask&0x0F00 == 0 || orMask&0x00FF == 0 {
		t.Fatalf("FracGen deterministic seeds 1..64 left zero bit bands in mask 0x%04x", orMask)
	}
}

func TestFracGenShrinksToMinimalBucket(t *testing.T) {
	t.Chdir(t.TempDir())

	fracGen := protogen.FracGen()
	for _, tc := range []struct {
		name    string
		n       int
		minFail int
	}{
		{"TestFracGenShrinkPow2", 16, 5},
		{"TestFracGenShrinkPrime", 11, 7},
	} {
		var shrunkIdx int
		capTB := &shrinkCaptureTB{name: tc.name}
		rapid.Check(capTB, func(rt *rapid.T) {
			idx := protogen.ScaleFrac(fracGen.Draw(rt, "frac"), tc.n)
			if idx >= tc.minFail {
				shrunkIdx = idx
				rt.Fatalf("bucket >= %d", tc.minFail)
			}
		})
		if !capTB.Failed() {
			t.Fatalf("%s: expected FracGen to reach bucket >= %d", tc.name, tc.minFail)
		}
		if shrunkIdx != tc.minFail {
			t.Fatalf("%s: FracGen shrunk bucket = %d, want minimal %d", tc.name, shrunkIdx, tc.minFail)
		}
	}
}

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
