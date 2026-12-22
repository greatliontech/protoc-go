package edition

import (
	"errors"
	"testing"

	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/descriptorpb"
)

func TestSymbolVisibilityAndEnumNamespaceRules(t *testing.T) {
	t.Parallel()

	// EXPORT_TOP_LEVEL (Edition 2024 default): unmarked top-level -> EXPORT, unmarked nested -> LOCAL.
	if got := EffectiveVisibility(descriptorpb.SymbolVisibility_VISIBILITY_UNSET, false, descriptorpb.FeatureSet_VisibilityFeature_EXPORT_TOP_LEVEL); got != descriptorpb.SymbolVisibility_VISIBILITY_EXPORT {
		t.Fatalf("top-level EXPORT_TOP_LEVEL = %v, want EXPORT", got)
	}
	if got := EffectiveVisibility(descriptorpb.SymbolVisibility_VISIBILITY_UNSET, true, descriptorpb.FeatureSet_VisibilityFeature_EXPORT_TOP_LEVEL); got != descriptorpb.SymbolVisibility_VISIBILITY_LOCAL {
		t.Fatalf("nested EXPORT_TOP_LEVEL = %v, want LOCAL", got)
	}

	// STRICT (Edition 2026 default): both unmarked top-level and nested -> LOCAL, and explicit overrides win.
	if got := EffectiveVisibility(descriptorpb.SymbolVisibility_VISIBILITY_UNSET, false, descriptorpb.FeatureSet_VisibilityFeature_STRICT); got != descriptorpb.SymbolVisibility_VISIBILITY_LOCAL {
		t.Fatalf("top-level STRICT = %v, want LOCAL", got)
	}
	if got := EffectiveVisibility(descriptorpb.SymbolVisibility_VISIBILITY_EXPORT, false, descriptorpb.FeatureSet_VisibilityFeature_STRICT); got != descriptorpb.SymbolVisibility_VISIBILITY_EXPORT {
		t.Fatalf("explicit export top-level STRICT = %v, want EXPORT", got)
	}

	// STRICT nested message export is unconditionally forbidden.
	msgErr := CheckStrictNestedMessageExport(
		"acme.Outer.Inner",
		true,
		descriptorpb.SymbolVisibility_VISIBILITY_EXPORT,
		descriptorpb.FeatureSet_VisibilityFeature_STRICT,
	)
	if !errors.Is(msgErr, ErrStrictVisibility) {
		t.Fatalf("CheckStrictNestedMessageExport = %v, want ErrStrictVisibility", msgErr)
	}
	var msgEdErr *Error
	if !errors.As(msgErr, &msgEdErr) || msgEdErr.Symbol != "acme.Outer.Inner" {
		t.Fatalf("CheckStrictNestedMessageExport structured error = %+v, want Symbol=acme.Outer.Inner", msgEdErr)
	}

	// Enum-namespace message caveat under STRICT.
	fullRange := []*descriptorpb.DescriptorProto_ReservedRange{
		{Start: proto.Int32(1), End: proto.Int32(536870912)},
	}
	if !IsEnumNamespaceMessage(true, descriptorpb.SymbolVisibility_VISIBILITY_LOCAL, false, fullRange) {
		t.Fatalf("qualifying top-level local message with reserved 1 to max rejected")
	}
	if IsEnumNamespaceMessage(false, descriptorpb.SymbolVisibility_VISIBILITY_LOCAL, false, fullRange) {
		t.Fatalf("nested container must not qualify as enum-namespace message")
	}
	if IsEnumNamespaceMessage(true, descriptorpb.SymbolVisibility_VISIBILITY_EXPORT, false, fullRange) {
		t.Fatalf("exported container must not qualify as enum-namespace message")
	}
	if IsEnumNamespaceMessage(true, descriptorpb.SymbolVisibility_VISIBILITY_LOCAL, true, []*descriptorpb.DescriptorProto_ReservedRange{{Start: proto.Int32(1), End: proto.Int32(2147483647)}}) {
		t.Fatalf("MessageSet container must not qualify as enum-namespace message")
	}

	if err := CheckStrictNestedEnumExport(
		"acme.Ns.Code",
		"Ns",
		true,
		descriptorpb.SymbolVisibility_VISIBILITY_EXPORT,
		descriptorpb.FeatureSet_VisibilityFeature_STRICT,
		true,
	); err != nil {
		t.Fatalf("enum inside qualifying enum-namespace message rejected: %v", err)
	}
	enumErr := CheckStrictNestedEnumExport(
		"acme.BadNs.Code",
		"BadNs",
		true,
		descriptorpb.SymbolVisibility_VISIBILITY_EXPORT,
		descriptorpb.FeatureSet_VisibilityFeature_STRICT,
		false,
	)
	if !errors.Is(enumErr, ErrStrictVisibility) {
		t.Fatalf("enum inside non-qualifying message = %v, want ErrStrictVisibility", enumErr)
	}
	var enumEdErr *Error
	if !errors.As(enumErr, &enumEdErr) || enumEdErr.Symbol != "acme.BadNs.Code" {
		t.Fatalf("CheckStrictNestedEnumExport structured error = %+v, want Symbol=acme.BadNs.Code", enumEdErr)
	}

	// Cross-file visibility: same file always allowed, cross-file local rejected even in same package.
	if err := CheckCrossFileVisibility(
		"acme.LocalMsg",
		"acme/a.proto",
		"acme/a.proto",
		descriptorpb.SymbolVisibility_VISIBILITY_LOCAL,
		descriptorpb.SymbolVisibility_VISIBILITY_LOCAL,
		descriptorpb.FeatureSet_VisibilityFeature_STRICT,
		VisibilityUsageType,
	); err != nil {
		t.Fatalf("same-file local reference rejected: %v", err)
	}
	err := CheckCrossFileVisibility(
		"acme.LocalMsg",
		"acme/a.proto",
		"acme/b.proto",
		descriptorpb.SymbolVisibility_VISIBILITY_UNSET,
		descriptorpb.SymbolVisibility_VISIBILITY_LOCAL,
		descriptorpb.FeatureSet_VisibilityFeature_STRICT,
		VisibilityUsageExtendTarget,
	)
	if !errors.Is(err, ErrCrossFileVisibility) {
		t.Fatalf("cross-file extend target visibility error = %v, want ErrCrossFileVisibility", err)
	}
	var crossEdErr *Error
	if !errors.As(err, &crossEdErr) || crossEdErr.Symbol != "acme.LocalMsg" {
		t.Fatalf("CheckCrossFileVisibility structured error = %+v, want Symbol=acme.LocalMsg", crossEdErr)
	}
}
