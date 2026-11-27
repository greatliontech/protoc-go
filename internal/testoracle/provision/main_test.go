package main

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"
)

func TestProvisionCLIFlagsAndExitCodes(t *testing.T) {
	t.Parallel()

	t.Run("bad flag exits 2", func(t *testing.T) {
		var out, errBuf bytes.Buffer
		code := run(t.Context(), []string{"-unknown-flag"}, &out, &errBuf, provisionRunner{})
		if code != 2 {
			t.Fatalf("code = %d, want 2", code)
		}
	})

	t.Run("positional argument exits 2", func(t *testing.T) {
		var out, errBuf bytes.Buffer
		code := run(t.Context(), []string{"extra"}, &out, &errBuf, provisionRunner{})
		if code != 2 || !strings.Contains(errBuf.String(), "unexpected positional arguments") {
			t.Fatalf("code = %d, stderr = %q", code, errBuf.String())
		}
	})

	t.Run("repoRoot error exits 1", func(t *testing.T) {
		var out, errBuf bytes.Buffer
		r := provisionRunner{
			repoRoot: func() (string, error) { return "", errors.New("no root") },
		}
		if code := run(t.Context(), nil, &out, &errBuf, r); code != 1 {
			t.Fatalf("code = %d, want 1", code)
		}
	})

	t.Run("source-only with print-path", func(t *testing.T) {
		var out, errBuf bytes.Buffer
		r := provisionRunner{
			repoRoot: func() (string, error) { return "/repo", nil },
			provisionSource: func(_ context.Context, root string) (string, error) {
				return root + "/.ref/protobuf", nil
			},
		}
		code := run(t.Context(), []string{"-source-only", "-print-path"}, &out, &errBuf, r)
		if code != 0 || strings.TrimSpace(out.String()) != "/repo/.ref/protobuf" {
			t.Fatalf("code = %d, stdout = %q, stderr = %q", code, out.String(), errBuf.String())
		}
	})

	t.Run("full build with print-path and error path", func(t *testing.T) {
		var out, errBuf bytes.Buffer
		r := provisionRunner{
			repoRoot: func() (string, error) { return "/repo", nil },
			provisionProtoc: func(_ context.Context, root string) (string, error) {
				return root + "/.ref/protoc-oracle/gen/bin/protoc", nil
			},
		}
		code := run(t.Context(), []string{"-print-path"}, &out, &errBuf, r)
		if code != 0 || strings.TrimSpace(out.String()) != "/repo/.ref/protoc-oracle/gen/bin/protoc" {
			t.Fatalf("code = %d, stdout = %q", code, out.String())
		}

		rErr := provisionRunner{
			repoRoot: func() (string, error) { return "/repo", nil },
			provisionProtoc: func(_ context.Context, _ string) (string, error) {
				return "", errors.New("build boom")
			},
		}
		if code := run(t.Context(), nil, &out, &errBuf, rErr); code != 1 {
			t.Fatalf("code = %d, want 1", code)
		}
	})
}
