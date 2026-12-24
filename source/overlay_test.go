package source

import (
	"bytes"
	"errors"
	"fmt"
	"maps"
	"slices"
	"testing"

	"github.com/greatliontech/protoc-go/internal/protogen"
	"pgregory.net/rapid"
)

type overlayShrinkCaptureTB struct {
	name   string
	failed bool
}

func (s *overlayShrinkCaptureTB) Helper()               {}
func (s *overlayShrinkCaptureTB) Name() string          { return s.name }
func (s *overlayShrinkCaptureTB) Logf(string, ...any)   {}
func (s *overlayShrinkCaptureTB) Log(...any)            {}
func (s *overlayShrinkCaptureTB) Skipf(string, ...any)  {}
func (s *overlayShrinkCaptureTB) Skip(...any)           {}
func (s *overlayShrinkCaptureTB) SkipNow()              {}
func (s *overlayShrinkCaptureTB) Errorf(string, ...any) { s.failed = true }
func (s *overlayShrinkCaptureTB) Error(...any)          { s.failed = true }
func (s *overlayShrinkCaptureTB) Fatalf(string, ...any) { s.failed = true }
func (s *overlayShrinkCaptureTB) Fatal(...any)          { s.failed = true }
func (s *overlayShrinkCaptureTB) FailNow()              { s.failed = true }
func (s *overlayShrinkCaptureTB) Fail()                 { s.failed = true }
func (s *overlayShrinkCaptureTB) Failed() bool          { return s.failed }

func TestOverlayImmutabilityAndTombstones(t *testing.T) {
	t.Parallel()

	var nilOv *Overlay
	if _, err := nilOv.Open("a.proto"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("nil Overlay.Open = %v, want ErrNotFound", err)
	}
	if ok, err := nilOv.Exists("a.proto"); err != nil || ok {
		t.Fatalf("nil Overlay.Exists = (%v, %v), want (false, nil)", ok, err)
	}
	if over, del := nilOv.HasOverride("a.proto"); over || del {
		t.Fatalf("nil Overlay.HasOverride = (%v, %v), want (false, false)", over, del)
	}
	if paths := nilOv.OverriddenPaths(); paths != nil {
		t.Fatalf("nil Overlay.OverriddenPaths = %v, want nil", paths)
	}
	nilWithFile, err := nilOv.WithFile("a.proto", []byte("from-nil"))
	if err != nil {
		t.Fatalf("nil Overlay.WithFile error: %v", err)
	}
	if got, err := nilWithFile.Open("a.proto"); err != nil || string(got) != "from-nil" {
		t.Fatalf("nilWithFile.Open(a.proto) = (%q, %v), want from-nil", got, err)
	}
	if ok, err := nilWithFile.Exists("a.proto"); err != nil || !ok {
		t.Fatalf("nilWithFile.Exists(a.proto) = (%v, %v), want (true, nil)", ok, err)
	}
	if ok, err := nilWithFile.Exists("b.proto"); err != nil || ok {
		t.Fatalf("nilWithFile.Exists(b.proto) = (%v, %v), want (false, nil)", ok, err)
	}
	nilWithDeleted, err := nilOv.WithDeleted("a.proto")
	if err != nil {
		t.Fatalf("nil Overlay.WithDeleted error: %v", err)
	}
	if over, del := nilWithDeleted.HasOverride("a.proto"); !over || !del {
		t.Fatalf("nilWithDeleted.HasOverride(a.proto) = (%v, %v), want (true, true)", over, del)
	}
	if ok, err := nilWithDeleted.Exists("a.proto"); err != nil || ok {
		t.Fatalf("nilWithDeleted.Exists(a.proto) = (%v, %v), want (false, nil)", ok, err)
	}
	if _, err := nilWithDeleted.Open("a.proto"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("nilWithDeleted.Open(a.proto) = %v, want ErrNotFound", err)
	}
	nilWithoutOverride, err := nilOv.WithoutOverride("a.proto")
	if err != nil || nilWithoutOverride == nil {
		t.Fatalf("nil Overlay.WithoutOverride = (%v, %v), want (non-nil, nil)", nilWithoutOverride, err)
	}
	if paths := nilWithoutOverride.OverriddenPaths(); paths != nil {
		t.Fatalf("nilWithoutOverride.OverriddenPaths = %v, want nil", paths)
	}
	if ok, err := nilWithoutOverride.Exists("a.proto"); err != nil || ok {
		t.Fatalf("nilWithoutOverride.Exists(a.proto) = (%v, %v), want (false, nil)", ok, err)
	}

	base := MustNewMap(map[string][]byte{
		"a.proto": []byte("base-a"),
		"b.proto": []byte("base-b"),
	})

	o0 := NewOverlay(base)
	o1, err := o0.WithFile("a.proto", []byte("edit-a"))
	if err != nil {
		t.Fatalf("WithFile error: %v", err)
	}
	o2, err := o1.WithDeleted("b.proto")
	if err != nil {
		t.Fatalf("WithDeleted error: %v", err)
	}
	o3, err := o2.WithFile("c.proto", []byte("new-c"))
	if err != nil {
		t.Fatalf("WithFile(c.proto) error: %v", err)
	}
	o4, err := o3.WithoutOverride("b.proto")
	if err != nil {
		t.Fatalf("WithoutOverride(b.proto) error: %v", err)
	}

	// Verify o0 is completely untouched.
	if got, err := o0.Open("a.proto"); err != nil || string(got) != "base-a" {
		t.Fatalf("o0.Open(a.proto) = (%q, %v), want base-a", got, err)
	}
	if got, err := o0.Open("b.proto"); err != nil || string(got) != "base-b" {
		t.Fatalf("o0.Open(b.proto) = (%q, %v), want base-b", got, err)
	}

	// Verify o2 masks b.proto with a tombstone while serving edit-a.
	if got, err := o2.Open("a.proto"); err != nil || string(got) != "edit-a" {
		t.Fatalf("o2.Open(a.proto) = (%q, %v), want edit-a", got, err)
	}
	if _, err := o2.Open("b.proto"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("o2.Open(b.proto) = %v, want ErrNotFound from tombstone", err)
	}
	if over, del := o2.HasOverride("b.proto"); !over || !del {
		t.Fatalf("o2.HasOverride(b.proto) = (%v, %v), want (true, true)", over, del)
	}

	// Verify o4 restored fallback to base for b.proto while keeping a.proto and c.proto.
	if got, err := o4.Open("b.proto"); err != nil || string(got) != "base-b" {
		t.Fatalf("o4.Open(b.proto) = (%q, %v), want base-b", got, err)
	}
	if got, err := o4.Open("c.proto"); err != nil || string(got) != "new-c" {
		t.Fatalf("o4.Open(c.proto) = (%q, %v), want new-c", got, err)
	}
	if paths := o4.OverriddenPaths(); !slices.Equal(paths, []string{"a.proto", "c.proto"}) {
		t.Fatalf("o4.OverriddenPaths() = %v, want [a.proto c.proto]", paths)
	}

	// Open-only ResolverFunc fallback in Exists plus operational base I/O fault masking and restoration.
	openOnlyBase := ResolverFunc(func(path string) ([]byte, error) {
		switch path {
		case "a.proto":
			return []byte("fn-a"), nil
		case "fault.proto":
			return nil, fmt.Errorf("read %s: %w", path, errOverlayBaseIO)
		default:
			return nil, fmt.Errorf("%w: %s", ErrNotFound, path)
		}
	})
	f0 := NewOverlay(openOnlyBase)
	if ok, err := f0.Exists("a.proto"); err != nil || !ok {
		t.Fatalf("f0.Exists(a.proto) = (%v, %v), want (true, nil)", ok, err)
	}
	if ok, err := f0.Exists("missing.proto"); err != nil || ok {
		t.Fatalf("f0.Exists(missing.proto) = (%v, %v), want (false, nil)", ok, err)
	}
	if ok, err := f0.Exists("fault.proto"); ok || !errors.Is(err, errOverlayBaseIO) {
		t.Fatalf("f0.Exists(fault.proto) = (%v, %v), want (false, errOverlayBaseIO)", ok, err)
	}
	if _, err := f0.Open("fault.proto"); !errors.Is(err, errOverlayBaseIO) {
		t.Fatalf("f0.Open(fault.proto) = %v, want errOverlayBaseIO", err)
	}
	fMaskedFile, err := f0.WithFile("fault.proto", []byte("masked"))
	if err != nil {
		t.Fatalf("f0.WithFile(fault.proto) error: %v", err)
	}
	if ok, err := fMaskedFile.Exists("fault.proto"); err != nil || !ok {
		t.Fatalf("fMaskedFile.Exists(fault.proto) = (%v, %v), want (true, nil)", ok, err)
	}
	if got, err := fMaskedFile.Open("fault.proto"); err != nil || string(got) != "masked" {
		t.Fatalf("fMaskedFile.Open(fault.proto) = (%q, %v), want masked", got, err)
	}
	fMaskedDel, err := fMaskedFile.WithDeleted("fault.proto")
	if err != nil {
		t.Fatalf("fMaskedFile.WithDeleted(fault.proto) error: %v", err)
	}
	if ok, err := fMaskedDel.Exists("fault.proto"); err != nil || ok {
		t.Fatalf("fMaskedDel.Exists(fault.proto) = (%v, %v), want (false, nil)", ok, err)
	}
	if _, err := fMaskedDel.Open("fault.proto"); !errors.Is(err, ErrNotFound) || errors.Is(err, errOverlayBaseIO) {
		t.Fatalf("fMaskedDel.Open(fault.proto) = %v, want ErrNotFound", err)
	}
	fRestored, err := fMaskedDel.WithoutOverride("fault.proto")
	if err != nil {
		t.Fatalf("fMaskedDel.WithoutOverride(fault.proto) error: %v", err)
	}
	if ok, err := fRestored.Exists("fault.proto"); ok || !errors.Is(err, errOverlayBaseIO) {
		t.Fatalf("fRestored.Exists(fault.proto) = (%v, %v), want (false, errOverlayBaseIO)", ok, err)
	}
	if _, err := fRestored.Open("fault.proto"); !errors.Is(err, errOverlayBaseIO) {
		t.Fatalf("fRestored.Open(fault.proto) = %v, want errOverlayBaseIO", err)
	}
}

var errOverlayBaseIO = errors.New("source_test: simulated base I/O fault")

type faultExistsResolver struct {
	inner  *MapResolver
	faults map[string]bool
	err    error
}

func (r *faultExistsResolver) Open(path string) ([]byte, error) {
	if err := ValidatePath(path); err != nil {
		return nil, err
	}
	if r.faults[path] {
		return nil, fmt.Errorf("open %s: %w", path, r.err)
	}
	return r.inner.Open(path)
}

func (r *faultExistsResolver) Exists(path string) (bool, error) {
	if err := ValidatePath(path); err != nil {
		return false, err
	}
	if r.faults[path] {
		return false, fmt.Errorf("exists %s: %w", path, r.err)
	}
	return r.inner.Exists(path)
}

type testOverlayBaseMode int

const (
	testBaseNilOverlay testOverlayBaseMode = iota
	testBaseNilResolver
	testBaseExistsCapable
	testBaseOpenOnlyFunc
)

type modelOverride struct {
	content []byte
	deleted bool
}

func cloneModelOverrides(src map[string]modelOverride) map[string]modelOverride {
	if len(src) == 0 {
		return nil
	}
	out := make(map[string]modelOverride, len(src))
	for k, v := range src {
		out[k] = modelOverride{
			content: bytes.Clone(v.content),
			deleted: v.deleted,
		}
	}
	return out
}

func verifyOverlayAgainstModel(
	rt *rapid.T,
	label string,
	ov *Overlay,
	baseMap map[string][]byte,
	faultSet map[string]bool,
	overrides map[string]modelOverride,
	universe []string,
) {
	rt.Helper()
	var wantOverridden []string
	for k := range overrides {
		wantOverridden = append(wantOverridden, k)
	}
	slices.Sort(wantOverridden)

	gotOverridden := ov.OverriddenPaths()
	if !slices.Equal(gotOverridden, wantOverridden) {
		rt.Fatalf("%s: OverriddenPaths() = %v, want %v", label, gotOverridden, wantOverridden)
	}

	for _, p := range universe {
		entry, isOver := overrides[p]
		gotOver, gotDel := ov.HasOverride(p)
		if gotOver != isOver || gotDel != (isOver && entry.deleted) {
			rt.Fatalf("%s path %q: HasOverride = (%v, %v), want (%v, %v)",
				label, p, gotOver, gotDel, isOver, isOver && entry.deleted)
		}

		if !isOver && faultSet[p] {
			gotEx, exErr := ov.Exists(p)
			if gotEx || !errors.Is(exErr, errOverlayBaseIO) || errors.Is(exErr, ErrNotFound) {
				rt.Fatalf("%s fault path %q: Exists = (%v, %v), want (false, errOverlayBaseIO)", label, p, gotEx, exErr)
			}
			gotBytes, openErr := ov.Open(p)
			if gotBytes != nil || !errors.Is(openErr, errOverlayBaseIO) || errors.Is(openErr, ErrNotFound) {
				rt.Fatalf("%s fault path %q: Open = (%x, %v), want (nil, errOverlayBaseIO)", label, p, gotBytes, openErr)
			}
			continue
		}

		var wantContent []byte
		var wantExists bool
		switch {
		case isOver && entry.deleted:
			wantExists = false
		case isOver:
			wantExists = true
			wantContent = entry.content
		default:
			if b, ok := baseMap[p]; ok {
				wantExists = true
				wantContent = b
			}
		}

		gotEx, exErr := ov.Exists(p)
		if exErr != nil || gotEx != wantExists {
			rt.Fatalf("%s path %q: Exists = (%v, %v), want (%v, nil)", label, p, gotEx, exErr, wantExists)
		}

		gotBytes, openErr := ov.Open(p)
		if !wantExists {
			if !errors.Is(openErr, ErrNotFound) || errors.Is(openErr, errOverlayBaseIO) {
				rt.Fatalf("%s path %q: Open err = %v, want ErrNotFound", label, p, openErr)
			}
			continue
		}
		if openErr != nil {
			rt.Fatalf("%s path %q: Open err = %v, want nil", label, p, openErr)
		}
		if !bytes.Equal(gotBytes, wantContent) {
			rt.Fatalf("%s path %q: Open bytes = %x, want %x", label, p, gotBytes, wantContent)
		}
	}
}

func TestOverlayStateMachineRapid(t *testing.T) {
	t.Parallel()

	universe := []string{"a.proto", "dir/b.proto", "dir/sub/c.proto", "d.proto", "e.proto"}
	invalidPaths := []string{
		"",
		".",
		"..",
		"/a.proto",
		"a.proto/",
		"a//b.proto",
		"../a.proto",
		`a\b.proto`,
		"a\x00b.proto",
	}

	pathGen := rapid.SampledFrom(universe)
	invalidPathGen := rapid.SampledFrom(invalidPaths)
	contentGen := rapid.SliceOfN(rapid.Byte(), 0, 24)
	baseModeGen := rapid.SampledFrom([]testOverlayBaseMode{
		testBaseNilOverlay,
		testBaseNilResolver,
		testBaseExistsCapable,
		testBaseOpenOnlyFunc,
	})
	baseFilesGen := rapid.MapOfN(pathGen, contentGen, 0, len(universe))
	baseFaultsGen := rapid.SliceOfNDistinct(pathGen, 0, 2, func(p string) string { return p })

	rapid.Check(t, func(rt *rapid.T) {
		baseMode := baseModeGen.Draw(rt, "base_mode")
		drawnBase := baseFilesGen.Draw(rt, "base_files")
		drawnFaults := baseFaultsGen.Draw(rt, "base_faults")

		var base Resolver
		var baseMap map[string][]byte
		var faultSet map[string]bool
		if baseMode == testBaseExistsCapable || baseMode == testBaseOpenOnlyFunc {
			if len(drawnFaults) > 0 {
				faultSet = make(map[string]bool, len(drawnFaults))
				for _, fp := range drawnFaults {
					faultSet[fp] = true
				}
			}
			baseMap = make(map[string][]byte, len(drawnBase))
			for k, v := range drawnBase {
				if !faultSet[k] {
					baseMap[k] = bytes.Clone(v)
				}
			}
			switch baseMode {
			case testBaseExistsCapable:
				mr := MustNewMap(baseMap)
				if len(faultSet) == 0 {
					base = mr
				} else {
					base = &faultExistsResolver{
						inner:  mr,
						faults: faultSet,
						err:    errOverlayBaseIO,
					}
				}
			case testBaseOpenOnlyFunc:
				base = ResolverFunc(func(path string) ([]byte, error) {
					if faultSet[path] {
						return nil, fmt.Errorf("open %s: %w", path, errOverlayBaseIO)
					}
					if data, ok := baseMap[path]; ok {
						return bytes.Clone(data), nil
					}
					return nil, fmt.Errorf("%w: %s", ErrNotFound, path)
				})
			}
		}

		newInitialOverlay := func() *Overlay {
			if baseMode == testBaseNilOverlay {
				return nil
			}
			return NewOverlay(base)
		}

		type snapshot struct {
			ov        *Overlay
			overrides map[string]modelOverride
		}

		ov := newInitialOverlay()
		overrides := make(map[string]modelOverride)
		history := []snapshot{{ov: ov, overrides: nil}}
		rec := new(protogen.ActionRecorder)

		protogen.RepeatActionsWithRecorder(rt, rec, func(checkT *rapid.T) {
			verifyOverlayAgainstModel(checkT, "current", ov, baseMap, faultSet, overrides, universe)
		}, map[string]func(*rapid.T){
			"set": func(stepT *rapid.T) {
				p := pathGen.Draw(stepT, "path")
				buf := contentGen.Draw(stepT, "content")
				expected := bytes.Clone(buf)
				rec.Annotatef("path=%s len=%d", p, len(expected))

				next, err := ov.WithFile(p, buf)
				if err != nil {
					stepT.Fatalf("WithFile(%q) error: %v", p, err)
				}
				// Mutate caller slice after WithFile to verify defensive copy.
				if len(buf) > 0 {
					buf[0] ^= 0xff
				}
				ov = next
				overrides[p] = modelOverride{content: expected}
				history = append(history, snapshot{ov: ov, overrides: cloneModelOverrides(overrides)})
			},
			"delete": func(stepT *rapid.T) {
				p := pathGen.Draw(stepT, "path")
				rec.Annotatef("path=%s", p)

				next, err := ov.WithDeleted(p)
				if err != nil {
					stepT.Fatalf("WithDeleted(%q) error: %v", p, err)
				}
				ov = next
				overrides[p] = modelOverride{deleted: true}
				history = append(history, snapshot{ov: ov, overrides: cloneModelOverrides(overrides)})
			},
			"remove": func(stepT *rapid.T) {
				p := pathGen.Draw(stepT, "path")
				rec.Annotatef("path=%s", p)

				next, err := ov.WithoutOverride(p)
				if err != nil {
					stepT.Fatalf("WithoutOverride(%q) error: %v", p, err)
				}
				ov = next
				delete(overrides, p)
				history = append(history, snapshot{ov: ov, overrides: cloneModelOverrides(overrides)})
			},
			"clear": func(*rapid.T) {
				ov = newInitialOverlay()
				maps.DeleteFunc(overrides, func(string, modelOverride) bool { return true })
				history = append(history, snapshot{ov: ov, overrides: nil})
			},
			"open": func(stepT *rapid.T) {
				p := pathGen.Draw(stepT, "path")
				rec.Annotatef("path=%s", p)

				got, err := ov.Open(p)
				if err == nil && len(got) > 0 {
					// Mutating returned bytes must not corrupt future reads.
					got[0] ^= 0xff
				}
				if _, isOver := overrides[p]; !isOver && faultSet[p] {
					if !errors.Is(err, errOverlayBaseIO) {
						stepT.Fatalf("Open(%q) on unoverridden fault path = %v, want errOverlayBaseIO", p, err)
					}
					return
				}
				if err != nil && !errors.Is(err, ErrNotFound) {
					stepT.Fatalf("Open(%q) unexpected error: %v", p, err)
				}
			},
			"files": func(stepT *rapid.T) {
				if over, del := ov.HasOverride("unseen/never.proto"); over || del {
					stepT.Fatalf("HasOverride(unseen/never.proto) = (%v, %v), want (false, false)", over, del)
				}
				_ = ov.OverriddenPaths()
			},
			"invalid_path": func(stepT *rapid.T) {
				bad := invalidPathGen.Draw(stepT, "bad_path")
				rec.Annotatef("bad=%q", bad)

				checkInvalid := func(op string, err error) {
					stepT.Helper()
					if !errors.Is(err, ErrInvalidPath) {
						stepT.Fatalf("%s(%q) err = %v, want ErrInvalidPath", op, bad, err)
					}
					var pe *PathError
					if !errors.As(err, &pe) || pe.Path != bad {
						stepT.Fatalf("%s(%q) did not populate *PathError.Path: %v", op, bad, err)
					}
				}
				_, err := ov.WithFile(bad, []byte("x"))
				checkInvalid("WithFile", err)
				_, err = ov.WithDeleted(bad)
				checkInvalid("WithDeleted", err)
				_, err = ov.WithoutOverride(bad)
				checkInvalid("WithoutOverride", err)
				_, err = ov.Open(bad)
				checkInvalid("Open", err)
				_, err = ov.Exists(bad)
				checkInvalid("Exists", err)
			},
		})

		// Every historical snapshot must still match its exact point-in-time model.
		for idx, snap := range history {
			verifyOverlayAgainstModel(rt, "history", snap.ov, baseMap, faultSet, snap.overrides, universe)
			_ = idx
		}
	})
}

func TestOverlayStateMachineShrinksToMinimalCounterexample(t *testing.T) {
	t.Chdir(t.TempDir())

	universe := []string{"a.proto", "dir/b.proto", "c.proto"}
	pathGen := rapid.SampledFrom(universe)
	contentGen := rapid.SliceOfN(rapid.Byte(), 0, 16)

	var shrunkActions []string
	capTB := &overlayShrinkCaptureTB{name: "TestOverlayShrink"}

	rapid.Check(capTB, func(rt *rapid.T) {
		ov := NewOverlay(MustNewMap(map[string][]byte{"a.proto": []byte("base")}))
		rec := new(protogen.ActionRecorder)
		defer func() {
			shrunkActions = rec.ActionNames()
		}()

		writtenNonEmpty := make(map[string]bool)
		protogen.RepeatActionsWithRecorder(rt, rec, nil, map[string]func(*rapid.T){
			"set": func(stepT *rapid.T) {
				p := pathGen.Draw(stepT, "path")
				buf := contentGen.Draw(stepT, "content")
				next, err := ov.WithFile(p, buf)
				if err != nil {
					stepT.Fatal(err)
				}
				ov = next
				if len(buf) > 0 {
					writtenNonEmpty[p] = true
				} else {
					delete(writtenNonEmpty, p)
				}
			},
			"delete": func(stepT *rapid.T) {
				if len(writtenNonEmpty) == 0 {
					stepT.SkipNow()
				}
				readyPaths := make([]string, 0, len(writtenNonEmpty))
				for p := range writtenNonEmpty {
					readyPaths = append(readyPaths, p)
				}
				slices.Sort(readyPaths)
				p := readyPaths[protogen.ScaleFrac(protogen.FracGen().Draw(stepT, "path_frac"), len(readyPaths))]
				next, err := ov.WithDeleted(p)
				if err != nil {
					stepT.Fatal(err)
				}
				ov = next
				stepT.Fatalf("deliberate failure after deleting non-empty override %s", p)
			},
			"remove": func(stepT *rapid.T) {
				p := pathGen.Draw(stepT, "path")
				next, err := ov.WithoutOverride(p)
				if err != nil {
					stepT.Fatal(err)
				}
				ov = next
				delete(writtenNonEmpty, p)
			},
			"clear": func(*rapid.T) {
				ov = NewOverlay(nil)
				clear(writtenNonEmpty)
			},
			"open": func(stepT *rapid.T) {
				p := pathGen.Draw(stepT, "path")
				_, _ = ov.Open(p)
			},
			"files": func(*rapid.T) {
				_ = ov.OverriddenPaths()
			},
		})
	})

	if !capTB.Failed() {
		t.Fatalf("expected deliberate overlay state-machine failure")
	}
	want := []string{"set", "delete"}
	if !slices.Equal(shrunkActions, want) {
		t.Fatalf("shrunk overlay actions = %v, want minimal %v", shrunkActions, want)
	}
}
