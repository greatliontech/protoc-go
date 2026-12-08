package source

import (
	"bytes"
	"errors"
	"io/fs"
	"slices"
	"testing"
	"testing/fstest"
	"time"
)

func TestMapResolverIsolationAndValidation(t *testing.T) {
	t.Parallel()

	var nilMap *MapResolver
	if _, err := nilMap.Open("a.proto"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("nil MapResolver.Open = %v, want ErrNotFound", err)
	}
	if _, err := nilMap.Open("../bad.proto"); !errors.Is(err, ErrInvalidPath) {
		t.Fatalf("nil MapResolver.Open invalid = %v, want ErrInvalidPath", err)
	}
	if got := nilMap.Paths(); got != nil {
		t.Fatalf("nil MapResolver.Paths() = %v, want nil", got)
	}

	if _, err := NewMap(map[string][]byte{"/abs.proto": []byte("x")}); !errors.Is(err, ErrInvalidPath) {
		t.Fatalf("NewMap invalid key = %v, want ErrInvalidPath", err)
	}

	orig := []byte("syntax = \"proto3\";\n")
	m := MustNewMap(map[string][]byte{
		"b/two.proto": orig,
		"a/one.proto": []byte("edition = \"2026\";\n"),
	})
	orig[0] = 'X' // mutating caller buffer must not mutate MapResolver

	got, err := m.Open("b/two.proto")
	if err != nil {
		t.Fatalf("Open(b/two.proto) error: %v", err)
	}
	if string(got) != "syntax = \"proto3\";\n" {
		t.Fatalf("Open(b/two.proto) = %q, caller input mutation leaked", got)
	}
	got[0] = 'Z' // mutating returned slice must not mutate subsequent Open calls
	got2, err := m.Open("b/two.proto")
	if err != nil {
		t.Fatalf("second Open(b/two.proto) error: %v", err)
	}
	if string(got2) != "syntax = \"proto3\";\n" {
		t.Fatalf("second Open(b/two.proto) = %q, output slice mutation leaked", got2)
	}

	wantPaths := []string{"a/one.proto", "b/two.proto"}
	if paths := m.Paths(); !slices.Equal(paths, wantPaths) {
		t.Fatalf("Paths() = %v, want %v", paths, wantPaths)
	}

	if _, err := m.Open("missing.proto"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Open(missing.proto) = %v, want ErrNotFound", err)
	}
}

func TestFSResolverAndResolverFunc(t *testing.T) {
	t.Parallel()

	var nilFunc ResolverFunc
	if _, err := nilFunc.Open("a.proto"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("nil ResolverFunc.Open = %v, want ErrNotFound", err)
	}
	if _, err := nilFunc.Open("/a.proto"); !errors.Is(err, ErrInvalidPath) {
		t.Fatalf("nil ResolverFunc.Open invalid = %v, want ErrInvalidPath", err)
	}

	memFS := fstest.MapFS{
		"pkg/service.proto": &fstest.MapFile{Data: []byte("edition = \"2024\";\n")},
		"pkg/dir":           &fstest.MapFile{Mode: fs.ModeDir | 0o755},
	}
	r := NewFS(memFS)
	data, err := r.Open("pkg/service.proto")
	if err != nil {
		t.Fatalf("FSResolver.Open error: %v", err)
	}
	if string(data) != "edition = \"2024\";\n" {
		t.Fatalf("FSResolver.Open = %q", data)
	}
	if _, err := r.Open("pkg"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("FSResolver.Open implicit directory = %v, want ErrNotFound", err)
	}
	if _, err := r.Open("pkg/dir"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("FSResolver.Open explicit directory = %v, want ErrNotFound", err)
	}
	if _, err := r.Open("pkg/missing.proto"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("FSResolver.Open missing = %v, want ErrNotFound", err)
	}
	if _, err := NewFS(nil).Open("pkg/service.proto"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("NewFS(nil).Open = %v, want ErrNotFound", err)
	}
}

func TestChainPrecedenceAndErrorPropagation(t *testing.T) {
	t.Parallel()

	first := MustNewMap(map[string][]byte{
		"shared.proto": []byte("first"),
		"only1.proto":  []byte("one"),
	})
	boomErr := errors.New("io failure")
	faulty := ResolverFunc(func(path string) ([]byte, error) {
		if path == "fault.proto" {
			return nil, boomErr
		}
		return nil, ErrNotFound
	})
	second := MustNewMap(map[string][]byte{
		"shared.proto": []byte("second"),
		"fault.proto":  []byte("unreachable"),
		"only2.proto":  []byte("two"),
	})

	chain := NewChain(nil, first, faulty, second)
	if got, err := chain.Open("shared.proto"); err != nil || !bytes.Equal(got, []byte("first")) {
		t.Fatalf("Chain.Open(shared.proto) = (%q, %v), want (first, nil)", got, err)
	}
	if got, err := chain.Open("only2.proto"); err != nil || !bytes.Equal(got, []byte("two")) {
		t.Fatalf("Chain.Open(only2.proto) = (%q, %v), want (two, nil)", got, err)
	}
	if _, err := chain.Open("fault.proto"); !errors.Is(err, boomErr) {
		t.Fatalf("Chain.Open(fault.proto) = %v, want %v (must not swallow non-ErrNotFound)", err, boomErr)
	}
	if _, err := chain.Open("absent.proto"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Chain.Open(absent.proto) = %v, want ErrNotFound", err)
	}
	if _, err := chain.Open("../invalid.proto"); !errors.Is(err, ErrInvalidPath) {
		t.Fatalf("Chain.Open(../invalid.proto) = %v, want ErrInvalidPath", err)
	}
	if ok, err := first.Exists("shared.proto"); err != nil || !ok {
		t.Fatalf("MapResolver.Exists(shared.proto) = (%v, %v), want (true, nil)", ok, err)
	}
	if ok, err := first.Exists("absent.proto"); err != nil || ok {
		t.Fatalf("MapResolver.Exists(absent.proto) = (%v, %v), want (false, nil)", ok, err)
	}
	if _, err := first.Exists("../invalid.proto"); !errors.Is(err, ErrInvalidPath) {
		t.Fatalf("MapResolver.Exists(../invalid.proto) = %v, want ErrInvalidPath", err)
	}
	if ok, err := (*MapResolver)(nil).Exists("shared.proto"); err != nil || ok {
		t.Fatalf("nil MapResolver.Exists = (%v, %v), want (false, nil)", ok, err)
	}
}

type nonRegularFS struct {
	mode       fs.FileMode
	openCalled bool
}

type nonRegularFile struct {
	name string
	mode fs.FileMode
}

func (f nonRegularFile) Stat() (fs.FileInfo, error) { return f, nil }
func (f nonRegularFile) Read([]byte) (int, error)   { return 0, errors.New("should not read") }
func (f nonRegularFile) Close() error               { return nil }
func (f nonRegularFile) Name() string               { return f.name }
func (f nonRegularFile) Size() int64                { return 0 }
func (f nonRegularFile) Mode() fs.FileMode          { return f.mode }
func (f nonRegularFile) ModTime() (t time.Time)     { return t }
func (f nonRegularFile) IsDir() bool                { return f.mode.IsDir() }
func (f nonRegularFile) Sys() any                   { return nil }

func (n *nonRegularFS) Stat(name string) (fs.FileInfo, error) {
	return nonRegularFile{name: name, mode: n.mode}, nil
}

func (n *nonRegularFS) Open(name string) (fs.File, error) {
	n.openCalled = true
	return nonRegularFile{name: name, mode: n.mode}, nil
}

type openOnlyNonRegularFS struct{ mode fs.FileMode }

func (n openOnlyNonRegularFS) Open(name string) (fs.File, error) {
	return nonRegularFile{name: name, mode: n.mode}, nil
}

func TestFSResolverRejectsNonRegularFiles(t *testing.T) {
	t.Parallel()

	for _, mode := range []fs.FileMode{fs.ModeNamedPipe, fs.ModeDevice, fs.ModeSocket} {
		// StatFS path rejects before Open is even called (prevents FIFO open hang).
		statFS := &nonRegularFS{mode: mode}
		if _, err := NewFS(statFS).Open("pipe.proto"); !errors.Is(err, ErrNotFound) {
			t.Fatalf("NewFS(StatFS mode=%v).Open = %v, want ErrNotFound", mode, err)
		}
		if statFS.openCalled {
			t.Fatalf("NewFS(StatFS mode=%v) called Open on non-regular file", mode)
		}
		// Non-StatFS path still rejects after f.Stat().
		if _, err := NewFS(openOnlyNonRegularFS{mode: mode}).Open("pipe.proto"); !errors.Is(err, ErrNotFound) {
			t.Fatalf("NewFS(openOnly mode=%v).Open = %v, want ErrNotFound", mode, err)
		}
	}
}
