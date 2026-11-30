package source

import (
	"bytes"
	"errors"
	"maps"
	"slices"
	"testing"

	"pgregory.net/rapid"
)

func TestOverlayImmutabilityAndTombstones(t *testing.T) {
	t.Parallel()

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
}

func TestOverlayStateMachineRapid(t *testing.T) {
	t.Parallel()

	universe := []string{"a.proto", "dir/b.proto", "dir/sub/c.proto", "d.proto"}
	rapid.Check(t, func(rt *rapid.T) {
		baseMap := make(map[string][]byte)
		for _, p := range universe {
			if rapid.Bool().Draw(rt, "inBase_"+p) {
				baseMap[p] = rapid.SliceOfBytesMatching(".*").Draw(rt, "baseData_"+p)
			}
		}
		base := MustNewMap(baseMap)
		effective := maps.Clone(baseMap)

		type snapshot struct {
			ov    *Overlay
			model map[string][]byte
		}
		ov := NewOverlay(base)
		history := []snapshot{{ov: ov, model: maps.Clone(effective)}}

		steps := rapid.IntRange(1, 25).Draw(rt, "steps")
		for range steps {
			p := rapid.SampledFrom(universe).Draw(rt, "path")
			op := rapid.IntRange(0, 2).Draw(rt, "op")
			var err error
			switch op {
			case 0:
				buf := rapid.SliceOfBytesMatching(".*").Draw(rt, "content")
				ov, err = ov.WithFile(p, bytes.Clone(buf))
				effective[p] = bytes.Clone(buf)
			case 1:
				ov, err = ov.WithDeleted(p)
				delete(effective, p)
			case 2:
				ov, err = ov.WithoutOverride(p)
				if b, ok := baseMap[p]; ok {
					effective[p] = bytes.Clone(b)
				} else {
					delete(effective, p)
				}
			}
			if err != nil {
				rt.Fatalf("unexpected overlay op error: %v", err)
			}
			history = append(history, snapshot{ov: ov, model: maps.Clone(effective)})
		}

		// Every historical snapshot must still match its exact point-in-time model.
		for stepIdx, snap := range history {
			for _, p := range universe {
				got, err := snap.ov.Open(p)
				want, exists := snap.model[p]
				if gotEx, exErr := snap.ov.Exists(p); exErr != nil || gotEx != exists {
					rt.Fatalf("step %d path %q: Exists = (%v, %v), want (%v, nil)", stepIdx, p, gotEx, exErr, exists)
				}
				if !exists {
					if !errors.Is(err, ErrNotFound) {
						rt.Fatalf("step %d path %q: Open err = %v, want ErrNotFound", stepIdx, p, err)
					}
					continue
				}
				if err != nil {
					rt.Fatalf("step %d path %q: Open err = %v, want nil", stepIdx, p, err)
				}
				if !bytes.Equal(got, want) {
					rt.Fatalf("step %d path %q: Open bytes mismatch", stepIdx, p)
				}
			}
		}
	})
}
