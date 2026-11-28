package hostfs

import (
	"errors"
	"strings"
	"testing"

	"pgregory.net/rapid"
)

func TestShadowedErrorAndSentinels(t *testing.T) {
	t.Parallel()

	var nilErr *ShadowedError
	if nilErr.Error() != "" {
		t.Fatalf("nil *ShadowedError.Error() = %q, want empty", nilErr.Error())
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

	rapid.Check(t, func(rt *rapid.T) {
		dp := rapid.SampledFrom([]string{"/root2/a.proto", "vendor/a.proto"}).Draw(rt, "dp")
		vp := rapid.SampledFrom([]string{"a.proto", "pkg/a.proto"}).Draw(rt, "vp")
		sp := rapid.SampledFrom([]string{"/root1/a.proto", "local/a.proto"}).Draw(rt, "sp")
		se := &ShadowedError{DiskPath: dp, VirtualPath: vp, ShadowingDiskPath: sp}
		msg := se.Error()
		if !strings.Contains(msg, dp) || !strings.Contains(msg, vp) || !strings.Contains(msg, sp) {
			rt.Fatalf("ShadowedError.Error() = %q missing fields", msg)
		}
		if !errors.Is(se, ErrShadowed) {
			rt.Fatalf("errors.Is failed")
		}
	})
}
