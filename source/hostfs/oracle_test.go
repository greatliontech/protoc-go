//go:build protocgo_oracle

package hostfs

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/greatliontech/protoc-go/compile"
	"github.com/greatliontech/protoc-go/internal/testoracle"
	"google.golang.org/protobuf/proto"
)

func TestHostFSIncludeDirPrecedenceOracleParity(t *testing.T) {
	t.Parallel()
	oracle := testoracle.Require(t)

	tmp := t.TempDir()
	incHigh := filepath.Join(tmp, "inc_high")
	incLow := filepath.Join(tmp, "inc_low")

	writeFile := func(full, body string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatalf("MkdirAll: %v", err)
		}
		if err := os.WriteFile(full, []byte(body), 0o644); err != nil {
			t.Fatalf("WriteFile: %v", err)
		}
	}

	writeFile(filepath.Join(incHigh, "common", "shared.proto"), `edition = "2026";
package acme.common;

export message Shared {
  string from_high = 1;
}
`)
	writeFile(filepath.Join(incLow, "common", "shared.proto"), `edition = "2026";
package acme.common;

export message Shared {
  int64 shadowed_low = 99;
}
`)
	writeFile(filepath.Join(incLow, "api", "service.proto"), `edition = "2026";
package acme.api;

import "common/shared.proto";

export message Request {
  acme.common.Shared payload = 1;
}
`)

	wantReq := testoracle.DefaultCompileRequest()
	wantReq.IncludeDirs = []string{incHigh, incLow}
	wantReq.Targets = []string{"api/service.proto"}
	wantFDS, stderr, err := oracle.CompileDescriptorSet(t.Context(), wantReq)
	if err != nil {
		t.Fatalf("oracle.CompileDescriptorSet failed: %v\nstderr:\n%s", err, stderr)
	}

	hostResolver, err := New(incHigh, incLow)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	compOpts := compile.DefaultOptions()
	compOpts.Resolver = hostResolver
	compOpts.IncludeSourceInfo = true
	compOpts.RetainSourceOptions = true

	gotRes, err := compile.Compile([]string{"api/service.proto"}, compOpts)
	if err != nil {
		t.Fatalf("compile.Compile: %v", err)
	}
	if !proto.Equal(gotRes.DescriptorSet(), wantFDS) {
		t.Fatalf("hostfs + compile.Compile DescriptorSet diverged from reference compiler")
	}
}
