package hostfs

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/greatliontech/protoc-go/internal/protogen"
	"pgregory.net/rapid"
)

func TestShadowedErrorAndSentinels(t *testing.T) {
	t.Parallel()

	var nilErr *ShadowedError
	if nilErr.Error() != "" {
		t.Fatalf("nil *ShadowedError.Error() = %q, want empty", nilErr.Error())
	}

	sentinels := []error{
		ErrInvalidConfig,
		ErrUnmapped,
		ErrShadowed,
		ErrExternalSymlink,
		ErrSymlinkLimit,
	}
	for i, s1 := range sentinels {
		if s1 == nil || s1.Error() == "" {
			t.Fatalf("sentinel[%d] is nil or empty", i)
		}
		for j, s2 := range sentinels {
			if (i == j) != errors.Is(s1, s2) {
				t.Fatalf("errors.Is(%v, %v) = %v, want %v", s1, s2, errors.Is(s1, s2), i == j)
			}
		}
	}

	err := &ShadowedError{
		DiskPath:          "/b/acme/v1/user.proto",
		VirtualPath:       "acme/v1/user.proto",
		ShadowingDiskPath: "/a/acme/v1/user.proto",
	}
	if !errors.Is(err, ErrShadowed) {
		t.Fatalf("expected errors.Is(err, ErrShadowed)")
	}
	for _, want := range []string{"/b/acme/v1/user.proto", "acme/v1/user.proto", "/a/acme/v1/user.proto"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("ShadowedError.Error() = %q, missing %q", err.Error(), want)
		}
	}

	segGen := protogen.IdentGen("")
	vpathGen := rapid.Custom(func(rt *rapid.T) string {
		segs := rapid.SliceOfN(segGen, 1, 3).Draw(rt, "vp_segs")
		return strings.Join(segs, "/") + ".proto"
	})
	rootGen := rapid.Custom(func(rt *rapid.T) string {
		abs := rapid.Bool().Draw(rt, "abs_root")
		segs := rapid.SliceOfN(segGen, 1, 3).Draw(rt, "root_segs")
		joined := strings.Join(segs, "/")
		if abs {
			return "/" + joined
		}
		return joined
	})
	shadowErrGen := rapid.Custom(func(rt *rapid.T) *ShadowedError {
		vp := vpathGen.Draw(rt, "vp")
		shadowingRoot := rootGen.Draw(rt, "shadowing_root")
		diskRoot := rootGen.Draw(rt, "disk_root")
		return &ShadowedError{
			DiskPath:          diskRoot + "/" + vp,
			VirtualPath:       vp,
			ShadowingDiskPath: shadowingRoot + "/" + vp,
		}
	})

	rapid.Check(t, func(rt *rapid.T) {
		se := shadowErrGen.Draw(rt, "shadowed_err")
		msg := se.Error()
		for _, want := range []string{
			fmt.Sprintf("%q", se.DiskPath),
			fmt.Sprintf("%q", se.VirtualPath),
			fmt.Sprintf("%q", se.ShadowingDiskPath),
		} {
			if !strings.Contains(msg, want) {
				rt.Fatalf("ShadowedError.Error() = %q missing %s", msg, want)
			}
		}
		if !errors.Is(se, ErrShadowed) {
			rt.Fatalf("errors.Is(se, ErrShadowed) = false")
		}
		var got *ShadowedError
		var wrapped error = se
		if !errors.As(wrapped, &got) || got != se {
			rt.Fatalf("errors.As failed: got %v, want %v", got, se)
		}
	})
}
