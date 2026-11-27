//go:build protocgo_oracle

package testoracle

import (
	"testing"

	"google.golang.org/protobuf/types/descriptorpb"
)

func TestPinnedProtocOracleEditionsAndVisibility(t *testing.T) {
	t.Parallel()

	oracle := Require(t)
	req := DefaultCompileRequest()
	req.Files = map[string][]byte{
		"acme/opts/v1/opts.proto": []byte(`
edition = "2024";
package acme.opts.v1;

import "google/protobuf/descriptor.proto";

extend google.protobuf.MessageOptions {
  string tag_label = 50001;
}
`),
		"acme/order/v1/order.proto": []byte(`
edition = "2026";
package acme.order.v1;

import "google/protobuf/timestamp.proto";
import option "acme/opts/v1/opts.proto";

local message InternalAudit {
  string actor = 1;
}

export message Order {
  option (acme.opts.v1.tag_label) = "orders";
  string id = 1;
  google.protobuf.Timestamp created_at = 2;
  InternalAudit audit = 3;
}
`),
	}
	req.Targets = []string{"acme/order/v1/order.proto"}

	fds, stderr, err := oracle.CompileDescriptorSet(t.Context(), req)
	if err != nil {
		t.Fatalf("oracle CompileDescriptorSet failed: %v (stderr: %s)", err, stderr)
	}

	var orderFile *descriptorpb.FileDescriptorProto
	for _, f := range fds.GetFile() {
		if f.GetName() == "acme/order/v1/order.proto" {
			orderFile = f
			break
		}
	}
	if orderFile == nil {
		t.Fatalf("compiled FileDescriptorSet missing acme/order/v1/order.proto")
	}
	if got := orderFile.GetEdition(); got != descriptorpb.Edition_EDITION_2026 {
		t.Fatalf("edition = %v, want EDITION_2026", got)
	}
	if got := orderFile.GetOptionDependency(); len(got) != 1 || got[0] != "acme/opts/v1/opts.proto" {
		t.Fatalf("option_dependency = %v, want [acme/opts/v1/opts.proto]", got)
	}
	if len(orderFile.GetMessageType()) != 2 {
		t.Fatalf("message_type len = %d, want 2", len(orderFile.GetMessageType()))
	}
	if got := orderFile.GetMessageType()[0].GetVisibility(); got != descriptorpb.SymbolVisibility_VISIBILITY_LOCAL {
		t.Fatalf("InternalAudit visibility = %v, want VISIBILITY_LOCAL", got)
	}
	if got := orderFile.GetMessageType()[1].GetVisibility(); got != descriptorpb.SymbolVisibility_VISIBILITY_EXPORT {
		t.Fatalf("Order visibility = %v, want VISIBILITY_EXPORT", got)
	}
}
