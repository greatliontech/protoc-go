// Package compile implements semantic Protocol Buffers compilation across
// Proto2, Proto3, and Editions 2023–2026: trivia-insensitive FileSummary
// extraction, closure-only virtual import resolution, C++ non-backtracking
// lexical scoping, group/map/json_name lowering, two-stage option and
// textformat/Any evaluation, edition validation, SourceCodeInfo synthesis, and
// isolated protoreflect descriptor materialization.
package compile

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/greatliontech/protoc-go/diag"
	"github.com/greatliontech/protoc-go/span"
)

// Semantic diagnostic codes emitted during compilation.
const (
	CodeImportPath               diag.Code = "compile.import_path"
	CodeImportNotFound           diag.Code = "compile.import_not_found"
	CodeImportDuplicate          diag.Code = "compile.import_duplicate"
	CodeImportCycle              diag.Code = "compile.import_cycle"
	CodeImportUnused             diag.Code = "compile.import_unused"
	CodeLiteImport               diag.Code = "compile.lite_runtime_import"
	CodeEditionUnsupported       diag.Code = "compile.edition_unsupported"
	CodePackageInvalid           diag.Code = "compile.package_invalid"
	CodeSymbolDuplicate          diag.Code = "compile.symbol_duplicate"
	CodeSymbolEnumSibling        diag.Code = "compile.symbol_enum_sibling"
	CodeSymbolUndefined          diag.Code = "compile.symbol_undefined"
	CodeSymbolShadowed           diag.Code = "compile.symbol_shadowed"
	CodeSymbolNotImported        diag.Code = "compile.symbol_not_imported"
	CodeSymbolNotType            diag.Code = "compile.symbol_not_type"
	CodeSymbolNotMessage         diag.Code = "compile.symbol_not_message"
	CodeSymbolNotEnum            diag.Code = "compile.symbol_not_enum"
	CodeSymbolVisibility         diag.Code = "compile.symbol_visibility"
	CodeGroupUnsupported         diag.Code = "compile.group_unsupported"
	CodeMapKeyInvalid            diag.Code = "compile.map_key_invalid"
	CodeMapEnumZero              diag.Code = "compile.map_enum_zero"
	CodeMapEntryDirectUse        diag.Code = "compile.map_entry_direct_use"
	CodeMapEntryConflict         diag.Code = "compile.map_entry_conflict"
	CodeFieldNumberRange         diag.Code = "compile.field_number_range"
	CodeFieldNumberReservedImpl  diag.Code = "compile.field_number_reserved_impl"
	CodeFieldNumberDuplicate     diag.Code = "compile.field_number_duplicate"
	CodeFieldCountLimit          diag.Code = "compile.field_count_limit"
	CodeOneofInvalid             diag.Code = "compile.oneof_invalid"
	CodeReservedRangeInvalid     diag.Code = "compile.reserved_range_invalid"
	CodeReservedRangeOverlap     diag.Code = "compile.reserved_range_overlap"
	CodeReservedNameInvalid      diag.Code = "compile.reserved_name_invalid"
	CodeReservedConflict         diag.Code = "compile.reserved_conflict"
	CodeExtensionRangeInvalid    diag.Code = "compile.extension_range_invalid"
	CodeExtensionRangeOverlap    diag.Code = "compile.extension_range_overlap"
	CodeExtensionNumberOutBounds diag.Code = "compile.extension_number_out_of_range"
	CodeExtensionDuplicate       diag.Code = "compile.extension_duplicate"
	CodeExtensionConstraint      diag.Code = "compile.extension_constraint"
	CodeEnumEmpty                diag.Code = "compile.enum_empty"
	CodeEnumFirstZero            diag.Code = "compile.enum_first_zero"
	CodeEnumClosedImplicit       diag.Code = "compile.enum_closed_implicit"
	CodeEnumAliasDuplicate       diag.Code = "compile.enum_alias_duplicate"
	CodeEnumPrefixConflict       diag.Code = "compile.enum_prefix_conflict"
	CodeEnumJSONConflict         diag.Code = "compile.enum_json_conflict"
	CodeJSONNameInvalid          diag.Code = "compile.json_name_invalid"
	CodeJSONNameConflict         diag.Code = "compile.json_name_conflict"
	CodeDefaultInvalid           diag.Code = "compile.default_invalid"
	CodeProto3Restriction        diag.Code = "compile.proto3_restriction"
	CodeOptionReservedName       diag.Code = "compile.option_reserved_name"
	CodeOptionUnknown            diag.Code = "compile.option_unknown"
	CodeOptionDuplicate          diag.Code = "compile.option_duplicate"
	CodeOptionType               diag.Code = "compile.option_type"
	CodeOptionTarget             diag.Code = "compile.option_target"
	CodeAggregateInvalid         diag.Code = "compile.aggregate_invalid"
	CodeAnyTypeNotFound          diag.Code = "compile.any_type_not_found"
	CodeRequiredUninitialized    diag.Code = "compile.required_uninitialized"
	CodeFeatureInvalid           diag.Code = "compile.feature_invalid"
	CodeFeatureLifecycle         diag.Code = "compile.feature_lifecycle"
	CodeFeatureSameFile          diag.Code = "compile.feature_same_file"
	CodeMessageSetInvalid        diag.Code = "compile.message_set_invalid"
	CodeExtensionDeclInvalid     diag.Code = "compile.extension_decl_invalid"
	CodeStrictVisibility         diag.Code = "compile.strict_visibility"
	CodeNamingStyle              diag.Code = "compile.naming_style"
	CodeProtoLimits              diag.Code = "compile.proto_limits"
	CodeDebugRedactOptionDep     diag.Code = "compile.debug_redact_option_dep"
)

// Error is returned by Compile when strict compilation encounters one or more
// error-severity diagnostics.
type Error struct {
	diags       []diag.Diagnostic
	lineIndices map[string]*span.LineIndex
}

// NewError constructs a *Error from sorted diagnostics and optional per-file
// LineIndex maps.
func NewError(diags []diag.Diagnostic, lineIndices map[string]*span.LineIndex) *Error {
	cloned := make([]diag.Diagnostic, len(diags))
	for i, d := range diags {
		cloned[i] = d.Clone()
	}
	slices.SortFunc(cloned, diag.Compare)
	return &Error{
		diags:       cloned,
		lineIndices: maps.Clone(lineIndices),
	}
}

// Diagnostics returns a defensive copy of all diagnostics carried by e.
func (e *Error) Diagnostics() []diag.Diagnostic {
	if e == nil {
		return nil
	}
	out := make([]diag.Diagnostic, len(e.diags))
	for i, d := range e.diags {
		out[i] = d.Clone()
	}
	return out
}

// Error formats all error-severity diagnostics in deterministic order using
// 1-based Tab-8 coordinates where available.
func (e *Error) Error() string {
	if e == nil || len(e.diags) == 0 {
		return "compile: failed"
	}
	lookup := func(file string) *span.LineIndex {
		if e.lineIndices == nil {
			return nil
		}
		return e.lineIndices[file]
	}
	var lines []string
	for _, d := range e.diags {
		if d.Severity == diag.SeverityError {
			lines = append(lines, d.FormatWithIndex(lookup))
		}
	}
	if len(lines) == 0 {
		return fmt.Sprintf("compile: %d diagnostics", len(e.diags))
	}
	return strings.Join(lines, "\n")
}
