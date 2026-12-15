package compile

import (
	"cmp"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/greatliontech/protoc-go/descriptor"
	"github.com/greatliontech/protoc-go/diag"
	"github.com/greatliontech/protoc-go/edition"
	"github.com/greatliontech/protoc-go/span"
	"github.com/greatliontech/protoc-go/syntax"
	"github.com/greatliontech/protoc-go/token"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/descriptorpb"
	"google.golang.org/protobuf/types/dynamicpb"
)

const (
	protoLimitsMaxFieldsPerMsg   = 1500
	protoLimitsMaxOneofsPerMsg   = 1000
	protoLimitsMaxFieldsPerOneof = 1200
	protoLimitsMaxValuesPerEnum  = 1700
	enumValueJSONExtensionFull   = protoreflect.FullName("pb.enumvalue.json")
	enumValueJSONStringFieldNo   = 1
)

func isDeclarationNonMessageType(name string) bool {
	return name == "enum" || syntax.IsScalarTypeName(name)
}

func scalarTypeDeclarationName(tp descriptorpb.FieldDescriptorProto_Type) string {
	switch tp {
	case descriptorpb.FieldDescriptorProto_TYPE_DOUBLE:
		return "double"
	case descriptorpb.FieldDescriptorProto_TYPE_FLOAT:
		return "float"
	case descriptorpb.FieldDescriptorProto_TYPE_INT64:
		return "int64"
	case descriptorpb.FieldDescriptorProto_TYPE_UINT64:
		return "uint64"
	case descriptorpb.FieldDescriptorProto_TYPE_INT32:
		return "int32"
	case descriptorpb.FieldDescriptorProto_TYPE_FIXED64:
		return "fixed64"
	case descriptorpb.FieldDescriptorProto_TYPE_FIXED32:
		return "fixed32"
	case descriptorpb.FieldDescriptorProto_TYPE_BOOL:
		return "bool"
	case descriptorpb.FieldDescriptorProto_TYPE_STRING:
		return "string"
	case descriptorpb.FieldDescriptorProto_TYPE_BYTES:
		return "bytes"
	case descriptorpb.FieldDescriptorProto_TYPE_UINT32:
		return "uint32"
	case descriptorpb.FieldDescriptorProto_TYPE_SFIXED32:
		return "sfixed32"
	case descriptorpb.FieldDescriptorProto_TYPE_SFIXED64:
		return "sfixed64"
	case descriptorpb.FieldDescriptorProto_TYPE_SINT32:
		return "sint32"
	case descriptorpb.FieldDescriptorProto_TYPE_SINT64:
		return "sint64"
	case descriptorpb.FieldDescriptorProto_TYPE_GROUP:
		return "group"
	case descriptorpb.FieldDescriptorProto_TYPE_ENUM:
		return "enum"
	default:
		return ""
	}
}

func isLiteFile(low *loweredFile) bool {
	return low != nil && low.fdp.GetOptions().GetOptimizeFor() == descriptorpb.FileOptions_LITE_RUNTIME
}

func isPackableField(lf *loweredField) bool {
	if lf == nil || lf.isMap || lf.proto.GetLabel() != descriptorpb.FieldDescriptorProto_LABEL_REPEATED || lf.proto.Type == nil {
		return false
	}
	switch lf.proto.GetType() {
	case descriptorpb.FieldDescriptorProto_TYPE_STRING,
		descriptorpb.FieldDescriptorProto_TYPE_BYTES,
		descriptorpb.FieldDescriptorProto_TYPE_MESSAGE,
		descriptorpb.FieldDescriptorProto_TYPE_GROUP:
		return false
	default:
		return true
	}
}

func isStringOrStringMapField(lf *loweredField) bool {
	if lf == nil {
		return false
	}
	if lf.proto.Type != nil && lf.proto.GetType() == descriptorpb.FieldDescriptorProto_TYPE_STRING {
		return true
	}
	if lf.isMap && lf.resolvedMsg != nil {
		for _, mf := range lf.resolvedMsg.fields {
			if mf.proto.Type != nil && mf.proto.GetType() == descriptorpb.FieldDescriptorProto_TYPE_STRING {
				return true
			}
		}
	}
	return false
}

// validatePostOptions runs all post-option semantic, edition, visibility,
// target, lifecycle, limit, naming-style, option-dependency redaction, and
// unused-import validations on low.
func (cs *compilerState) validatePostOptions(low *loweredFile) {
	hadErrorsBeforePost := low.hadError

	// 1. File-level feature & LITE_RUNTIME checks.
	if low.ed.IsEditions() {
		if edition.IsLegacyRequired(low.resolvedFeatures) {
			cs.addError(low, low.ann.FileMeta.Span, CodeFeatureInvalid, "Required presence can't be specified by default.")
		}
		if low.fdp.GetOptions().GetJavaStringCheckUtf8() {
			cs.addError(
				low,
				low.ann.FileMeta.Span,
				CodeFeatureInvalid,
				"File option java_string_check_utf8 is not allowed under editions. Use the (pb.java).utf8_validation feature to control this behavior.",
			)
		}
	}

	if !isLiteFile(low) {
		for _, dep := range low.fdp.GetDependency() {
			if depLow := cs.filesByPath[dep]; depLow != nil && isLiteFile(depLow) {
				cs.addError(
					low,
					low.importSpans[dep],
					CodeLiteImport,
					"Files that do not use optimize_for = LITE_RUNTIME cannot import files that use optimize_for = LITE_RUNTIME.",
				)
			}
		}
	} else {
		for _, ls := range low.services {
			if low.fdp.GetOptions().GetCcGenericServices() || low.fdp.GetOptions().GetJavaGenericServices() {
				cs.addError(
					low,
					ls.nameSpan,
					CodeLiteImport,
					"Files with optimize_for = LITE_RUNTIME cannot define services unless you set both options cc_generic_services and java_generic_services to false.",
				)
			}
		}
	}

	// 2. SymbolVisibility effective calculation & STRICT nested-export rules.
	cs.computeAndValidateVisibility(low)

	// 3. Message-level post-option checks: MessageSet, JSON field name uniqueness,
	// and ExtensionRangeOptions.declaration Phase A.
	for _, lm := range low.allMessages {
		if lm.isSyntheticMap {
			continue
		}
		if lm.proto.GetOptions().GetMessageSetWireFormat() {
			if low.ed == edition.Proto3 {
				cs.addError(low, lm.nameSpan, CodeProto3Restriction, "MessageSet is not supported in proto3.")
			}
			for _, lf := range lm.fields {
				cs.addError(low, lf.nameSpan, CodeMessageSetInvalid, "MessageSets cannot have fields, only extensions.")
			}
		}
		cs.checkFieldJSONNameUniqueness(low, lm)
		cs.validateExtensionRangeDeclarations(low, lm)
	}

	// 4. Enum & EnumValue post-option checks: open 0-first, allow_alias,
	// stripped-prefix PascalCase uniqueness, custom JSON strings, and feature_support.
	for _, le := range low.allEnums {
		cs.validateEnumPostOptions(low, le)
	}

	// 5. Field & Extension post-option checks: features, closed-enum-in-implicit,
	// MessageSet extensions, LITE_RUNTIME extend, declaration Phase B, ctype/packed/lazy,
	// and feature_support definition consistency.
	for _, lf := range low.allFields {
		cs.validateFieldPostOptions(low, lf, hadErrorsBeforePost)
	}

	// 6. Cross-file visibility checks on fields, extensions, and RPC methods.
	cs.validateCrossFileVisibility(low)

	// 7. OptionTargetType (`targets`) & `feature_support` lifetime checks on
	// explicitly authored options, plus `option_dependency` debug_redact check.
	if cs.cfg.resilient || !hadErrorsBeforePost {
		cs.validateOptionTargetsAndLifetimes(low)
		cs.validateOptionImportsDebugRedact(low)
	}

	// 8. Edition naming styles (`STYLE2024` / `STYLE2026`) and `PROTO_LIMITS2026`.
	if cs.cfg.resilient || !low.hadError {
		cs.validateNamingStyles(low)
		cs.validateProtoLimits(low)
	}

	// 9. Direct-input unused-import diagnostics (emitted only when the file
	// compiled with zero errors).
	if low.lf.IsDirectInput && !low.hadError {
		cs.checkUnusedImports(low)
	}
}

func (cs *compilerState) computeAndValidateVisibility(low *loweredFile) {
	defaultVis := edition.EffectiveDefaultVisibility(low.resolvedFeatures)

	for _, lm := range low.allMessages {
		if lm.isSyntheticMap {
			lm.effectiveVis = descriptorpb.SymbolVisibility_VISIBILITY_LOCAL
			continue
		}
		isNested := lm.parentMsg != nil
		explicitVis := lm.proto.GetVisibility()
		lm.effectiveVis = edition.EffectiveVisibility(explicitVis, isNested, defaultVis)
		if !lm.isGroup {
			if err := edition.CheckStrictNestedMessageExport(lm.fullName, isNested, explicitVis, defaultVis); err != nil {
				cs.addError(low, lm.nameSpan, CodeStrictVisibility, err.Error())
			}
		}
	}

	for _, le := range low.allEnums {
		isNested := le.containingMsg != nil
		explicitVis := le.proto.GetVisibility()
		le.effectiveVis = edition.EffectiveVisibility(explicitVis, isNested, defaultVis)
		parentIsEnumNS := false
		var parentName protoreflect.Name
		if isNested {
			pm := le.containingMsg
			parentName = protoreflect.Name(pm.proto.GetName())
			parentIsEnumNS = edition.IsEnumNamespaceMessage(
				pm.parentMsg == nil,
				pm.effectiveVis,
				pm.proto.GetOptions().GetMessageSetWireFormat(),
				pm.proto.GetReservedRange(),
			)
		}
		if err := edition.CheckStrictNestedEnumExport(le.fullName, parentName, isNested, explicitVis, defaultVis, parentIsEnumNS); err != nil {
			cs.addError(low, le.nameSpan, CodeStrictVisibility, err.Error())
		}
	}
}

func (cs *compilerState) validateCrossFileVisibility(low *loweredFile) {
	checkMsg := func(sp span.Span, target *loweredMessage, usage edition.VisibilityUsage) {
		if target == nil || target.isSyntheticMap || target.file == nil || target.file.lf.Path == low.lf.Path {
			return
		}
		defDefaultVis := edition.EffectiveDefaultVisibility(target.file.resolvedFeatures)
		if err := edition.CheckCrossFileVisibility(
			target.fullName,
			target.file.lf.Path,
			low.lf.Path,
			target.proto.GetVisibility(),
			target.effectiveVis,
			defDefaultVis,
			usage,
		); err != nil {
			cs.addError(low, sp, CodeSymbolVisibility, err.Error())
		}
	}

	checkEnum := func(sp span.Span, target *loweredEnum) {
		if target == nil || target.file == nil || target.file.lf.Path == low.lf.Path {
			return
		}
		defDefaultVis := edition.EffectiveDefaultVisibility(target.file.resolvedFeatures)
		if err := edition.CheckCrossFileVisibility(
			target.fullName,
			target.file.lf.Path,
			low.lf.Path,
			target.proto.GetVisibility(),
			target.effectiveVis,
			defDefaultVis,
			edition.VisibilityUsageType,
		); err != nil {
			cs.addError(low, sp, CodeSymbolVisibility, err.Error())
		}
	}

	for _, lf := range low.allFields {
		if lf.isExtension && lf.extendeeMsg != nil {
			checkMsg(lf.extendeeSpan, lf.extendeeMsg, edition.VisibilityUsageExtendTarget)
		}
		if !lf.isMap {
			if lf.resolvedMsg != nil {
				checkMsg(lf.typeRefSpan, lf.resolvedMsg, edition.VisibilityUsageType)
			}
			if lf.resolvedEnum != nil {
				checkEnum(lf.typeRefSpan, lf.resolvedEnum)
			}
		}
	}
	for _, ls := range low.services {
		for _, meth := range ls.methods {
			if meth.resolvedIn != nil {
				checkMsg(meth.inSpan, meth.resolvedIn, edition.VisibilityUsageType)
			}
			if meth.resolvedOut != nil {
				checkMsg(meth.outSpan, meth.resolvedOut, edition.VisibilityUsageType)
			}
		}
	}
}

func (cs *compilerState) checkFieldJSONNameUniqueness(low *loweredFile, lm *loweredMessage) {
	if lm.proto.GetOptions().GetDeprecatedLegacyJsonFieldConflicts() {
		return
	}
	for _, useCustom := range []bool{false, true} {
		type jsonEntry struct {
			lf       *loweredField
			origName string
			isCustom bool
		}
		seen := make(map[string]jsonEntry, len(lm.fields))
		for _, lf := range lm.fields {
			if lf.proto.GetName() == "" {
				continue
			}
			defJSON := descriptor.DefaultJSONName(lf.proto.GetName())
			origName := defJSON
			isCustom := false
			if useCustom && lf.hasCustomJSON && lf.proto.GetJsonName() != defJSON {
				origName = lf.proto.GetJsonName()
				isCustom = true
			}
			if isCustom && len(origName) >= 2 && origName[0] == '[' && origName[len(origName)-1] == ']' {
				// Already reported in crossLinkField.
				continue
			}
			prev, dup := seen[origName]
			if !dup {
				seen[origName] = jsonEntry{lf: lf, origName: origName, isCustom: isCustom}
				continue
			}
			if useCustom && !isCustom && !prev.isCustom {
				continue
			}
			thisKind := "default"
			if isCustom {
				thisKind = "custom"
			}
			prevKind := "default"
			if prev.isCustom {
				prevKind = "custom"
			}
			msg := fmt.Sprintf(
				"The %s JSON name of field %q (%q) conflicts with the %s JSON name of field %q.",
				thisKind, lf.proto.GetName(), origName, prevKind, prev.lf.proto.GetName(),
			)
			// Record only participating fields whose identifier name (rather than an
			// explicit `[json_name = "..."]` option literal) contributed to origName.
			var labels []diag.Label
			if !isCustom && lf.nameSpan != (span.Span{}) {
				labels = append(labels, diag.Label{File: low.lf.Path, Span: lf.nameSpan, Message: "conflicting field here"})
			}
			if !prev.isCustom && prev.lf.nameSpan != (span.Span{}) && prev.lf.nameSpan != lf.nameSpan {
				labels = append(labels, diag.Label{File: low.lf.Path, Span: prev.lf.nameSpan, Message: "conflicting field here"})
			}
			involvesDefault := !isCustom || !prev.isCustom
			if involvesDefault && !edition.AllowsJSONFormat(lm.resolvedFeatures) {
				cs.addWarning(low, lf.nameSpan, CodeJSONNameConflict, msg, labels...)
			} else {
				cs.addError(low, lf.nameSpan, CodeJSONNameConflict, msg, labels...)
			}
		}
	}
}

func validateDeclarationSymbol(sym string) string {
	if !strings.HasPrefix(sym, ".") {
		return fmt.Sprintf("%q must have a leading dot to indicate the fully-qualified scope.", sym)
	}
	rest := sym[1:]
	if rest == "" {
		return fmt.Sprintf("%q contains invalid identifiers.", sym)
	}
	for seg := range strings.SplitSeq(rest, ".") {
		if !token.IsIdent(seg) {
			return fmt.Sprintf("%q contains invalid identifiers.", sym)
		}
	}
	return ""
}

func (cs *compilerState) validateExtensionRangeDeclarations(low *loweredFile, lm *loweredMessage) {
	seenFullNames := make(map[string]bool)
	for _, lxr := range lm.extRanges {
		ropts := lxr.proto.GetOptions()
		if ropts == nil || len(ropts.GetDeclaration()) == 0 {
			continue
		}
		if ropts.Verification != nil && ropts.GetVerification() == descriptorpb.ExtensionRangeOptions_UNVERIFIED {
			cs.addError(
				low,
				lxr.span,
				CodeExtensionDeclInvalid,
				"Cannot mark the extension range as UNVERIFIED when it has extension(s) declared.",
			)
			return
		}

		seenNums := make(map[int32]bool, len(ropts.GetDeclaration()))
		for _, decl := range ropts.GetDeclaration() {
			dnum := decl.GetNumber()
			if dnum < lxr.proto.GetStart() || dnum >= lxr.proto.GetEnd() {
				cs.addError(low, lxr.span, CodeExtensionDeclInvalid, fmt.Sprintf(
					"Extension declaration number %d is not in the extension range.",
					dnum,
				))
			}
			if seenNums[dnum] {
				cs.addError(low, lxr.span, CodeExtensionDeclInvalid, fmt.Sprintf(
					"Extension declaration number %d is declared multiple times.",
					dnum,
				))
			}
			seenNums[dnum] = true

			hasFN := decl.FullName != nil
			hasType := decl.Type != nil
			if !hasFN || !hasType {
				if hasFN != hasType || !decl.GetReserved() {
					cs.addError(low, lxr.span, CodeExtensionDeclInvalid, fmt.Sprintf(
						"Extension declaration #%d should have both \"full_name\" and \"type\" set.",
						dnum,
					))
				}
				continue
			}

			fn := decl.GetFullName()
			if seenFullNames[fn] {
				cs.addError(low, lxr.span, CodeExtensionDeclInvalid, fmt.Sprintf(
					"Extension field name %q is declared multiple times.",
					fn,
				))
				return
			}
			seenFullNames[fn] = true

			if errStr := validateDeclarationSymbol(fn); errStr != "" {
				cs.addError(low, lxr.span, CodeExtensionDeclInvalid, errStr)
			}
			if !isDeclarationNonMessageType(decl.GetType()) {
				if errStr := validateDeclarationSymbol(decl.GetType()); errStr != "" {
					cs.addError(low, lxr.span, CodeExtensionDeclInvalid, errStr)
				}
			}
		}
	}
}

func (cs *compilerState) validateExtensionFieldDeclaration(low *loweredFile, lf *loweredField, hadErrors bool) {
	extendee := lf.extendeeMsg
	if extendee == nil || !lf.hasValidTag {
		return
	}
	// Standard compiler mode skips declaration enforcement on extendees in
	// google/protobuf/descriptor.proto (and the 9 *Options extendees).
	if descriptor.IsDescriptorOptionExtendee(extendee.fullName) ||
		(extendee.file != nil && extendee.file.lf.Path == "google/protobuf/descriptor.proto") {
		return
	}

	num := lf.proto.GetNumber()
	var matchedRange *loweredExtRange
	for _, lxr := range extendee.extRanges {
		if num >= lxr.proto.GetStart() && num < lxr.proto.GetEnd() {
			matchedRange = lxr
			break
		}
	}
	if matchedRange == nil || matchedRange.proto.Options == nil {
		return
	}
	ropts := matchedRange.proto.GetOptions()

	for _, decl := range ropts.GetDeclaration() {
		if decl.GetNumber() != num {
			continue
		}
		if decl.GetReserved() {
			cs.addError(low, lf.extendeeSpan, CodeExtensionDeclInvalid, fmt.Sprintf(
				"Cannot use number %d for extension field %s, as it is reserved in the extension declarations for message %s.",
				num, lf.fullName, extendee.fullName,
			))
			return
		}
		if decl.GetType() != "" {
			var actualType string
			if lf.resolvedMsg != nil {
				actualType = "." + string(lf.resolvedMsg.fullName)
			} else if lf.resolvedEnum != nil {
				actualType = "." + string(lf.resolvedEnum.fullName)
			} else if lf.proto.Type != nil {
				actualType = scalarTypeDeclarationName(lf.proto.GetType())
			}
			if !hadErrors || (cs.cfg.resilient && actualType != "") {
				expectedType := decl.GetType()
				if !isDeclarationNonMessageType(expectedType) && !strings.HasPrefix(expectedType, ".") {
					expectedType = "." + expectedType
				}
				if expectedType != actualType {
					cs.addError(low, lf.extendeeSpan, CodeExtensionDeclInvalid, fmt.Sprintf(
						"%q extension field %d is expected to be type %q, not %q.",
						extendee.fullName, num, expectedType, actualType,
					))
				}
			}
		}
		if decl.GetFullName() != "" {
			actualFull := "." + string(lf.fullName)
			if decl.GetFullName() != actualFull {
				cs.addError(low, lf.extendeeSpan, CodeExtensionDeclInvalid, fmt.Sprintf(
					"%q extension field %d is expected to have field name %q, not %q.",
					extendee.fullName, num, decl.GetFullName(), actualFull,
				))
			}
		}
		isRep := lf.proto.GetLabel() == descriptorpb.FieldDescriptorProto_LABEL_REPEATED
		if decl.GetRepeated() != isRep {
			expCard := "optional"
			if decl.GetRepeated() {
				expCard = "repeated"
			}
			cs.addError(low, lf.extendeeSpan, CodeExtensionDeclInvalid, fmt.Sprintf(
				"%q extension field %d is expected to be %s.",
				extendee.fullName, num, expCard,
			))
		}
		return
	}

	if len(ropts.GetDeclaration()) > 0 || ropts.GetVerification() == descriptorpb.ExtensionRangeOptions_DECLARATION {
		cs.addError(low, lf.extendeeSpan, CodeExtensionDeclInvalid, fmt.Sprintf(
			"Missing extension declaration for field %s with number %d in extendee message %s. An extension range must declare for all extension fields if its verification state is DECLARATION or there's any declaration in the range already. Otherwise, consider splitting up the range.",
			lf.fullName, num, extendee.fullName,
		))
	}
}

func (cs *compilerState) validateEnumPostOptions(low *loweredFile, le *loweredEnum) {
	if low.ed.IsEditions() && !edition.IsClosedEnum(le.resolvedFeatures) &&
		len(le.values) > 0 && le.values[0].hasValidNum && le.values[0].proto.GetNumber() != 0 {
		cs.addError(low, le.values[0].numSpan, CodeEnumFirstZero, "The first enum value must be zero for open enums.")
	}

	if !le.proto.GetOptions().GetAllowAlias() {
		seenNums := make(map[int32]*loweredEnumValue, len(le.values))
		for _, ev := range le.values {
			if !ev.hasValidNum {
				continue
			}
			num := ev.proto.GetNumber()
			if prev := seenNums[num]; prev != nil {
				cs.addError(low, ev.numSpan, CodeEnumAliasDuplicate, fmt.Sprintf(
					"%q uses the same enum value as %q. If this is intended, set 'option allow_alias = true;' to the enum definition.",
					ev.proto.GetName(), prev.proto.GetName(),
				))
			} else {
				seenNums[num] = ev
			}
		}
	}

	// Stripped-prefix PascalCase collision check across distinct enum numbers.
	prefix := buildLowerStrippedPrefix(le.proto.GetName())
	byStripped := make(map[string]*loweredEnumValue, len(le.values))
	for _, ev := range le.values {
		if ev.proto.GetName() == "" {
			continue
		}
		evAfter := maybeRemoveEnumPrefix(prefix, ev.proto.GetName())
		stripped := enumValueToPascalCase(evAfter)
		if prev, dup := byStripped[stripped]; dup {
			sameValidNumber := prev.hasValidNum && ev.hasValidNum && prev.proto.GetNumber() == ev.proto.GetNumber()
			if prev.proto.GetName() != ev.proto.GetName() && !sameValidNumber {
				prevAfter := maybeRemoveEnumPrefix(prefix, prev.proto.GetName())
				var labels []diag.Label
				if prev.nameSpan != (span.Span{}) {
					labels = append(labels, diag.Label{File: low.lf.Path, Span: prev.nameSpan, Message: "conflicting enum value here"})
				}
				if (len(evAfter) != len(ev.proto.GetName()) || len(prevAfter) != len(prev.proto.GetName())) && le.nameSpan != (span.Span{}) {
					labels = append(labels, diag.Label{File: low.lf.Path, Span: le.nameSpan, Message: "enum prefix stripped from enclosing enum"})
				}
				msg := fmt.Sprintf(
					"Enum name %s has the same name as %s if you ignore case and strip out the enum name prefix (if any). (If you are using allow_alias, please assign the same number to each enum value name.)",
					ev.proto.GetName(), prev.proto.GetName(),
				)
				if low.ed == edition.Proto2 && le.proto.GetOptions().GetDeprecatedLegacyJsonFieldConflicts() {
					cs.addWarning(low, ev.nameSpan, CodeEnumPrefixConflict, msg, labels...)
				} else {
					cs.addError(low, ev.nameSpan, CodeEnumPrefixConflict, msg, labels...)
				}
			}
		} else {
			byStripped[stripped] = ev
		}
	}

	// Validate EnumValueOptions.feature_support & `(pb.enumvalue.json).string`.
	type firstAlias struct {
		ev        *loweredEnumValue
		customStr string
		hasCustom bool
	}
	firstByNum := make(map[int32]firstAlias, len(le.values))
	type jsonValOwner struct {
		ev        *loweredEnumValue
		defaultEv *loweredEnumValue
	}
	byJSONStr := make(map[string]jsonValOwner, len(le.values)*2)

	for _, ev := range le.values {
		if fs := ev.proto.GetOptions().GetFeatureSupport(); fs != nil {
			if err := edition.ValidateFeatureSupport(fs, string(ev.fullName)); err != nil {
				cs.addError(low, ev.nameSpan, CodeFeatureInvalid, err.Error())
			}
		}

		customStr, hasCustomStr, hasCustomExt := cs.extractEnumValueCustomJSON(low, ev.proto.GetOptions())
		if hasCustomExt {
			if strings.IndexByte(customStr, 0) >= 0 {
				cs.addError(low, ev.nameSpan, CodeEnumJSONConflict, "Custom JSON strings cannot contain embedded null characters.")
			}
			trimmedInt := strings.Trim(customStr, " \t\n\r\v\f")
			if trimmedInt != "" && ev.hasValidNum {
				if parsed, err := strconv.ParseInt(trimmedInt, 10, 32); err == nil {
					if int32(parsed) != ev.proto.GetNumber() {
						cs.addError(low, ev.nameSpan, CodeEnumJSONConflict, fmt.Sprintf(
							"Custom JSON string %q parses as integer %d, which does not match the enum value's number %d.",
							customStr, parsed, ev.proto.GetNumber(),
						))
					}
				}
			}
		}

		if le.proto.GetOptions().GetAllowAlias() && ev.hasValidNum {
			if prev, exists := firstByNum[ev.proto.GetNumber()]; exists {
				if prev.hasCustom != hasCustomStr || (hasCustomStr && prev.customStr != customStr) {
					pFmt := "unset"
					if prev.hasCustom {
						pFmt = fmt.Sprintf("%q", prev.customStr)
					}
					cFmt := "unset"
					if hasCustomStr {
						cFmt = fmt.Sprintf("%q", customStr)
					}
					cs.addError(low, ev.nameSpan, CodeEnumJSONConflict, fmt.Sprintf(
						"Alias values for number %d must have the same custom JSON string. %q has %s but primary alias %q has %s.",
						ev.proto.GetNumber(), ev.proto.GetName(), cFmt, prev.ev.proto.GetName(), pFmt,
					))
				}
			} else {
				firstByNum[ev.proto.GetNumber()] = firstAlias{ev: ev, customStr: customStr, hasCustom: hasCustomStr}
			}
		}

		checkJSONSlot := func(s string, isCustom bool) {
			if !isCustom && s == "" {
				return
			}
			if existing, dup := byJSONStr[s]; dup {
				sameValidNumber := existing.ev.hasValidNum && ev.hasValidNum && existing.ev.proto.GetNumber() == ev.proto.GetNumber()
				if existing.ev != ev && !sameValidNumber {
					curType := "Default"
					if isCustom {
						curType = "Custom"
					}
					confType := "custom"
					if existing.ev.proto.GetName() == s {
						confType = "default"
					}
					// Record only participating enum values whose identifier name
					// (rather than a custom `(pb.enumvalue.json).string` option) matched s.
					var labels []diag.Label
					if (!isCustom || ev.proto.GetName() == s) && ev.nameSpan != (span.Span{}) {
						labels = append(labels, diag.Label{File: low.lf.Path, Span: ev.nameSpan, Message: "conflicting enum value here"})
					}
					if existing.defaultEv != nil && existing.defaultEv.nameSpan != (span.Span{}) && existing.defaultEv.nameSpan != ev.nameSpan {
						labels = append(labels, diag.Label{File: low.lf.Path, Span: existing.defaultEv.nameSpan, Message: "conflicting enum value here"})
					}
					cs.addError(low, ev.nameSpan, CodeEnumJSONConflict, fmt.Sprintf(
						"%s JSON string %q conflicts with %s JSON string of %q.",
						curType, s, confType, existing.ev.proto.GetName(),
					), labels...)
					return
				}
				if !isCustom && existing.defaultEv == nil {
					existing.defaultEv = ev
					byJSONStr[s] = existing
				}
				return
			}
			owner := jsonValOwner{ev: ev}
			if !isCustom {
				owner.defaultEv = ev
			}
			byJSONStr[s] = owner
		}

		checkJSONSlot(ev.proto.GetName(), false)
		if hasCustomExt {
			checkJSONSlot(customStr, true)
		}
	}
}

func (cs *compilerState) extractEnumValueCustomJSON(low *loweredFile, vopts *descriptorpb.EnumValueOptions) (strVal string, hasString bool, hasExt bool) {
	if vopts == nil {
		return "", false, false
	}
	dynMsg, ok := cs.hydrateOptionsToDynamicForFile(low, vopts)
	if !ok {
		return "", false, false
	}
	xd := cs.lookupExtensionDescriptorInClosure(low, enumValueJSONExtensionFull)
	if xd == nil {
		return "", false, false
	}
	xtDesc := descriptor.NewExtensionType(xd).TypeDescriptor()
	if xtDesc.ContainingMessage() == nil ||
		xtDesc.ContainingMessage().FullName() != dynMsg.Descriptor().FullName() ||
		xtDesc.IsList() || xtDesc.IsMap() ||
		xtDesc.Message() == nil {
		return "", false, false
	}
	if !dynMsg.Has(xtDesc) {
		return "", false, false
	}
	sub := dynMsg.Get(xtDesc).Message()
	strFD := sub.Descriptor().Fields().ByNumber(enumValueJSONStringFieldNo)
	if strFD == nil || strFD.IsList() || strFD.IsMap() || strFD.Kind() != protoreflect.StringKind || !sub.Has(strFD) {
		return "", false, true
	}
	return sub.Get(strFD).String(), true, true
}

func buildLowerStrippedPrefix(enumName string) string {
	var b strings.Builder
	b.Grow(len(enumName))
	for i := 0; i < len(enumName); i++ {
		c := enumName[i]
		if c == '_' {
			continue
		}
		if c >= 'A' && c <= 'Z' {
			c += 'a' - 'A'
		}
		b.WriteByte(c)
	}
	return b.String()
}

func maybeRemoveEnumPrefix(lowerPrefix string, valName string) string {
	i, j := 0, 0
	for i < len(valName) && j < len(lowerPrefix) {
		c := valName[i]
		i++
		if c == '_' {
			continue
		}
		if c >= 'A' && c <= 'Z' {
			c += 'a' - 'A'
		}
		if c != lowerPrefix[j] {
			return valName
		}
		j++
	}
	if j < len(lowerPrefix) {
		return valName
	}
	for i < len(valName) && valName[i] == '_' {
		i++
	}
	if i == len(valName) {
		return valName
	}
	return valName[i:]
}

func enumValueToPascalCase(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	nextUpper := true
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c == '_' {
			nextUpper = true
			continue
		}
		if nextUpper {
			if c >= 'a' && c <= 'z' {
				c -= 'a' - 'A'
			}
			b.WriteByte(c)
			nextUpper = false
		} else {
			if c >= 'A' && c <= 'Z' {
				c += 'a' - 'A'
			}
			b.WriteByte(c)
		}
	}
	return b.String()
}

func (cs *compilerState) validateFieldPostOptions(low *loweredFile, lf *loweredField, hadErrorsBeforePost bool) {
	fopts := lf.proto.GetOptions()
	isRep := lf.proto.GetLabel() == descriptorpb.FieldDescriptorProto_LABEL_REPEATED
	isReq := lf.proto.GetLabel() == descriptorpb.FieldDescriptorProto_LABEL_REQUIRED ||
		(low.ed.IsEditions() && edition.IsLegacyRequired(lf.resolvedFeatures))
	isDelimited := lf.isGroup ||
		(low.ed.IsEditions() && lf.resolvedMsg != nil && !lf.isMap && !lf.isMapEntryPart && !lf.resolvedMsg.isSyntheticMap && edition.IsDelimitedEncoding(lf.resolvedFeatures))
	isMsgOrGroup := lf.resolvedMsg != nil || lf.isGroup || (lf.proto.Type != nil && (lf.proto.GetType() == descriptorpb.FieldDescriptorProto_TYPE_MESSAGE || lf.proto.GetType() == descriptorpb.FieldDescriptorProto_TYPE_GROUP))
	hasPresence := !isRep && (lf.isExtension || isMsgOrGroup || lf.proto.OneofIndex != nil || edition.HasExplicitPresence(lf.resolvedFeatures))

	// Validate FieldOptions.feature_support definition consistency (and enum values if enum-typed).
	if fopts != nil && fopts.FeatureSupport != nil && !lf.isMapEntryPart {
		if err := edition.ValidateFeatureSupport(fopts.FeatureSupport, string(lf.fullName)); err != nil {
			cs.addError(low, lf.nameSpan, CodeFeatureInvalid, err.Error())
		} else if lf.resolvedEnum != nil {
			enumFile := ""
			if lf.resolvedEnum.file != nil && lf.resolvedEnum.file.lf != nil {
				enumFile = lf.resolvedEnum.file.lf.Path
			}
			if ed := cs.lookupEnumDescriptorInFile(enumFile, lf.resolvedEnum.fullName); ed != nil {
				vals := ed.Values()
				for i := range vals.Len() {
					if err := edition.ValidateEnumValueFeatureSupport(fopts.FeatureSupport, vals.Get(i), string(lf.fullName)); err != nil {
						cs.addError(low, lf.nameSpan, CodeFeatureInvalid, err.Error())
						break
					}
				}
			}
		}
	}

	// Validate FieldOptions.jstype against 64-bit integer field types.
	if fopts != nil && fopts.GetJstype() != descriptorpb.FieldOptions_JS_NORMAL && lf.proto.Type != nil {
		jst := fopts.GetJstype()
		switch lf.proto.GetType() {
		case descriptorpb.FieldDescriptorProto_TYPE_INT64,
			descriptorpb.FieldDescriptorProto_TYPE_UINT64,
			descriptorpb.FieldDescriptorProto_TYPE_SINT64,
			descriptorpb.FieldDescriptorProto_TYPE_FIXED64,
			descriptorpb.FieldDescriptorProto_TYPE_SFIXED64:
			if jst != descriptorpb.FieldOptions_JS_STRING && jst != descriptorpb.FieldOptions_JS_NUMBER {
				cs.addError(low, lf.typeRefSpan, CodeOptionType, fmt.Sprintf(
					"Illegal jstype for int64, uint64, sint64, fixed64 or sfixed64 field: %s",
					jst.String(),
				))
			}
		default:
			cs.addError(low, lf.typeRefSpan, CodeOptionType, "jstype is only allowed on int64, uint64, sint64, fixed64 or sfixed64 fields.")
		}
	}

	// Proto3 closed-enum-in-message-field restriction.
	if low.ed == edition.Proto3 && !lf.isExtension && lf.containingMsg != nil && lf.resolvedEnum != nil &&
		edition.IsClosedEnum(lf.resolvedEnum.resolvedFeatures) {
		cs.addError(low, lf.typeRefSpan, CodeProto3Restriction, fmt.Sprintf(
			"Enum type %q is not an open enum, but is used in %q which is a proto3 message type.",
			lf.resolvedEnum.fullName, lf.containingMsg.fullName,
		))
	}

	// Editions field feature constraints.
	if low.ed.IsEditions() {
		if fopts != nil && fopts.Packed != nil {
			cs.addError(
				low,
				lf.nameSpan,
				CodeFeatureInvalid,
				"Field option packed is not allowed under editions.  Use the repeated_field_encoding feature to control this behavior.",
			)
		}
		if !isRep && !hasPresence {
			if lf.hasDefaultElem {
				cs.addError(low, lf.defaultSpan, CodeDefaultInvalid, "Implicit presence fields can't specify defaults.")
			}
			if lf.resolvedEnum != nil && edition.IsClosedEnum(lf.resolvedEnum.resolvedFeatures) {
				cs.addError(low, lf.typeRefSpan, CodeEnumClosedImplicit, "Implicit presence enum fields must always be open.")
			}
		}
		if lf.isExtension && isReq {
			cs.addError(low, lf.nameSpan, CodeExtensionConstraint, "Extensions can't be required.")
		}

		// Explicitly authored field feature applicability checks (skipped on
		// generated MapEntry `key` / `value` fields).
		if !lf.isMapEntryPart && lf.authoredFeatures != nil {
			af := lf.authoredFeatures
			if af.FieldPresence != nil {
				switch {
				case lf.proto.OneofIndex != nil:
					cs.addError(low, lf.nameSpan, CodeFeatureInvalid, "Oneof fields can't specify field presence.")
				case isRep:
					cs.addError(low, lf.nameSpan, CodeFeatureInvalid, "Repeated fields can't specify field presence.")
				case lf.isExtension && af.GetFieldPresence() != descriptorpb.FeatureSet_LEGACY_REQUIRED:
					cs.addError(low, lf.nameSpan, CodeFeatureInvalid, "Extensions can't specify field presence.")
				case isMsgOrGroup && af.GetFieldPresence() == descriptorpb.FeatureSet_IMPLICIT:
					cs.addError(low, lf.nameSpan, CodeFeatureInvalid, "Message fields can't specify implicit presence.")
				}
			}
			if !isRep && af.RepeatedFieldEncoding != nil {
				cs.addError(low, lf.nameSpan, CodeFeatureInvalid, "Only repeated fields can specify repeated field encoding.")
			}
			if !isStringOrStringMapField(lf) && af.Utf8Validation != nil {
				cs.addError(low, lf.nameSpan, CodeFeatureInvalid, "Only string fields can specify utf8 validation.")
			}
			if !isPackableField(lf) && af.GetRepeatedFieldEncoding() == descriptorpb.FeatureSet_PACKED {
				cs.addError(low, lf.nameSpan, CodeFeatureInvalid, "Only repeated primitive fields can specify PACKED repeated field encoding.")
			}
			if (!isMsgOrGroup || lf.isMap) && af.MessageEncoding != nil {
				cs.addError(low, lf.nameSpan, CodeFeatureInvalid, "Only message fields can specify message encoding.")
			}
		}
	}

	if low.ed.IsEditions() && low.ed >= edition.Edition2024 && fopts != nil && fopts.Ctype != nil {
		cs.addError(
			low,
			lf.nameSpan,
			CodeFeatureInvalid,
			"ctype option is not allowed under edition 2024 and beyond. Use the feature string_type = VIEW|CORD|STRING|... instead.",
		)
	}

	if fopts != nil && (fopts.GetLazy() || fopts.GetUnverifiedLazy()) {
		if !isMsgOrGroup || isDelimited {
			cs.addError(low, lf.nameSpan, CodeOptionType, "[lazy = true] can only be specified for submessage fields.")
		}
		if fopts.GetUnverifiedLazy() && lf.isExtension {
			cs.addError(low, lf.nameSpan, CodeExtensionConstraint, "Extensions cannot be marked as unverified_lazy.")
		}
	}

	if !low.ed.IsEditions() && fopts != nil && fopts.GetPacked() && !isPackableField(lf) {
		cs.addError(low, lf.nameSpan, CodeOptionType, "[packed = true] can only be specified for repeated primitive fields.")
	}

	if lf.isGroup && lf.resolvedMsg != nil && lf.resolvedMsg.isSyntheticMap {
		cs.addError(
			low,
			lf.typeRefSpan,
			CodeGroupUnsupported,
			"Groups cannot be map entries. Use a regular message field with map<KeyType, ValueType> syntax instead.",
		)
	}

	// Extension-specific post-option checks: MessageSet extension shape,
	// LITE_RUNTIME extendee, and ExtensionRangeOptions.declaration Phase B.
	if lf.isExtension && lf.extendeeMsg != nil {
		if lf.extendeeMsg.proto.GetOptions().GetMessageSetWireFormat() {
			if isReq || isRep || !isMsgOrGroup || isDelimited {
				cs.addError(low, lf.typeRefSpan, CodeMessageSetInvalid, "Extensions of MessageSets must be optional messages.")
			}
		}
		if isLiteFile(low) && lf.extendeeMsg.file != nil && !isLiteFile(lf.extendeeMsg.file) {
			cs.addError(
				low,
				lf.extendeeSpan,
				CodeLiteImport,
				"Extensions to non-lite types can only be declared in non-lite files.  Note that you cannot extend a non-lite type to contain a lite type, but the reverse is allowed.",
			)
		}
		cs.validateExtensionFieldDeclaration(low, lf, hadErrorsBeforePost)
	}
}

func (cs *compilerState) hydrateOptionsToDynamic(optsMsg proto.Message) (protoreflect.Message, bool) {
	return cs.hydrateOptionsToDynamicForFile(nil, optsMsg)
}

func (cs *compilerState) hydrateOptionsToDynamicForFile(low *loweredFile, optsMsg proto.Message) (protoreflect.Message, bool) {
	if optsMsg == nil {
		return nil, false
	}
	md := cs.lookupOptionsMessageDescriptorForFile(low, optsMsg)
	if md == nil {
		return nil, false
	}
	wire, err := proto.MarshalOptions{AllowPartial: true, Deterministic: true}.Marshal(optsMsg)
	if err != nil || len(wire) == 0 {
		return nil, false
	}
	dyn := dynamicpb.NewMessage(md)
	res := cs.extResolverForFile(low)
	uopts := proto.UnmarshalOptions{
		AllowPartial: true,
		Resolver:     res,
	}
	if err := uopts.Unmarshal(wire, dyn); err != nil {
		dyn = dynamicpb.NewMessage(md)
		descriptor.UnmarshalResilient(wire, dyn, res)
	}
	return dyn, true
}

func optionTargetTypeName(t descriptorpb.FieldOptions_OptionTargetType) string {
	switch t {
	case descriptorpb.FieldOptions_TARGET_TYPE_FILE:
		return "file"
	case descriptorpb.FieldOptions_TARGET_TYPE_EXTENSION_RANGE:
		return "extension range"
	case descriptorpb.FieldOptions_TARGET_TYPE_MESSAGE:
		return "message"
	case descriptorpb.FieldOptions_TARGET_TYPE_FIELD:
		return "field"
	case descriptorpb.FieldOptions_TARGET_TYPE_ONEOF:
		return "oneof"
	case descriptorpb.FieldOptions_TARGET_TYPE_ENUM:
		return "enum"
	case descriptorpb.FieldOptions_TARGET_TYPE_ENUM_ENTRY:
		return "enum entry"
	case descriptorpb.FieldOptions_TARGET_TYPE_SERVICE:
		return "service"
	case descriptorpb.FieldOptions_TARGET_TYPE_METHOD:
		return "method"
	default:
		return "unknown"
	}
}

func (cs *compilerState) validateOptionTargetsAndLifetimes(low *loweredFile) {
	for _, site := range low.optionSites {
		if site == nil || site.optionsMsg == nil || site.isMapEntry {
			continue
		}
		dyn, ok := cs.hydrateOptionsToDynamicForFile(low, site.optionsMsg)
		if !ok {
			continue
		}
		var siteSpan span.Span
		if len(site.entries) > 0 {
			siteSpan = site.entries[0].nameView.Node().Span()
		}
		if low.lf.IsDirectInput {
			cs.validateTargetConstraintsRecursive(low, siteSpan, dyn, site.targetType)
		}
		dynForLifetime := dyn
		if overwrittenFS := low.pass2OverwrittenFeatures[site]; overwrittenFS != nil {
			restoredFS := optionSiteFeatures(site)
			setOptionSiteFeatures(site, overwrittenFS)
			if hydrated, hOK := cs.hydrateOptionsToDynamicForFile(low, site.optionsMsg); hOK {
				dynForLifetime = hydrated
			}
			setOptionSiteFeatures(site, restoredFS)
		}
		cs.validateOptionLifetimesRecursive(low, siteSpan, dynForLifetime)
	}
}

func sortedPopulatedFields(m protoreflect.Message) []protoreflect.FieldDescriptor {
	var fields []protoreflect.FieldDescriptor
	m.Range(func(fd protoreflect.FieldDescriptor, _ protoreflect.Value) bool {
		fields = append(fields, fd)
		return true
	})
	slices.SortFunc(fields, func(a, b protoreflect.FieldDescriptor) int {
		return cmp.Compare(a.Number(), b.Number())
	})
	return fields
}

func sortedMapKeys(keyKind protoreflect.Kind, mv protoreflect.Map) []protoreflect.MapKey {
	keys := make([]protoreflect.MapKey, 0, mv.Len())
	mv.Range(func(k protoreflect.MapKey, _ protoreflect.Value) bool {
		keys = append(keys, k)
		return true
	})
	slices.SortFunc(keys, func(a, b protoreflect.MapKey) int {
		return descriptor.CompareMapKeys(keyKind, a, b)
	})
	return keys
}

func (cs *compilerState) validateTargetConstraintsRecursive(
	low *loweredFile,
	sp span.Span,
	m protoreflect.Message,
	targetType descriptorpb.FieldOptions_OptionTargetType,
) {
	for _, fd := range sortedPopulatedFields(m) {
		fopts, _ := fd.Options().(*descriptorpb.FieldOptions)
		if fopts != nil && len(fopts.GetTargets()) > 0 && !slices.Contains(fopts.GetTargets(), targetType) {
			cs.addError(low, sp, CodeOptionTarget, fmt.Sprintf(
				"Option %s cannot be set on an entity of type `%s`.",
				fd.FullName(), optionTargetTypeName(targetType),
			))
		}
		if fd.Kind() != protoreflect.MessageKind {
			continue
		}
		if fd.IsMap() {
			if fd.MapValue().Kind() == protoreflect.MessageKind {
				mv := m.Get(fd).Map()
				for _, k := range sortedMapKeys(fd.MapKey().Kind(), mv) {
					cs.validateTargetConstraintsRecursive(low, sp, mv.Get(k).Message(), targetType)
				}
			}
		} else if fd.IsList() {
			lst := m.Get(fd).List()
			for i := range lst.Len() {
				cs.validateTargetConstraintsRecursive(low, sp, lst.Get(i).Message(), targetType)
			}
		} else {
			cs.validateTargetConstraintsRecursive(low, sp, m.Get(fd).Message(), targetType)
		}
	}
}

func (cs *compilerState) validateOptionLifetimesRecursive(
	low *loweredFile,
	sp span.Span,
	m protoreflect.Message,
) {
	for _, fd := range sortedPopulatedFields(m) {
		if fd.Kind() == protoreflect.MessageKind || fd.Kind() == protoreflect.GroupKind {
			if fd.IsMap() {
				mv := m.Get(fd).Map()
				valFD := fd.MapValue()
				keyKind := fd.MapKey().Kind()
				switch valFD.Kind() {
				case protoreflect.MessageKind:
					for _, k := range sortedMapKeys(keyKind, mv) {
						cs.validateOptionLifetimesRecursive(low, sp, mv.Get(k).Message())
					}
				case protoreflect.EnumKind:
					if ed := valFD.Enum(); ed != nil {
						for _, k := range sortedMapKeys(keyKind, mv) {
							if ev := ed.Values().ByNumber(mv.Get(k).Enum()); ev != nil {
								vopts, _ := ev.Options().(*descriptorpb.EnumValueOptions)
								cs.checkSingleLifetime(low, sp, string(ev.FullName()), vopts.GetFeatureSupport())
							}
						}
					}
				}
			} else if fd.IsList() {
				lst := m.Get(fd).List()
				for i := range lst.Len() {
					cs.validateOptionLifetimesRecursive(low, sp, lst.Get(i).Message())
				}
			} else {
				cs.validateOptionLifetimesRecursive(low, sp, m.Get(fd).Message())
			}
		}

		if fd.Kind() == protoreflect.EnumKind && fd.Enum() != nil {
			ed := fd.Enum()
			if fd.IsList() {
				lst := m.Get(fd).List()
				for i := range lst.Len() {
					if ev := ed.Values().ByNumber(lst.Get(i).Enum()); ev != nil {
						vopts, _ := ev.Options().(*descriptorpb.EnumValueOptions)
						cs.checkSingleLifetime(low, sp, string(ev.FullName()), vopts.GetFeatureSupport())
					}
				}
			} else {
				if ev := ed.Values().ByNumber(m.Get(fd).Enum()); ev != nil {
					vopts, _ := ev.Options().(*descriptorpb.EnumValueOptions)
					cs.checkSingleLifetime(low, sp, string(ev.FullName()), vopts.GetFeatureSupport())
				}
			}
		}

		fopts, _ := fd.Options().(*descriptorpb.FieldOptions)
		if fopts != nil {
			cs.checkSingleLifetime(low, sp, string(fd.FullName()), fopts.GetFeatureSupport())
		}
	}
}

func (cs *compilerState) checkSingleLifetime(
	low *loweredFile,
	sp span.Span,
	fullName string,
	fs *descriptorpb.FieldOptions_FeatureSupport,
) {
	if fs == nil {
		return
	}
	if fs.EditionIntroduced != nil {
		intro := edition.FromProto(fs.GetEditionIntroduced())
		if low.ed < intro {
			cs.addError(low, sp, CodeFeatureLifecycle, fmt.Sprintf(
				"%s wasn't introduced until edition %s and can't be used in edition %s",
				fullName, intro.ShortName(), low.ed.ShortName(),
			))
		}
	}
	if fs.EditionRemoved != nil {
		rem := edition.FromProto(fs.GetEditionRemoved())
		if low.ed >= rem {
			suffix := ""
			if fs.RemovalError != nil {
				suffix = ": " + fs.GetRemovalError()
			}
			cs.addError(low, sp, CodeFeatureLifecycle, fmt.Sprintf(
				"%s has been removed in edition %s%s",
				fullName, rem.ShortName(), suffix,
			))
			return
		}
	}
	if fs.EditionDeprecated != nil {
		dep := edition.FromProto(fs.GetEditionDeprecated())
		if low.ed >= dep && low.lf.IsDirectInput {
			cs.addWarning(low, sp, CodeFeatureLifecycle, fmt.Sprintf(
				"%s has been deprecated in edition %s: %s",
				fullName, dep.ShortName(), fs.GetDeprecationWarning(),
			))
		}
	}
}

func (cs *compilerState) validateOptionImportsDebugRedact(low *loweredFile) {
	if !low.lf.IsDirectInput {
		return
	}
	for _, odep := range low.fdp.GetOptionDependency() {
		depLow := cs.filesByPath[odep]
		if depLow == nil {
			continue
		}
		if extName := findDebugRedactOptionExtension(depLow); extName != "" {
			cs.addError(low, low.importSpans[odep], CodeDebugRedactOptionDep, fmt.Sprintf(
				"Option dependency %s contains a custom option %s marked debug_redact, which is used to mark fields that need to be redacted in debug string APIs. Switch to a regular import or remove the debug_redact annotation to avoid potentially leaking sensitive data.",
				odep, extName,
			))
			return
		}
	}
}

func findDebugRedactOptionExtension(depLow *loweredFile) string {
	visited := make(map[*loweredMessage]bool)
	var marked string
	for _, lf := range depLow.extensions {
		if fieldHasEnumDebugRedact(lf, visited) {
			marked = string(lf.fullName)
		}
	}
	return marked
}

func fieldHasEnumDebugRedact(lf *loweredField, visited map[*loweredMessage]bool) bool {
	if lf == nil {
		return false
	}
	// Note: FieldOptions.debug_redact directly on a field does NOT trigger this
	// check; only EnumValueOptions.debug_redact reachable from an extension's
	// enum type or regular submessage fields' enum types does!
	if lf.resolvedEnum != nil {
		for _, ev := range lf.resolvedEnum.values {
			if ev.proto.GetOptions().GetDebugRedact() {
				return true
			}
		}
	}
	if lf.resolvedMsg != nil {
		return msgHasEnumDebugRedact(lf.resolvedMsg, visited)
	}
	return false
}

func msgHasEnumDebugRedact(lm *loweredMessage, visited map[*loweredMessage]bool) bool {
	if res, seen := visited[lm]; seen {
		return res
	}
	visited[lm] = false
	for _, fld := range lm.fields {
		if fieldHasEnumDebugRedact(fld, visited) {
			visited[lm] = true
			return true
		}
	}
	return false
}

func hasStyleAtLeast(fs *descriptorpb.FeatureSet, target descriptorpb.FeatureSet_EnforceNamingStyle) bool {
	s := edition.EffectiveNamingStyle(fs)
	return s != descriptorpb.FeatureSet_STYLE_LEGACY && s >= target
}

func badStyleUnderscores(name string) bool {
	if len(name) == 0 {
		return false
	}
	if name[0] == '_' || name[len(name)-1] == '_' {
		return true
	}
	for i := 1; i < len(name); i++ {
		if name[i-1] == '_' {
			c := name[i]
			if !((c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z')) {
				return true
			}
		}
	}
	return false
}

func checkTitleCaseReason(name string) string {
	if name == "" {
		return "is empty"
	}
	for i := 0; i < len(name); i++ {
		c := name[i]
		if !((c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9')) {
			return "should be TitleCase"
		}
	}
	if name[0] < 'A' || name[0] > 'Z' {
		return "should begin with a capital letter"
	}
	return ""
}

func checkLowerSnakeCaseReason(name string, allowDots bool) string {
	if name == "" {
		return "is empty"
	}
	for i := 0; i < len(name); i++ {
		c := name[i]
		if (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '_' || (allowDots && c == '.') {
			continue
		}
		return "should be lower_snake_case"
	}
	if name[0] < 'a' || name[0] > 'z' {
		return "should begin with a lower case letter"
	}
	if badStyleUnderscores(name) {
		return "contains style violating underscores"
	}
	return ""
}

func checkUpperSnakeCaseReason(name string) string {
	if name == "" {
		return "is empty"
	}
	for i := 0; i < len(name); i++ {
		c := name[i]
		if (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_' {
			continue
		}
		return "should be UPPER_SNAKE_CASE"
	}
	if name[0] < 'A' || name[0] > 'Z' {
		return "should begin with an upper case letter"
	}
	if badStyleUnderscores(name) {
		return "contains style violating underscores"
	}
	return ""
}

const (
	style2024OptOutSuffix  = " (features.enforce_naming_style = STYLE_LEGACY can be used to opt out of this check)"
	style2026OptOutSuffix  = " (features.enforce_naming_style = STYLE2024 can be used to opt out of this check)"
	limits2026OptOutSuffix = " (features.enforce_proto_limits = LEGACY_NO_EXPLICIT_LIMITS can be used to opt out of this check)"
)

type styleSiblingLoc struct {
	file string
	span span.Span
}

func (cs *compilerState) validateNamingStyles(low *loweredFile) {
	if pkg := low.fdp.GetPackage(); pkg != "" && hasStyleAtLeast(low.resolvedFeatures, descriptorpb.FeatureSet_STYLE2024) {
		if reason := checkLowerSnakeCaseReason(pkg, true); reason != "" {
			cs.addError(low, low.pkgSpan, CodeNamingStyle, fmt.Sprintf("Package name %s %s%s", pkg, reason, style2024OptOutSuffix))
		}
	}

	memberNamesByMsg := make(map[*loweredMessage]map[string]styleSiblingLoc)
	siblingNamesFor := func(container *loweredMessage) map[string]styleSiblingLoc {
		if container == nil {
			return nil
		}
		if names, ok := memberNamesByMsg[container]; ok {
			return names
		}
		var containerFile string
		if container.file != nil && container.file.lf != nil {
			containerFile = container.file.lf.Path
		}
		names := make(map[string]styleSiblingLoc, len(container.fields)+container.realOneofCount)
		for _, fld := range container.fields {
			if fn := fld.proto.GetName(); fn != "" {
				if _, exists := names[fn]; !exists {
					names[fn] = styleSiblingLoc{file: containerFile, span: fld.nameSpan}
				}
			}
		}
		oneofs := container.proto.GetOneofDecl()
		for i := 0; i < container.realOneofCount && i < len(oneofs); i++ {
			if on := oneofs[i].GetName(); on != "" {
				var oSpan span.Span
				if i < len(container.oneofNameSpans) {
					oSpan = container.oneofNameSpans[i]
				}
				if _, exists := names[on]; !exists {
					names[on] = styleSiblingLoc{file: containerFile, span: oSpan}
				}
			}
		}
		memberNamesByMsg[container] = names
		return names
	}

	for _, lm := range low.allMessages {
		if lm.isSyntheticMap {
			continue
		}
		if mName := lm.proto.GetName(); mName != "" && hasStyleAtLeast(lm.resolvedFeatures, descriptorpb.FeatureSet_STYLE2024) {
			if reason := checkTitleCaseReason(mName); reason != "" {
				cs.addError(low, lm.nameSpan, CodeNamingStyle, fmt.Sprintf("Message name %s %s%s", mName, reason, style2024OptOutSuffix))
			}
		}

		// Real oneofs on lm.
		for oidx := 0; oidx < lm.realOneofCount && oidx < len(lm.oneofResolved); oidx++ {
			ofs := lm.oneofResolved[oidx]
			if !hasStyleAtLeast(ofs, descriptorpb.FeatureSet_STYLE2024) {
				continue
			}
			oName := lm.proto.GetOneofDecl()[oidx].GetName()
			if oName == "" {
				continue
			}
			oSpan := lm.nameSpan
			if oidx < len(lm.oneofNameSpans) {
				oSpan = lm.oneofNameSpans[oidx]
			}
			if reason := checkLowerSnakeCaseReason(oName, false); reason != "" {
				cs.addError(low, oSpan, CodeNamingStyle, fmt.Sprintf("Oneof name %s %s%s", oName, reason, style2024OptOutSuffix))
			}
			if hasStyleAtLeast(ofs, edition.Style2026) {
				cs.checkStyle2026AccessorCollision(low, oSpan, "Oneof", oName, siblingNamesFor(lm))
			}
		}
	}

	for _, lf := range low.allFields {
		if lf.isMapEntryPart {
			continue
		}
		if !hasStyleAtLeast(lf.resolvedFeatures, descriptorpb.FeatureSet_STYLE2024) {
			continue
		}
		fName := lf.proto.GetName()
		if fName == "" {
			continue
		}
		if reason := checkLowerSnakeCaseReason(fName, false); reason != "" {
			cs.addError(low, lf.nameSpan, CodeNamingStyle, fmt.Sprintf("Field name %s %s%s", fName, reason, style2024OptOutSuffix))
		}
		if hasStyleAtLeast(lf.resolvedFeatures, edition.Style2026) {
			container := lf.containingMsg
			if lf.isExtension {
				container = lf.extendeeMsg
			}
			cs.checkStyle2026AccessorCollision(low, lf.nameSpan, "Field", fName, siblingNamesFor(container))
		}
	}

	for _, le := range low.allEnums {
		if eName := le.proto.GetName(); eName != "" && hasStyleAtLeast(le.resolvedFeatures, descriptorpb.FeatureSet_STYLE2024) {
			if reason := checkTitleCaseReason(eName); reason != "" {
				cs.addError(low, le.nameSpan, CodeNamingStyle, fmt.Sprintf("Enum name %s %s%s", eName, reason, style2024OptOutSuffix))
			}
		}
		for _, ev := range le.values {
			if evName := ev.proto.GetName(); evName != "" && hasStyleAtLeast(ev.resolvedFeatures, descriptorpb.FeatureSet_STYLE2024) {
				if reason := checkUpperSnakeCaseReason(evName); reason != "" {
					cs.addError(low, ev.nameSpan, CodeNamingStyle, fmt.Sprintf("Enum value name %s %s%s", evName, reason, style2024OptOutSuffix))
				}
			}
		}
	}

	for _, ls := range low.services {
		if sName := ls.proto.GetName(); sName != "" && hasStyleAtLeast(ls.resolvedFeatures, descriptorpb.FeatureSet_STYLE2024) {
			if reason := checkTitleCaseReason(sName); reason != "" {
				cs.addError(low, ls.nameSpan, CodeNamingStyle, fmt.Sprintf("Service name %s %s%s", sName, reason, style2024OptOutSuffix))
			}
		}
		for _, meth := range ls.methods {
			if methName := meth.proto.GetName(); methName != "" && hasStyleAtLeast(meth.resolvedFeatures, descriptorpb.FeatureSet_STYLE2024) {
				if reason := checkTitleCaseReason(methName); reason != "" {
					cs.addError(low, meth.nameSpan, CodeNamingStyle, fmt.Sprintf("Method name %s %s%s", methName, reason, style2024OptOutSuffix))
				}
			}
		}
	}
}

func (cs *compilerState) checkStyle2026AccessorCollision(
	low *loweredFile,
	sp span.Span,
	entityKind string,
	name string,
	siblingNames map[string]styleSiblingLoc,
) {
	if name == "descriptor" {
		cs.addError(low, sp, CodeNamingStyle, fmt.Sprintf(
			"%s name descriptor should not be named descriptor. This can cause collisions in generated code.%s",
			entityKind, style2026OptOutSuffix,
		))
		return
	}
	if len(siblingNames) == 0 {
		return
	}

	lookupSibling := func(stem string) ([]diag.Label, bool) {
		loc, ok := siblingNames[stem]
		if !ok {
			return nil, false
		}
		if loc.file != "" && loc.span != (span.Span{}) {
			return []diag.Label{{File: loc.file, Span: loc.span, Message: "conflicting sibling here"}}, true
		}
		return nil, true
	}

	for _, pfx := range []string{"has_", "get_", "set_", "clear_"} {
		if stem, ok := strings.CutPrefix(name, pfx); ok {
			if labels, found := lookupSibling(stem); found {
				cs.addError(low, sp, CodeNamingStyle, fmt.Sprintf(
					"%s name %s should not begin with %s if a field named %s exists. This can cause collisions in generated code.%s",
					entityKind, name, pfx, stem, style2026OptOutSuffix,
				), labels...)
				break
			}
		}
	}
	if stem, ok := strings.CutSuffix(name, "_value"); ok {
		if labels, found := lookupSibling(stem); found {
			cs.addError(low, sp, CodeNamingStyle, fmt.Sprintf(
				"%s name %s should not end with _value if a field named %s exists. This can cause collisions in generated code.%s",
				entityKind, name, stem, style2026OptOutSuffix,
			), labels...)
		}
	}
}

func (cs *compilerState) validateProtoLimits(low *loweredFile) {
	for _, lm := range low.allMessages {
		if lm.isSyntheticMap {
			continue
		}
		if edition.EffectiveProtoLimits(lm.resolvedFeatures) == edition.ProtoLimits2026 {
			if len(lm.fields) > protoLimitsMaxFieldsPerMsg {
				cs.addError(low, lm.nameSpan, CodeProtoLimits, fmt.Sprintf(
					"Message name %s should not contain more than %d fields%s",
					lm.proto.GetName(), protoLimitsMaxFieldsPerMsg, limits2026OptOutSuffix,
				))
			}
			if lm.realOneofCount > protoLimitsMaxOneofsPerMsg {
				cs.addError(low, lm.nameSpan, CodeProtoLimits, fmt.Sprintf(
					"Message name %s should not contain more than %d oneofs%s",
					lm.proto.GetName(), protoLimitsMaxOneofsPerMsg, limits2026OptOutSuffix,
				))
			}
		}
		if lm.realOneofCount > 0 {
			counts := make([]int, lm.realOneofCount)
			for _, lf := range lm.fields {
				if lf.proto.OneofIndex != nil {
					idx := int(lf.proto.GetOneofIndex())
					if idx >= 0 && idx < lm.realOneofCount {
						counts[idx]++
					}
				}
			}
			for oidx := 0; oidx < lm.realOneofCount && oidx < len(lm.oneofResolved); oidx++ {
				if edition.EffectiveProtoLimits(lm.oneofResolved[oidx]) == edition.ProtoLimits2026 &&
					counts[oidx] > protoLimitsMaxFieldsPerOneof {
					oSpan := lm.nameSpan
					if oidx < len(lm.oneofNameSpans) {
						oSpan = lm.oneofNameSpans[oidx]
					}
					cs.addError(low, oSpan, CodeProtoLimits, fmt.Sprintf(
						"Oneof name %s should not contain more than %d fields%s",
						lm.proto.GetOneofDecl()[oidx].GetName(), protoLimitsMaxFieldsPerOneof, limits2026OptOutSuffix,
					))
				}
			}
		}
	}

	for _, le := range low.allEnums {
		if edition.EffectiveProtoLimits(le.resolvedFeatures) == edition.ProtoLimits2026 &&
			len(le.values) > protoLimitsMaxValuesPerEnum {
			cs.addError(low, le.nameSpan, CodeProtoLimits, fmt.Sprintf(
				"Enum name %s should not contain more than %d values%s",
				le.proto.GetName(), protoLimitsMaxValuesPerEnum, limits2026OptOutSuffix,
			))
		}
	}
}

func (cs *compilerState) checkUnusedImports(low *loweredFile) {
	pubSet := make(map[int32]bool, len(low.lf.PublicIndices))
	for _, idx := range low.lf.PublicIndices {
		pubSet[idx] = true
	}

	reportUnused := func(dep string) {
		msg := fmt.Sprintf("Import %s is unused.", dep)
		sp := low.importSpans[dep]
		if cs.cfg.strictUnusedImports {
			cs.addError(low, sp, CodeImportUnused, msg)
		} else {
			cs.addWarning(low, sp, CodeImportUnused, msg)
		}
	}

	for i, dep := range low.lf.Dependencies {
		if pubSet[int32(i)] {
			continue
		}
		if depLow := cs.filesByPath[dep]; depLow != nil && len(depLow.lf.PublicIndices) > 0 {
			// Imported files that themselves have `public_dependency` entries
			// are exempt from unused-import warnings!
			continue
		}
		if !cs.syms.IsFileUsed(low.lf.Path, dep) {
			reportUnused(dep)
		}
	}
	for _, odep := range low.lf.OptionDependencies {
		if depLow := cs.filesByPath[odep]; depLow != nil && len(depLow.lf.PublicIndices) > 0 {
			continue
		}
		if !cs.syms.IsFileUsed(low.lf.Path, odep) {
			reportUnused(odep)
		}
	}
}
