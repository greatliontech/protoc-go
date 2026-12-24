//go:build protocgo_oracle

package token

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/greatliontech/protoc-go/internal/testoracle"
)

func TestUpstreamReferenceProtoCorpusLosslessLex(t *testing.T) {
	t.Parallel()

	oracle := testoracle.Require(t)
	incDir := oracle.IncludeDir()

	lexedFiles := 0
	walkDir := func(dir, relPrefix string) {
		t.Helper()
		items, readErr := os.ReadDir(dir)
		if readErr != nil {
			t.Fatalf("reading %s: %v", dir, readErr)
		}
		for _, entry := range items {
			if entry.IsDir() || filepath.Ext(entry.Name()) != ".proto" {
				continue
			}
			full := filepath.Join(dir, entry.Name())
			src, err := os.ReadFile(full)
			if err != nil {
				t.Fatalf("reading %s: %v", full, err)
			}
			logical := filepath.ToSlash(filepath.Join(relPrefix, entry.Name()))
			tokens, diags := Lex(src, Options{File: logical, Mode: ModeProto})
			verifyLosslessPartition(t, src, tokens)
			if len(diags) != 0 {
				t.Fatalf("%s emitted unexpected lex diagnostics: %+v", logical, diags)
			}
			lexedFiles++
		}
	}

	walkDir(filepath.Join(incDir, "google", "protobuf"), "google/protobuf")
	walkDir(filepath.Join(incDir, "google", "protobuf", "compiler"), "google/protobuf/compiler")

	if lexedFiles != 20 {
		t.Fatalf("expected all 20 installed reference .proto files, got %d", lexedFiles)
	}
}
