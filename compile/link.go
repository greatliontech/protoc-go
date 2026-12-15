// Pass 1.5 resolves cross-file type, extendee, map-entry, and RPC endpoint
// references against the Pass-1 SymbolTable; validates structural enum and
// message tag, reserved, and extension ranges; detects synthesized MapEntry
// name collisions; and evaluates and canonicalizes explicit field defaults.

package compile

import (
	"cmp"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"

	"github.com/greatliontech/protoc-go/cst"
	"github.com/greatliontech/protoc-go/descriptor"
	"github.com/greatliontech/protoc-go/diag"
	"github.com/greatliontech/protoc-go/edition"
	"github.com/greatliontech/protoc-go/span"
	"github.com/greatliontech/protoc-go/syntax"
	"github.com/greatliontech/protoc-go/token"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/descriptorpb"
)

func (cs *compilerState) detectMapConflicts(low *loweredFile, lm *loweredMessage) {
	seenTypes := make(map[string]*loweredMessage, len(lm.nestedMsgs))
	synEntries := make(map[string]*loweredMessage, len(lm.nestedMsgs))
	emittedMsgConflict := false
	for _, nm := range lm.nestedMsgs {
		nmName := nm.proto.GetName()
		if nmName == "" {
			continue
		}
		if nm.isSyntheticMap {
			if _, exists := synEntries[nmName]; !exists {
				synEntries[nmName] = nm
			}
		}
		if prev, dup := seenTypes[nmName]; dup {
			if (prev.isSyntheticMap || nm.isSyntheticMap) && (cs.cfg.resilient || !emittedMsgConflict) {
				emittedMsgConflict = true
				var labels []diag.Label
				if prev.nameSpan != (span.Span{}) {
					labels = append(labels, diag.Label{File: low.lf.Path, Span: prev.nameSpan, Message: "conflicting declaration here"})
				}
				if nm.nameSpan != (span.Span{}) && nm.nameSpan != prev.nameSpan {
					labels = append(labels, diag.Label{File: low.lf.Path, Span: nm.nameSpan, Message: "conflicting declaration here"})
				}
				cs.addError(
					low,
					lm.nameSpan,
					CodeMapEntryConflict,
					fmt.Sprintf("Expanded map entry type %s conflicts with an existing nested message type.", nmName),
					labels...,
				)
			}
		} else {
			seenTypes[nmName] = nm
		}
		if !nm.isSyntheticMap {
			cs.detectMapConflicts(low, nm)
		}
	}

	for _, fld := range lm.fields {
		if entry, ok := synEntries[fld.proto.GetName()]; ok {
			var labels []diag.Label
			if fld.nameSpan != (span.Span{}) {
				labels = append(labels, diag.Label{File: low.lf.Path, Span: fld.nameSpan, Message: "conflicting field here"})
			}
			if entry.nameSpan != (span.Span{}) && entry.nameSpan != fld.nameSpan {
				labels = append(labels, diag.Label{File: low.lf.Path, Span: entry.nameSpan, Message: "map field here"})
			}
			cs.addError(
				low,
				fld.nameSpan,
				CodeMapEntryConflict,
				fmt.Sprintf("Expanded map entry type %s conflicts with an existing field.", entry.proto.GetName()),
				labels...,
			)
		}
	}
	for _, ne := range lm.nestedEnums {
		if entry, ok := synEntries[ne.proto.GetName()]; ok {
			var labels []diag.Label
			if ne.nameSpan != (span.Span{}) {
				labels = append(labels, diag.Label{File: low.lf.Path, Span: ne.nameSpan, Message: "conflicting enum here"})
			}
			if entry.nameSpan != (span.Span{}) && entry.nameSpan != ne.nameSpan {
				labels = append(labels, diag.Label{File: low.lf.Path, Span: entry.nameSpan, Message: "map field here"})
			}
			cs.addError(
				low,
				ne.nameSpan,
				CodeMapEntryConflict,
				fmt.Sprintf("Expanded map entry type %s conflicts with an existing enum type.", entry.proto.GetName()),
				labels...,
			)
		}
	}
	for i, od := range lm.proto.GetOneofDecl() {
		if entry, ok := synEntries[od.GetName()]; ok {
			var labels []diag.Label
			if i < len(lm.oneofNameSpans) && lm.oneofNameSpans[i] != (span.Span{}) {
				labels = append(labels, diag.Label{File: low.lf.Path, Span: lm.oneofNameSpans[i], Message: "conflicting oneof here"})
			}
			if entry.nameSpan != (span.Span{}) {
				labels = append(labels, diag.Label{File: low.lf.Path, Span: entry.nameSpan, Message: "map field here"})
			}
			cs.addError(
				low,
				lm.nameSpan,
				CodeMapEntryConflict,
				fmt.Sprintf("Expanded map entry type %s conflicts with an existing oneof type.", entry.proto.GetName()),
				labels...,
			)
		}
	}
}

func (cs *compilerState) crossLinkAndValidateStructure(low *loweredFile) {
	for _, le := range low.allEnums {
		cs.validateEnumStructure(low, le)
	}
	for _, lm := range low.allMessages {
		if !lm.isSyntheticMap {
			cs.validateMessageStructure(low, lm)
		}
	}
	for _, lf := range low.allFields {
		cs.crossLinkField(low, lf)
	}
	for _, ls := range low.services {
		for _, lm := range ls.methods {
			cs.crossLinkMethod(low, lm)
		}
	}
}

type indexedRange struct {
	lo      int32
	hi      int32
	origIdx int
}

type int32RangeIndex struct {
	items     []indexedRange
	treeMaxHi []int32
}

func buildInt32RangeIndex(items []indexedRange) int32RangeIndex {
	if len(items) == 0 {
		return int32RangeIndex{}
	}
	slices.SortFunc(items, func(a, b indexedRange) int {
		if c := cmp.Compare(a.lo, b.lo); c != 0 {
			return c
		}
		return cmp.Compare(a.origIdx, b.origIdx)
	})
	treeMaxHi := make([]int32, len(items))
	var fill func(l, r int) int32
	fill = func(l, r int) int32 {
		mid := l + (r-l)/2
		m := items[mid].hi
		if l < mid {
			if lm := fill(l, mid-1); lm > m {
				m = lm
			}
		}
		if mid < r {
			if rm := fill(mid+1, r); rm > m {
				m = rm
			}
		}
		treeMaxHi[mid] = m
		return m
	}
	fill(0, len(items)-1)
	return int32RangeIndex{items: items, treeMaxHi: treeMaxHi}
}

// overlaps returns all indexed ranges intersecting closed interval [lo, hi]
// (optionally restricted to origIdx < maxOrigIdx when maxOrigIdx >= 0) in
// ascending original declaration order.
func (idx int32RangeIndex) overlaps(lo, hi int32, maxOrigIdx int) []indexedRange {
	if len(idx.items) == 0 {
		return nil
	}
	var hits []indexedRange
	var search func(l, r int)
	search = func(l, r int) {
		if l > r {
			return
		}
		mid := l + (r-l)/2
		if idx.treeMaxHi[mid] < lo {
			return
		}
		if l < mid {
			search(l, mid-1)
		}
		item := idx.items[mid]
		if item.lo <= hi && item.hi >= lo && (maxOrigIdx < 0 || item.origIdx < maxOrigIdx) {
			hits = append(hits, item)
		}
		if mid < r && item.lo <= hi {
			search(mid+1, r)
		}
	}
	search(0, len(idx.items)-1)
	if len(hits) > 1 {
		slices.SortFunc(hits, func(a, b indexedRange) int {
			return cmp.Compare(a.origIdx, b.origIdx)
		})
	}
	return hits
}

func (cs *compilerState) validateEnumStructure(low *loweredFile, le *loweredEnum) {
	if len(le.values) == 0 {
		cs.addError(low, le.nameSpan, CodeEnumEmpty, "Enums must contain at least one value.")
	} else if low.ed == edition.Proto3 && le.values[0].proto.GetNumber() != 0 {
		cs.addError(low, le.values[0].numSpan, CodeEnumFirstZero, "The first enum value must be zero for open enums.")
	}

	// Validate reserved ranges `[start, end]` inclusive.
	rrs := le.proto.GetReservedRange()
	validEnumRanges := make([]indexedRange, 0, len(rrs))
	for i, r1 := range rrs {
		if i < len(le.resRangeValid) && !le.resRangeValid[i] {
			continue
		}
		if r1.GetStart() <= r1.GetEnd() {
			validEnumRanges = append(validEnumRanges, indexedRange{
				lo:      r1.GetStart(),
				hi:      r1.GetEnd(),
				origIdx: i,
			})
		}
	}
	enumRangeIdx := buildInt32RangeIndex(validEnumRanges)
	for i, r1 := range rrs {
		if i < len(le.resRangeValid) && !le.resRangeValid[i] {
			continue
		}
		sp1 := le.nameSpan
		if i < len(le.resRangeSpans) {
			sp1 = le.resRangeSpans[i]
		}
		if r1.GetStart() > r1.GetEnd() {
			cs.addError(low, sp1, CodeReservedRangeInvalid, "Reserved range end number must be greater than start number.")
			continue
		}
		for _, r2 := range enumRangeIdx.overlaps(r1.GetStart(), r1.GetEnd(), i) {
			cs.addError(low, sp1, CodeReservedRangeOverlap, fmt.Sprintf(
				"Reserved range %d to %d overlaps with already-defined range %d to %d.",
				r1.GetStart(), r1.GetEnd(), r2.lo, r2.hi,
			))
		}
	}

	seenResName := make(map[string]bool, len(le.proto.GetReservedName()))
	for i, rn := range le.proto.GetReservedName() {
		sp := le.nameSpan
		if i < len(le.resNameSpans) {
			sp = le.resNameSpans[i]
		}
		if len(rn) > maxReservedNameBytes {
			cs.addError(low, sp, CodeReservedNameInvalid, "Reserved name exceeds maximum length of 65535 bytes.")
		}
		if seenResName[rn] {
			cs.addError(low, sp, CodeReservedConflict, fmt.Sprintf("Reserved name %q is reserved multiple times.", rn))
		}
		seenResName[rn] = true
	}

	for _, ev := range le.values {
		num := ev.proto.GetNumber()
		name := ev.proto.GetName()
		if name != "" && seenResName[name] {
			cs.addError(low, ev.nameSpan, CodeReservedConflict, fmt.Sprintf("Enum value %q is using reserved name.", name))
		}
		if !ev.hasValidNum {
			continue
		}
		for range enumRangeIdx.overlaps(num, num, -1) {
			cs.addError(low, ev.numSpan, CodeReservedConflict, fmt.Sprintf(
				"Enum value %q uses reserved number %d.", name, num,
			))
		}
	}
}

func (cs *compilerState) validateMessageStructure(low *loweredFile, lm *loweredMessage) {
	if len(lm.fields) > maxFieldsPerMessage {
		cs.addError(low, lm.nameSpan, CodeFieldCountLimit, "Message exceeds maximum field count of 65535.")
	}

	// Reserved ranges `[start, end)` half-open (indexed as closed `[start, end-1]`).
	rrs := lm.proto.GetReservedRange()
	validResRanges := make([]indexedRange, 0, len(rrs))
	for i, r1 := range rrs {
		if i < len(lm.resRangeValid) && !lm.resRangeValid[i] {
			continue
		}
		if r1.GetStart() < r1.GetEnd() {
			validResRanges = append(validResRanges, indexedRange{
				lo:      r1.GetStart(),
				hi:      r1.GetEnd() - 1,
				origIdx: i,
			})
		}
	}
	resRangeIdx := buildInt32RangeIndex(validResRanges)
	for i, r1 := range rrs {
		if i < len(lm.resRangeValid) && !lm.resRangeValid[i] {
			continue
		}
		sp1 := lm.nameSpan
		if i < len(lm.resRangeSpans) {
			sp1 = lm.resRangeSpans[i]
		}
		if r1.GetStart() <= 0 {
			cs.addError(low, sp1, CodeReservedRangeInvalid, "Reserved numbers must be positive integers.")
		}
		if r1.GetStart() >= r1.GetEnd() {
			cs.addError(low, sp1, CodeReservedRangeInvalid, "Reserved range end number must be greater than start number.")
			continue
		}
		for _, r2 := range resRangeIdx.overlaps(r1.GetStart(), r1.GetEnd()-1, i) {
			cs.addError(low, sp1, CodeReservedRangeOverlap, fmt.Sprintf(
				"Reserved range %d to %d overlaps with already-defined range %d to %d.",
				r1.GetStart(), r1.GetEnd()-1, r2.lo, r2.hi,
			))
		}
	}

	seenResName := make(map[string]bool, len(lm.proto.GetReservedName()))
	for i, rn := range lm.proto.GetReservedName() {
		sp := lm.nameSpan
		if i < len(lm.resNameSpans) {
			sp = lm.resNameSpans[i]
		}
		if len(rn) > maxReservedNameBytes {
			cs.addError(low, sp, CodeReservedNameInvalid, "Reserved name exceeds maximum length of 65535 bytes.")
		}
		if seenResName[rn] {
			cs.addError(low, sp, CodeReservedConflict, fmt.Sprintf("Reserved name %q is reserved multiple times.", rn))
		}
		seenResName[rn] = true
	}

	// Extension ranges `[start, end)` half-open (indexed as closed `[start, end-1]`).
	maxExcl := maxNormalRangeExclusive
	if lm.isMessageSetHint {
		maxExcl = maxMessageSetExclusive
	}
	validExtRanges := make([]indexedRange, 0, len(lm.extRanges))
	for i, lxr1 := range lm.extRanges {
		if !lxr1.validSyntax {
			continue
		}
		xr1 := lxr1.proto
		if xr1.GetStart() < xr1.GetEnd() {
			validExtRanges = append(validExtRanges, indexedRange{
				lo:      xr1.GetStart(),
				hi:      xr1.GetEnd() - 1,
				origIdx: i,
			})
		}
	}
	extRangeIdx := buildInt32RangeIndex(validExtRanges)
	for i, lxr1 := range lm.extRanges {
		if !lxr1.validSyntax {
			continue
		}
		xr1 := lxr1.proto
		if xr1.GetStart() <= 0 {
			cs.addError(low, lxr1.span, CodeExtensionRangeInvalid, "Extension numbers must be positive integers.")
		}
		if xr1.GetStart() >= xr1.GetEnd() {
			cs.addError(low, lxr1.span, CodeExtensionRangeInvalid, "Extension range end number must be greater than start number.")
			continue
		}
		if xr1.GetEnd() > maxExcl {
			cs.addError(low, lxr1.span, CodeExtensionRangeInvalid, "Extension numbers cannot be greater than 536870911.")
		}
		for _, r := range resRangeIdx.overlaps(xr1.GetStart(), xr1.GetEnd()-1, -1) {
			cs.addError(low, lxr1.span, CodeExtensionRangeOverlap, fmt.Sprintf(
				"Extension range %d to %d overlaps with reserved range %d to %d.",
				xr1.GetStart(), xr1.GetEnd()-1, r.lo, r.hi,
			))
		}
		for _, xr2 := range extRangeIdx.overlaps(xr1.GetStart(), xr1.GetEnd()-1, i) {
			cs.addError(low, lxr1.span, CodeExtensionRangeOverlap, fmt.Sprintf(
				"Extension range %d to %d overlaps with already-defined range %d to %d.",
				xr1.GetStart(), xr1.GetEnd()-1, xr2.lo, xr2.hi,
			))
		}
	}

	firstByNum := make(map[int32]*loweredField, len(lm.fields))
	for _, lf := range lm.fields {
		num := lf.proto.GetNumber()
		name := lf.proto.GetName()
		if lf.hasValidTag {
			if num <= 0 {
				cs.addError(low, lf.tagSpan, CodeFieldNumberRange, "Field numbers must be positive integers.")
			} else if num > maxNormalFieldNumber {
				cs.addError(low, lf.tagSpan, CodeFieldNumberRange, "Field numbers cannot be greater than 536870911.")
			} else if low.lf.IsDirectInput && num >= reservedImplRangeStart && num <= reservedImplRangeEnd {
				cs.addError(low, lf.tagSpan, CodeFieldNumberReservedImpl, "Field numbers 19000 through 19999 are reserved for the protocol buffer library implementation.")
			}
		}

		if name != "" && seenResName[name] {
			cs.addError(low, lf.nameSpan, CodeReservedConflict, fmt.Sprintf("Field %q uses reserved name.", name))
		}
		if lf.hasValidTag && num > 0 {
			for range resRangeIdx.overlaps(num, num, -1) {
				cs.addError(low, lf.tagSpan, CodeReservedConflict, fmt.Sprintf("Field %q uses reserved number %d.", name, num))
			}
			for _, xr := range extRangeIdx.overlaps(num, num, -1) {
				cs.addError(low, lf.tagSpan, CodeExtensionRangeOverlap, fmt.Sprintf(
					"Extension range %d to %d includes field %q (%d).",
					xr.lo, xr.hi, name, num,
				))
			}
			if prev := firstByNum[num]; prev != nil {
				cs.addError(low, lf.tagSpan, CodeFieldNumberDuplicate, fmt.Sprintf(
					"Field number %d has already been used in %q by field %q.",
					num, lm.fullName, prev.proto.GetName(),
				))
			} else {
				firstByNum[num] = lf
			}
		}

		if low.ed == edition.Proto3 && lf.proto.GetLabel() == descriptorpb.FieldDescriptorProto_LABEL_REQUIRED {
			cs.addError(low, lf.nameSpan, CodeProto3Restriction, "Required fields are not allowed in proto3.")
		}
	}
}

func (cs *compilerState) crossLinkField(low *loweredFile, lf *loweredField) {
	fdp := lf.proto

	// 1. Resolve extension `extendee` (`LookupAll` — unrestricted mode).
	if lf.isExtension {
		rawExt := fdp.GetExtendee()
		res := cs.syms.lookup(low.lf.Path, low.lf.RuntimeDeps, low.lf.OptionDeps, rawExt, lf.lookupAnchor, LookupAll, false)
		switch res.Status {
		case LookupOK:
			if res.Symbol.Kind != SymbolMessage {
				cs.addError(low, lf.extendeeSpan, CodeSymbolNotMessage, fmt.Sprintf("%q is not a message type.", rawExt))
			} else {
				fdp.Extendee = proto.String("." + string(res.Symbol.FullName))
				extendeeMsg := cs.lookupLoweredMessage(res.Symbol.File, res.Symbol.FullName)
				lf.extendeeMsg = extendeeMsg
				cs.validateExtensionAgainstExtendee(low, lf, res.Symbol.FullName, extendeeMsg)
			}
		default:
			cs.reportLookupFailure(low, lf.extendeeSpan, rawExt, res)
		}
	}

	// 2. Resolve field/map-key/map-value `type_name` (`LookupTypes` — type-only mode).
	if lf.isMapEntryPart && fdp.GetNumber() == 1 && fdp.Type == nil && fdp.GetTypeName() != "" {
		res := cs.syms.lookup(low.lf.Path, low.lf.RuntimeDeps, low.lf.OptionDeps, fdp.GetTypeName(), lf.lookupAnchor, LookupTypes, false)
		if res.Status == LookupOK && res.Symbol.Kind == SymbolEnum {
			cs.addError(low, lf.typeRefSpan, CodeMapKeyInvalid, "Key in map fields cannot be enum types.")
		} else {
			cs.addError(low, lf.typeRefSpan, CodeMapKeyInvalid, "Key in map fields cannot be float/double, bytes or message types.")
		}
		fdp.Type = descriptorpb.FieldDescriptorProto_TYPE_STRING.Enum()
		fdp.TypeName = nil
	} else if fdp.Type == nil || fdp.GetType() == descriptorpb.FieldDescriptorProto_TYPE_MESSAGE || fdp.GetType() == descriptorpb.FieldDescriptorProto_TYPE_GROUP || fdp.GetType() == descriptorpb.FieldDescriptorProto_TYPE_ENUM {
		if lf.isMap {
			if lf.resolvedMsg == nil && fdp.GetTypeName() != "" {
				lf.resolvedMsg = cs.lookupLoweredMessage(low.lf.Path, protoreflect.FullName(strings.TrimPrefix(fdp.GetTypeName(), ".")))
			}
		} else if rawType := fdp.GetTypeName(); rawType != "" {
			res := cs.syms.lookup(low.lf.Path, low.lf.RuntimeDeps, low.lf.OptionDeps, rawType, lf.lookupAnchor, LookupTypes, false)
			switch res.Status {
			case LookupOK:
				switch res.Symbol.Kind {
				case SymbolMessage:
					if fdp.Type == nil || fdp.GetType() != descriptorpb.FieldDescriptorProto_TYPE_GROUP {
						fdp.Type = descriptorpb.FieldDescriptorProto_TYPE_MESSAGE.Enum()
					}
					fdp.TypeName = proto.String("." + string(res.Symbol.FullName))
					lf.resolvedMsg = cs.lookupLoweredMessage(res.Symbol.File, res.Symbol.FullName)
					if res.Symbol.IsMapEntry {
						cs.reportDirectMapEntryUse(low, lf, res.Symbol)
					}
				case SymbolEnum:
					fdp.Type = descriptorpb.FieldDescriptorProto_TYPE_ENUM.Enum()
					fdp.TypeName = proto.String("." + string(res.Symbol.FullName))
					lf.resolvedEnum = cs.lookupLoweredEnum(res.Symbol.File, res.Symbol.FullName)
					if lf.isMapEntryPart && fdp.GetNumber() == 2 && lf.resolvedEnum != nil {
						if len(lf.resolvedEnum.values) > 0 && lf.resolvedEnum.values[0].proto.GetNumber() != 0 {
							cs.addError(low, lf.typeRefSpan, CodeMapEnumZero, "Enum value in map must define 0 as the first value.")
						}
					}
				default:
					cs.addError(low, lf.typeRefSpan, CodeSymbolNotType, fmt.Sprintf("%q is not a type.", rawType))
				}
			default:
				cs.reportLookupFailure(low, lf.typeRefSpan, rawType, res)
			}
		}
	}

	// 3. Populate & validate `json_name`.
	defaultJSON := descriptor.DefaultJSONName(fdp.GetName())
	if lf.hasCustomJSON {
		custom := fdp.GetJsonName()
		if strings.IndexByte(custom, 0) >= 0 {
			cs.addError(low, lf.jsonSpan, CodeJSONNameInvalid, "json_name cannot have embedded null characters.")
		}
		if lf.isExtension && custom != defaultJSON {
			cs.addError(low, lf.jsonSpan, CodeJSONNameInvalid, "option json_name is not allowed on extension fields.")
		}
		if !lf.isExtension && custom != defaultJSON && len(custom) >= 2 && custom[0] == '[' && custom[len(custom)-1] == ']' {
			cs.addError(low, lf.jsonSpan, CodeJSONNameInvalid, fmt.Sprintf(
				"The custom JSON name of field %q (%q) is invalid: JSON names may not start with '[' and end with ']'.",
				fdp.GetName(), custom,
			))
		}
	} else if fdp.JsonName == nil {
		fdp.JsonName = proto.String(defaultJSON)
	}

	// 4. Validate and canonicalize `[default = ...]` pseudo-option.
	if lf.hasDefaultElem {
		cs.evaluateFieldDefault(low, lf)
	}
}

func (cs *compilerState) validateExtensionAgainstExtendee(
	low *loweredFile,
	lf *loweredField,
	extendeeFullName protoreflect.FullName,
	extendeeMsg *loweredMessage,
) {
	num := lf.proto.GetNumber()
	if lf.hasValidTag {
		if num <= 0 {
			cs.addError(low, lf.tagSpan, CodeFieldNumberRange, "Field numbers must be positive integers.")
		} else if low.lf.IsDirectInput && num >= reservedImplRangeStart && num <= reservedImplRangeEnd {
			cs.addError(low, lf.tagSpan, CodeFieldNumberReservedImpl, "Field numbers 19000 through 19999 are reserved for the protocol buffer library implementation.")
		}
	}

	if lf.proto.GetLabel() == descriptorpb.FieldDescriptorProto_LABEL_REQUIRED {
		cs.addError(low, lf.nameSpan, CodeExtensionConstraint, fmt.Sprintf("The extension %s cannot be required.", lf.fullName))
	}

	if low.ed == edition.Proto3 && !descriptor.IsDescriptorOptionExtendee(extendeeFullName) {
		cs.addError(low, lf.extendeeSpan, CodeProto3Restriction, "Extensions in proto3 are only allowed for defining options.")
	}

	if extendeeMsg != nil && lf.hasValidTag && num > 0 {
		inRange := false
		for _, lxr := range extendeeMsg.extRanges {
			if !lxr.validSyntax {
				continue
			}
			xr := lxr.proto
			if num >= xr.GetStart() && num < xr.GetEnd() {
				inRange = true
				break
			}
		}
		if !inRange {
			cs.addError(low, lf.tagSpan, CodeExtensionNumberOutBounds, fmt.Sprintf(
				"%q does not declare %d as an extension number.",
				extendeeFullName, num,
			))
		}
	}

	if lf.hasValidTag && num > 0 {
		extSym := cs.syms.lookupInFilePtr(low.lf.Path, lf.fullName)
		if prev := cs.syms.registerExtensionNumber(extendeeFullName, num, extSym); prev != nil && extSym != nil &&
			(prev.FullName != extSym.FullName || prev.File == low.lf.Path) {
			msg := fmt.Sprintf(
				"Extension number %d has already been used in %q by extension %q defined in %s.",
				num, extendeeFullName, prev.FullName, prev.File,
			)
			lbl := diag.Label{File: prev.File, Span: prev.NameSpan, Message: "previous extension here"}
			if prev.File == low.lf.Path {
				cs.addError(low, lf.tagSpan, CodeExtensionDuplicate, msg, lbl)
			} else {
				cs.addWarning(low, lf.tagSpan, CodeExtensionDuplicate, msg, lbl)
			}
		}
	}
}

func (cs *compilerState) reportDirectMapEntryUse(low *loweredFile, lf *loweredField, mapSym *Symbol) {
	msg := fmt.Sprintf("%s is a synthetic MapEntry message type, which is not allowed to be used as a field type.", mapSym.FullName)
	if mapSym.Parent != "" {
		alt := cs.syms.lookup(low.lf.Path, low.lf.RuntimeDeps, low.lf.OptionDeps, mapSym.Name, mapSym.Parent, LookupTypes, false)
		if alt.Status == LookupOK && alt.Symbol != nil && alt.Symbol.FullName != mapSym.FullName && alt.Symbol.Kind == SymbolMessage {
			msg += fmt.Sprintf(" Maybe you meant \".%s\"?", alt.Symbol.FullName)
		}
	}
	cs.addError(low, lf.typeRefSpan, CodeMapEntryDirectUse, msg)
}

func (cs *compilerState) crossLinkMethod(low *loweredFile, lm *loweredMethod) {
	linkEndpoint := func(raw string, sp span.Span, setField func(string)) *loweredMessage {
		if raw == "" {
			return nil
		}
		res := cs.syms.lookup(low.lf.Path, low.lf.RuntimeDeps, low.lf.OptionDeps, raw, lm.lookupAnchor, LookupAll, false)
		switch res.Status {
		case LookupOK:
			if res.Symbol.Kind != SymbolMessage {
				cs.addError(low, sp, CodeSymbolNotMessage, fmt.Sprintf("%q is not a message type.", raw))
				return nil
			}
			setField("." + string(res.Symbol.FullName))
			return cs.lookupLoweredMessage(res.Symbol.File, res.Symbol.FullName)
		default:
			cs.reportLookupFailure(low, sp, raw, res)
			return nil
		}
	}
	lm.resolvedIn = linkEndpoint(lm.proto.GetInputType(), lm.inSpan, func(s string) { lm.proto.InputType = proto.String(s) })
	lm.resolvedOut = linkEndpoint(lm.proto.GetOutputType(), lm.outSpan, func(s string) { lm.proto.OutputType = proto.String(s) })
}

func (cs *compilerState) reportLookupFailure(low *loweredFile, sp span.Span, raw string, res LookupResult) {
	trimmed := strings.TrimPrefix(raw, ".")
	switch res.Status {
	case LookupNotImported:
		symName := trimmed
		if res.Unimported != nil && res.Unimported.FullName != "" {
			symName = string(res.Unimported.FullName)
		}
		cs.addError(low, sp, CodeSymbolNotImported, fmt.Sprintf(
			"%q seems to be defined in %q, which is not imported by %q. To use it here, please add the necessary import.",
			symName, res.Unimported.File, low.lf.Path,
		))
	case LookupShadowedAggregate:
		cs.addError(low, sp, CodeSymbolShadowed, fmt.Sprintf(
			"%q is resolved to %q, which is not defined. The innermost scope is searched first in name resolution. Consider using a leading '.'(i.e., \".%s\") to start from the outermost scope.",
			raw, res.ResolvedName, trimmed,
		))
	default:
		cs.addError(low, sp, CodeSymbolUndefined, fmt.Sprintf("%q is not defined.", trimmed))
	}
}

func (cs *compilerState) evaluateFieldDefault(low *loweredFile, lf *loweredField) {
	fdp := lf.proto
	if fdp.GetLabel() == descriptorpb.FieldDescriptorProto_LABEL_REPEATED || lf.isMap {
		cs.addError(low, lf.defaultSpan, CodeDefaultInvalid, "Repeated fields can't have default values.")
		return
	}
	if low.ed == edition.Proto3 {
		cs.addError(low, lf.defaultSpan, CodeProto3Restriction, "Explicit default values are not allowed in proto3.")
		return
	}
	if fdp.Type == nil {
		// Unresolved user-defined type (`fdp.GetType()` would return Proto2
		// default `TYPE_DOUBLE`); crossLinkField already reported the type error.
		return
	}
	tp := fdp.GetType()
	if tp == descriptorpb.FieldDescriptorProto_TYPE_MESSAGE || tp == descriptorpb.FieldDescriptorProto_TYPE_GROUP {
		cs.addError(low, lf.defaultSpan, CodeDefaultInvalid, "Messages can't have default values.")
		return
	}

	val := lf.defaultElem
	switch tp {
	case descriptorpb.FieldDescriptorProto_TYPE_BOOL:
		tok, ok := val.AsToken()
		if !ok || tok.Kind() != token.KindIdent || (tok.Text() != "true" && tok.Text() != "false") {
			cs.addError(low, lf.defaultSpan, CodeDefaultInvalid, "Expected \"true\" or \"false\".")
			return
		}
		fdp.DefaultValue = proto.String(tok.Text())

	case descriptorpb.FieldDescriptorProto_TYPE_INT32,
		descriptorpb.FieldDescriptorProto_TYPE_SINT32,
		descriptorpb.FieldDescriptorProto_TYPE_SFIXED32:
		v, ok := parseDefaultSignedInt(val, 32)
		if !ok {
			cs.addError(low, lf.defaultSpan, CodeDefaultInvalid, "Invalid int32 default value.")
			return
		}
		fdp.DefaultValue = proto.String(strconv.FormatInt(v, 10))

	case descriptorpb.FieldDescriptorProto_TYPE_INT64,
		descriptorpb.FieldDescriptorProto_TYPE_SINT64,
		descriptorpb.FieldDescriptorProto_TYPE_SFIXED64:
		v, ok := parseDefaultSignedInt(val, 64)
		if !ok {
			cs.addError(low, lf.defaultSpan, CodeDefaultInvalid, "Invalid int64 default value.")
			return
		}
		fdp.DefaultValue = proto.String(strconv.FormatInt(v, 10))

	case descriptorpb.FieldDescriptorProto_TYPE_UINT32,
		descriptorpb.FieldDescriptorProto_TYPE_FIXED32:
		v, negErr, ok := parseDefaultUnsignedInt(val, math.MaxUint32)
		if negErr {
			cs.addError(low, lf.defaultSpan, CodeDefaultInvalid, "Unsigned field can't have negative default value.")
			return
		}
		if !ok {
			cs.addError(low, lf.defaultSpan, CodeDefaultInvalid, "Invalid uint32 default value.")
			return
		}
		fdp.DefaultValue = proto.String(strconv.FormatUint(v, 10))

	case descriptorpb.FieldDescriptorProto_TYPE_UINT64,
		descriptorpb.FieldDescriptorProto_TYPE_FIXED64:
		v, negErr, ok := parseDefaultUnsignedInt(val, math.MaxUint64)
		if negErr {
			cs.addError(low, lf.defaultSpan, CodeDefaultInvalid, "Unsigned field can't have negative default value.")
			return
		}
		if !ok {
			cs.addError(low, lf.defaultSpan, CodeDefaultInvalid, "Invalid uint64 default value.")
			return
		}
		fdp.DefaultValue = proto.String(strconv.FormatUint(v, 10))

	case descriptorpb.FieldDescriptorProto_TYPE_FLOAT:
		f, ok := parseDefaultFloat(val)
		if !ok {
			cs.addError(low, lf.defaultSpan, CodeDefaultInvalid, "Invalid float default value.")
			return
		}
		f32 := token.NarrowFloat32(f)
		fdp.DefaultValue = proto.String(descriptor.FormatDefaultValue(protoreflect.ValueOfFloat32(f32), nil, protoreflect.FloatKind))

	case descriptorpb.FieldDescriptorProto_TYPE_DOUBLE:
		f, ok := parseDefaultFloat(val)
		if !ok {
			cs.addError(low, lf.defaultSpan, CodeDefaultInvalid, "Invalid double default value.")
			return
		}
		fdp.DefaultValue = proto.String(descriptor.FormatDefaultValue(protoreflect.ValueOfFloat64(f), nil, protoreflect.DoubleKind))

	case descriptorpb.FieldDescriptorProto_TYPE_STRING:
		nd, ok := val.AsNode()
		if !ok || nd.Kind() != cst.KindStringLiteral {
			cs.addError(low, lf.defaultSpan, CodeDefaultInvalid, "Expected string for default value.")
			return
		}
		sl, _ := syntax.CastStringLiteral(nd)
		unq, uOK := sl.Unescaped()
		if !uOK {
			cs.addError(low, lf.defaultSpan, CodeDefaultInvalid, "Invalid string default value.")
			return
		}
		fdp.DefaultValue = proto.String(unq)

	case descriptorpb.FieldDescriptorProto_TYPE_BYTES:
		nd, ok := val.AsNode()
		if !ok || nd.Kind() != cst.KindStringLiteral {
			cs.addError(low, lf.defaultSpan, CodeDefaultInvalid, "Expected string for bytes default value.")
			return
		}
		sl, _ := syntax.CastStringLiteral(nd)
		unq, uOK := sl.Unescaped()
		if !uOK {
			cs.addError(low, lf.defaultSpan, CodeDefaultInvalid, "Invalid bytes default value.")
			return
		}
		fdp.DefaultValue = proto.String(token.CEscapeBytes([]byte(unq)))

	case descriptorpb.FieldDescriptorProto_TYPE_ENUM:
		tok, ok := val.AsToken()
		if !ok || tok.Kind() != token.KindIdent {
			cs.addError(low, lf.defaultSpan, CodeDefaultInvalid, "Default value for an enum field must be an identifier.")
			return
		}
		id := tok.Text()
		if lf.resolvedEnum != nil {
			enumFile := ""
			if lf.resolvedEnum.file != nil && lf.resolvedEnum.file.lf != nil {
				enumFile = lf.resolvedEnum.file.lf.Path
			}
			evSym := cs.syms.lookupEnumValueInFilePtr(enumFile, lf.resolvedEnum.fullName, id)
			if evSym == nil {
				cs.addError(low, lf.defaultSpan, CodeDefaultInvalid, fmt.Sprintf(
					"Enum type %q has no value named %q.",
					lf.resolvedEnum.fullName, id,
				))
				return
			}
			cs.syms.recordReference(low.lf.Path, evSym)
		}
		fdp.DefaultValue = proto.String(id)
	}
}

func parseDefaultSignedInt(el cst.Element, bits int) (int64, bool) {
	if bits == 32 {
		v, ok := syntax.ParseSignedInt32Element(el)
		return int64(v), ok
	}
	return syntax.ParseSignedInt64Element(el)
}

func parseDefaultUnsignedInt(el cst.Element, maxVal uint64) (val uint64, negErr bool, ok bool) {
	if nd, nOK := el.AsNode(); nOK {
		if sn, sOK := syntax.CastSignedNumber(nd); sOK {
			if _, hasMinus := sn.Minus(); hasMinus {
				return 0, true, false
			}
		}
		return 0, false, false
	}
	tok, tOK := el.AsToken()
	if !tOK || tok.Kind() != token.KindInt {
		return 0, false, false
	}
	raw := tok.Text()
	if raw == "" || raw == "0x" || raw == "0X" {
		return 0, false, false
	}
	u, uOK := token.ParseUintLiteral(raw, maxVal)
	return u, false, uOK
}

func parseDefaultFloat(el cst.Element) (float64, bool) {
	neg := false
	var tok cst.Token
	if t, ok := el.AsToken(); ok {
		tok = t
	} else if nd, ok := el.AsNode(); ok {
		sn, sOK := syntax.CastSignedNumber(nd)
		if !sOK {
			return 0, false
		}
		_, neg = sn.Minus()
		var lOK bool
		tok, lOK = sn.Literal()
		if !lOK {
			return 0, false
		}
	} else {
		return 0, false
	}

	switch tok.Kind() {
	case token.KindIdent:
		switch tok.Text() {
		case "inf":
			if neg {
				return math.Inf(-1), true
			}
			return math.Inf(1), true
		case "nan":
			return math.NaN(), true
		default:
			return 0, false
		}
	case token.KindInt:
		raw := tok.Text()
		if raw == "" || raw == "0x" || raw == "0X" {
			return 0, false
		}
		if u, uOK := token.ParseUintLiteral(raw, math.MaxUint64); uOK {
			f := float64(u)
			if neg {
				f = -f
			}
			return f, true
		}
		if token.IntBase(raw) == 10 {
			f, fOK := token.ParseFloatLiteral(raw)
			if !fOK {
				return 0, false
			}
			if neg {
				f = -f
			}
			return f, true
		}
		return 0, false
	case token.KindFloat:
		raw := tok.Text()
		if len(raw) == 0 {
			return 0, false
		}
		last := raw[len(raw)-1]
		if last == 'f' || last == 'F' || last == 'e' || last == 'E' || last == '+' || last == '-' {
			return 0, false
		}
		f, fOK := token.ParseFloatLiteral(raw)
		if !fOK {
			return 0, false
		}
		if neg {
			f = -f
		}
		return f, true
	default:
		return 0, false
	}
}
