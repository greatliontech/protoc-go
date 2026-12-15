package compile

import (
	"fmt"
	"iter"
	"math"
	"slices"
	"strconv"
	"strings"

	"github.com/greatliontech/protoc-go/cst"
	"github.com/greatliontech/protoc-go/descriptor"
	"github.com/greatliontech/protoc-go/diag"
	"github.com/greatliontech/protoc-go/span"
	"github.com/greatliontech/protoc-go/syntax"
	"github.com/greatliontech/protoc-go/token"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
)

// evaluateAggregateOption parses and evaluates a `{ ... }` aggregate option
// value under strict prototext semantics against optionField.Message(),
// enforcing compilation-local dependencies on extensions and google.protobuf.Any
// payloads and checking required/LEGACY_REQUIRED field initialization.
func (cs *compilerState) evaluateAggregateOption(
	low *loweredFile,
	entry rawOptionEntry,
	optionField protoreflect.FieldDescriptor,
) ([]byte, bool) {
	if !entry.hasMsgLiteral || entry.msgLiteral.IsAngleBracketed() || entry.proto.AggregateValue == nil {
		cs.addError(
			low,
			entry.valueElem.Span(),
			CodeOptionType,
			fmt.Sprintf(
				"Option %q is a message. To set the entire message, use syntax like \"%s = { <proto text format> }\". To set fields within it, use syntax like \"%s.foo = value\".",
				optionField.FullName(), optionField.Name(), optionField.Name(),
			),
		)
		return nil, false
	}

	baseOffset := 0
	if openTok, ok := entry.msgLiteral.OpenDelimiter(); ok {
		baseOffset = openTok.Span().End
	}

	aggTree := syntax.ParseAggregate([]byte(entry.proto.GetAggregateValue()), syntax.Options{
		File: low.lf.Path,
	})
	if aggTree.HasErrors() {
		for _, d := range aggTree.Diagnostics() {
			shifted := d.Clone()
			shifted.File = low.lf.Path
			shifted.Span = shiftSpan(d.Span, baseOffset)
			if shifted.Severity == diag.SeverityError {
				low.hadError = true
			}
			cs.bag.Add(shifted)
		}
		return nil, false
	}

	msg := descriptor.NewMessageType(optionField.Message()).New()
	if !cs.evalAggregateFields(low, baseOffset, aggTree.View().MessageFields(), msg) {
		return nil, false
	}
	if !cs.checkAggregateInitialized(low, entry.valueElem.Span(), msg) {
		return nil, false
	}
	wire, err := proto.MarshalOptions{Deterministic: true, AllowPartial: true}.Marshal(msg.Interface())
	if err != nil {
		cs.addError(low, entry.valueElem.Span(), CodeAggregateInvalid, fmt.Sprintf(
			"Error while marshaling option value for %q: %v",
			optionField.Name(), err,
		))
		return nil, false
	}
	return wire, true
}

func shiftSpan(sp span.Span, offset int) span.Span {
	return span.Span{
		Start: sp.Start + offset,
		End:   sp.End + offset,
	}
}

func (cs *compilerState) evalAggregateFields(
	low *loweredFile,
	baseOffset int,
	fields iter.Seq[syntax.MessageField],
	msg protoreflect.Message,
) bool {
	md := msg.Descriptor()
	seenSingular := make(map[protoreflect.FieldNumber]bool)
	seenOneof := make(map[int]protoreflect.Name)
	seenAny := false
	ok := true

	for mf := range fields {
		fname, hasName := mf.Name()
		if !hasName {
			ok = false
			continue
		}
		nameSpan := shiftSpan(fname.Node().Span(), baseOffset)
		valEl, hasVal := mf.ValueElement()
		if !hasVal {
			cs.addError(low, nameSpan, CodeAggregateInvalid, "Expected field value.")
			ok = false
			continue
		}
		valSpan := shiftSpan(valEl.Span(), baseOffset)
		_, hasColon := mf.Colon()

		if fname.IsBracketed() {
			urlPrefix, fullTypeName := fname.SplitBracketed()
			if urlPrefix != "" {
				// `[domain/pkg.Type]` google.protobuf.Any expansion!
				if !cs.evalAnyExpansion(
					low,
					baseOffset,
					nameSpan,
					valSpan,
					urlPrefix,
					fullTypeName,
					valEl,
					msg,
					seenSingular,
					&seenAny,
				) {
					ok = false
				}
				continue
			}

			// `[pkg.ext]` or `[pkg.ExtMsg]` MessageSet type-name extension,
			// resolved relative to the ENCLOSING message's full_name!
			extDesc := cs.resolveAggregateExtension(low, nameSpan, md, fullTypeName)
			if extDesc == nil {
				ok = false
				continue
			}

			if !cs.evalFieldAssignment(
				low,
				baseOffset,
				nameSpan,
				valSpan,
				hasColon,
				extDesc,
				valEl,
				msg,
				seenSingular,
				seenOneof,
				seenAny,
			) {
				ok = false
			}
			continue
		}

		identTok, hasIdent := fname.IdentToken()
		if !hasIdent {
			ok = false
			continue
		}
		rawName := identTok.Text()
		fd := md.Fields().ByName(protoreflect.Name(rawName))
		if fd == nil {
			fd = md.Fields().ByTextName(rawName)
		}
		if fd == nil {
			// Reserved field names on the target message are silently skipped!
			if md.ReservedNames().Has(protoreflect.Name(rawName)) {
				continue
			}
			cs.addError(low, nameSpan, CodeAggregateInvalid, fmt.Sprintf(
				"Message type %q has no field named %q.",
				md.FullName(), rawName,
			))
			ok = false
			continue
		}

		if !md.IsMapEntry() {
			cs.syms.recordSymbolOnly(low.lf.Path, fd.FullName())
		}

		if !cs.evalFieldAssignment(
			low,
			baseOffset,
			nameSpan,
			valSpan,
			hasColon,
			fd,
			valEl,
			msg,
			seenSingular,
			seenOneof,
			seenAny,
		) {
			ok = false
		}
	}

	return ok
}

func (cs *compilerState) resolveAggregateExtension(
	low *loweredFile,
	sp span.Span,
	enclosingMD protoreflect.MessageDescriptor,
	rawName string,
) protoreflect.FieldDescriptor {
	res := cs.syms.lookup(
		low.lf.Path,
		low.lf.RuntimeDeps,
		low.lf.OptionDeps,
		rawName,
		enclosingMD.FullName(),
		LookupAll,
		true,
	)
	if res.Status == LookupOK && res.Symbol != nil {
		if res.Symbol.Kind == SymbolExtension {
			if xd := cs.lookupExtensionDescriptorInFile(res.Symbol.File, res.Symbol.FullName); xd != nil &&
				xd.ContainingMessage() != nil &&
				xd.ContainingMessage().FullName() == enclosingMD.FullName() {
				return descriptor.NewExtensionType(xd).TypeDescriptor()
			}
		} else if res.Symbol.Kind == SymbolMessage && descriptor.IsMessageSetDescriptor(enclosingMD) {
			// MessageSet `[pkg.ExtMsg]` type-name syntax (Note: SymbolMessage
			// requires RuntimeDeps; OptionDeps-only messages are rejected by lookup!).
			if foreignMD := cs.lookupMessageDescriptorInFile(res.Symbol.File, res.Symbol.FullName); foreignMD != nil {
				exts := foreignMD.Extensions()
				for i := range exts.Len() {
					xd := exts.Get(i)
					if xd.ContainingMessage() != nil &&
						xd.ContainingMessage().FullName() == enclosingMD.FullName() &&
						xd.Kind() == protoreflect.MessageKind &&
						xd.Cardinality() == protoreflect.Optional &&
						xd.Message() != nil &&
						xd.Message().FullName() == foreignMD.FullName() {
						if extSym := cs.syms.lookupInFilePtr(res.Symbol.File, xd.FullName()); extSym != nil {
							cs.syms.recordReference(low.lf.Path, extSym)
						}
						return descriptor.NewExtensionType(xd).TypeDescriptor()
					}
				}
			}
		}
	}

	cs.addError(low, sp, CodeAggregateInvalid, fmt.Sprintf(
		"Extension %q is not defined or is not an extension of %q.",
		rawName, enclosingMD.FullName(),
	))
	return nil
}

func (cs *compilerState) evalAnyExpansion(
	low *loweredFile,
	baseOffset int,
	nameSpan span.Span,
	valSpan span.Span,
	urlPrefix string,
	fullTypeName string,
	valEl cst.Element,
	msg protoreflect.Message,
	seenSingular map[protoreflect.FieldNumber]bool,
	seenAny *bool,
) bool {
	md := msg.Descriptor()
	typeURLField := md.Fields().ByNumber(1)
	valueField := md.Fields().ByNumber(2)
	if md.FullName() != descriptor.AnyFullName ||
		typeURLField == nil || typeURLField.Kind() != protoreflect.StringKind ||
		valueField == nil || valueField.Kind() != protoreflect.BytesKind {
		cs.addError(low, nameSpan, CodeAggregateInvalid, fmt.Sprintf(
			"Message type %q does not support google.protobuf.Any type URL expansion.",
			md.FullName(),
		))
		return false
	}

	if *seenAny || seenSingular[1] || seenSingular[2] {
		cs.addError(low, nameSpan, CodeAggregateInvalid, "google.protobuf.Any value is specified multiple times.")
		return false
	}
	*seenAny = true
	seenSingular[1] = true
	seenSingular[2] = true

	fullURL := urlPrefix + fullTypeName
	if !descriptor.IsStandardAnyTypeURLDomain(urlPrefix) {
		cs.addError(low, nameSpan, CodeAnyTypeNotFound, fmt.Sprintf(
			"Could not find type %q stored in google.protobuf.Any.",
			fullURL,
		))
		return false
	}

	// Enforce RuntimeDeps strictly (`allowOptionExt = false`: types in
	// `option_dependency`-only imports are invisible to google.protobuf.Any!).
	res := cs.syms.lookup(
		low.lf.Path,
		low.lf.RuntimeDeps,
		low.lf.OptionDeps,
		"."+fullTypeName,
		"",
		LookupAll,
		false,
	)
	if res.Status != LookupOK || res.Symbol == nil || res.Symbol.Kind != SymbolMessage {
		cs.addError(low, nameSpan, CodeAnyTypeNotFound, fmt.Sprintf(
			"Could not find type %q stored in google.protobuf.Any.",
			fullURL,
		))
		return false
	}
	payloadMD := cs.lookupMessageDescriptorInFile(res.Symbol.File, res.Symbol.FullName)
	if payloadMD == nil {
		cs.addError(low, nameSpan, CodeAnyTypeNotFound, fmt.Sprintf(
			"Could not find type %q stored in google.protobuf.Any.",
			fullURL,
		))
		return false
	}

	nd, isNode := valEl.AsNode()
	if !isNode || nd.Kind() != cst.KindMessageLiteral {
		cs.addError(low, valSpan, CodeAggregateInvalid, "Expected message literal for google.protobuf.Any payload.")
		return false
	}
	ml, _ := syntax.CastMessageLiteral(nd)
	payloadMsg := descriptor.NewMessageType(payloadMD).New()
	if !cs.evalAggregateFields(low, baseOffset, ml.Fields(), payloadMsg) {
		return false
	}
	if !cs.checkAggregateInitialized(low, valSpan, payloadMsg) {
		return false
	}
	payloadBytes, err := proto.MarshalOptions{Deterministic: true, AllowPartial: true}.Marshal(payloadMsg.Interface())
	if err != nil {
		cs.addError(low, valSpan, CodeAggregateInvalid, fmt.Sprintf(
			"Error marshaling google.protobuf.Any payload %q: %v",
			fullURL, err,
		))
		return false
	}

	msg.Set(typeURLField, protoreflect.ValueOfString(fullURL))
	msg.Set(valueField, protoreflect.ValueOfBytes(payloadBytes))
	return true
}

func (cs *compilerState) evalFieldAssignment(
	low *loweredFile,
	baseOffset int,
	nameSpan span.Span,
	valSpan span.Span,
	hasColon bool,
	fd protoreflect.FieldDescriptor,
	valEl cst.Element,
	msg protoreflect.Message,
	seenSingular map[protoreflect.FieldNumber]bool,
	seenOneof map[int]protoreflect.Name,
	seenAny bool,
) bool {
	isMsgOrGroup := fd.Kind() == protoreflect.MessageKind || fd.Kind() == protoreflect.GroupKind
	if !hasColon && !isMsgOrGroup {
		cs.addError(low, valSpan, CodeAggregateInvalid, fmt.Sprintf(
			"Scalar field %q requires ':' before value.",
			fd.Name(),
		))
		return false
	}

	if seenAny && msg.Descriptor().FullName() == descriptor.AnyFullName && !fd.IsExtension() && (fd.Number() == 1 || fd.Number() == 2) {
		cs.addError(low, nameSpan, CodeAggregateInvalid, fmt.Sprintf(
			"Non-repeated field %q conflicts with google.protobuf.Any expansion.",
			fd.Name(),
		))
		return false
	}

	if fd.Cardinality() != protoreflect.Repeated {
		if seenSingular[fd.Number()] && !fd.IsExtension() {
			cs.addError(low, nameSpan, CodeAggregateInvalid, fmt.Sprintf(
				"Non-repeated field %q is specified multiple times.",
				fd.Name(),
			))
			return false
		}
		if fd.IsExtension() && msg.Has(fd) {
			cs.addError(low, nameSpan, CodeAggregateInvalid, fmt.Sprintf(
				"Non-repeated extension %q is specified multiple times.",
				fd.FullName(),
			))
			return false
		}
		if co := fd.ContainingOneof(); co != nil && !co.IsSynthetic() {
			if prev, dup := seenOneof[co.Index()]; dup {
				cs.addError(low, nameSpan, CodeAggregateInvalid, fmt.Sprintf(
					"Field %q is specified along with field %q, another member of oneof %q.",
					fd.Name(), prev, co.Name(),
				))
				return false
			}
			seenOneof[co.Index()] = fd.Name()
		}
		if !fd.IsExtension() {
			seenSingular[fd.Number()] = true
		}
	}

	if nd, ok := valEl.AsNode(); ok && nd.Kind() == cst.KindArrayLiteral {
		if fd.Cardinality() != protoreflect.Repeated {
			cs.addError(low, valSpan, CodeAggregateInvalid, fmt.Sprintf(
				"Non-repeated field %q cannot be initialized with a list `[...]`.",
				fd.Name(),
			))
			return false
		}
		arr, _ := syntax.CastArrayLiteral(nd)
		allOK := true
		for elem := range arr.Elements() {
			elemSpan := shiftSpan(elem.Span(), baseOffset)
			if !cs.assignSingleElement(low, baseOffset, elemSpan, fd, elem, msg) {
				allOK = false
			}
		}
		return allOK
	}

	return cs.assignSingleElement(low, baseOffset, valSpan, fd, valEl, msg)
}

func (cs *compilerState) assignSingleElement(
	low *loweredFile,
	baseOffset int,
	valSpan span.Span,
	fd protoreflect.FieldDescriptor,
	valEl cst.Element,
	msg protoreflect.Message,
) bool {
	if fd.IsMap() {
		nd, ok := valEl.AsNode()
		if !ok || nd.Kind() != cst.KindMessageLiteral {
			cs.addError(low, valSpan, CodeAggregateInvalid, fmt.Sprintf(
				"Expected message literal `{ key: ... value: ... }` for map field %q.",
				fd.Name(),
			))
			return false
		}
		ml, _ := syntax.CastMessageLiteral(nd)
		entryMsg := descriptor.NewMessageType(fd.Message()).New()
		if !cs.evalAggregateFields(low, baseOffset, ml.Fields(), entryMsg) {
			return false
		}
		keyFD := fd.MapKey()
		valFD := fd.MapValue()
		mapKey := entryMsg.Get(keyFD).MapKey()
		var mapVal protoreflect.Value
		if valFD.Kind() == protoreflect.MessageKind {
			if entryMsg.Has(valFD) {
				sub := entryMsg.Get(valFD).Message()
				mapVal = protoreflect.ValueOfMessage(sub)
			} else {
				emptySub := descriptor.NewMessageType(valFD.Message()).New()
				mapVal = protoreflect.ValueOfMessage(emptySub)
			}
		} else {
			mapVal = entryMsg.Get(valFD)
		}
		// Last-entry-wins on duplicate map keys!
		msg.Mutable(fd).Map().Set(mapKey, mapVal)
		return true
	}

	if fd.Kind() == protoreflect.MessageKind || fd.Kind() == protoreflect.GroupKind {
		nd, ok := valEl.AsNode()
		if !ok || nd.Kind() != cst.KindMessageLiteral {
			cs.addError(low, valSpan, CodeAggregateInvalid, fmt.Sprintf(
				"Expected `{ ... }` or `< ... >` message literal for field %q.",
				fd.Name(),
			))
			return false
		}
		ml, _ := syntax.CastMessageLiteral(nd)
		subMsg := descriptor.NewMessageType(fd.Message()).New()
		if !cs.evalAggregateFields(low, baseOffset, ml.Fields(), subMsg) {
			return false
		}
		if fd.IsList() {
			msg.Mutable(fd).List().Append(protoreflect.ValueOfMessage(subMsg))
		} else {
			msg.Set(fd, protoreflect.ValueOfMessage(subMsg))
		}
		return true
	}

	val, ok := cs.parseAggregateScalarOrEnum(low, valSpan, fd, valEl)
	if !ok {
		return false
	}
	if fd.IsList() {
		msg.Mutable(fd).List().Append(val)
	} else {
		msg.Set(fd, val)
	}
	return true
}

func (cs *compilerState) parseAggregateScalarOrEnum(
	low *loweredFile,
	valSpan span.Span,
	fd protoreflect.FieldDescriptor,
	valEl cst.Element,
) (protoreflect.Value, bool) {
	switch fd.Kind() {
	case protoreflect.BoolKind:
		if tok, ok := valEl.AsToken(); ok {
			switch tok.Kind() {
			case token.KindIdent:
				switch tok.Text() {
				case "true", "True", "t":
					return protoreflect.ValueOfBool(true), true
				case "false", "False", "f":
					return protoreflect.ValueOfBool(false), true
				}
			case token.KindInt:
				switch tok.Text() {
				case "1":
					return protoreflect.ValueOfBool(true), true
				case "0":
					return protoreflect.ValueOfBool(false), true
				}
			}
		}
		cs.addError(low, valSpan, CodeAggregateInvalid, fmt.Sprintf(
			"Invalid boolean value for field %q.",
			fd.Name(),
		))
		return protoreflect.Value{}, false

	case protoreflect.Int32Kind, protoreflect.Sint32Kind, protoreflect.Sfixed32Kind:
		v, ok := parseDefaultSignedInt(valEl, 32)
		if !ok {
			cs.addError(low, valSpan, CodeAggregateInvalid, fmt.Sprintf(
				"Invalid 32-bit signed integer for field %q.",
				fd.Name(),
			))
			return protoreflect.Value{}, false
		}
		return protoreflect.ValueOfInt32(int32(v)), true

	case protoreflect.Int64Kind, protoreflect.Sint64Kind, protoreflect.Sfixed64Kind:
		v, ok := parseDefaultSignedInt(valEl, 64)
		if !ok {
			cs.addError(low, valSpan, CodeAggregateInvalid, fmt.Sprintf(
				"Invalid 64-bit signed integer for field %q.",
				fd.Name(),
			))
			return protoreflect.Value{}, false
		}
		return protoreflect.ValueOfInt64(v), true

	case protoreflect.Uint32Kind, protoreflect.Fixed32Kind:
		v, _, ok := parseDefaultUnsignedInt(valEl, math.MaxUint32)
		if !ok {
			cs.addError(low, valSpan, CodeAggregateInvalid, fmt.Sprintf(
				"Invalid 32-bit unsigned integer for field %q.",
				fd.Name(),
			))
			return protoreflect.Value{}, false
		}
		return protoreflect.ValueOfUint32(uint32(v)), true

	case protoreflect.Uint64Kind, protoreflect.Fixed64Kind:
		v, _, ok := parseDefaultUnsignedInt(valEl, math.MaxUint64)
		if !ok {
			cs.addError(low, valSpan, CodeAggregateInvalid, fmt.Sprintf(
				"Invalid 64-bit unsigned integer for field %q.",
				fd.Name(),
			))
			return protoreflect.Value{}, false
		}
		return protoreflect.ValueOfUint64(v), true

	case protoreflect.FloatKind:
		f, ok := parseAggregateFloat(valEl)
		if !ok {
			cs.addError(low, valSpan, CodeAggregateInvalid, fmt.Sprintf(
				"Invalid float value for field %q.",
				fd.Name(),
			))
			return protoreflect.Value{}, false
		}
		return protoreflect.ValueOfFloat32(token.NarrowFloat32(f)), true

	case protoreflect.DoubleKind:
		f, ok := parseAggregateFloat(valEl)
		if !ok {
			cs.addError(low, valSpan, CodeAggregateInvalid, fmt.Sprintf(
				"Invalid double value for field %q.",
				fd.Name(),
			))
			return protoreflect.Value{}, false
		}
		return protoreflect.ValueOfFloat64(f), true

	case protoreflect.StringKind:
		nd, ok := valEl.AsNode()
		if !ok || nd.Kind() != cst.KindStringLiteral {
			cs.addError(low, valSpan, CodeAggregateInvalid, fmt.Sprintf(
				"Expected string literal for field %q.",
				fd.Name(),
			))
			return protoreflect.Value{}, false
		}
		sl, _ := syntax.CastStringLiteral(nd)
		unq, uOK := sl.Unescaped()
		if !uOK {
			cs.addError(low, valSpan, CodeAggregateInvalid, fmt.Sprintf(
				"Invalid string literal for field %q.",
				fd.Name(),
			))
			return protoreflect.Value{}, false
		}
		return protoreflect.ValueOfString(unq), true

	case protoreflect.BytesKind:
		nd, ok := valEl.AsNode()
		if !ok || nd.Kind() != cst.KindStringLiteral {
			cs.addError(low, valSpan, CodeAggregateInvalid, fmt.Sprintf(
				"Expected string literal for bytes field %q.",
				fd.Name(),
			))
			return protoreflect.Value{}, false
		}
		sl, _ := syntax.CastStringLiteral(nd)
		unq, uOK := sl.Unescaped()
		if !uOK {
			cs.addError(low, valSpan, CodeAggregateInvalid, fmt.Sprintf(
				"Invalid bytes literal for field %q.",
				fd.Name(),
			))
			return protoreflect.Value{}, false
		}
		return protoreflect.ValueOfBytes([]byte(unq)), true

	case protoreflect.EnumKind:
		ed := fd.Enum()
		if tok, ok := valEl.AsToken(); ok && tok.Kind() == token.KindIdent {
			ev := ed.Values().ByName(protoreflect.Name(tok.Text()))
			if ev == nil {
				cs.addError(low, valSpan, CodeAggregateInvalid, fmt.Sprintf(
					"Enum type %q has no value named %q.",
					ed.FullName(), tok.Text(),
				))
				return protoreflect.Value{}, false
			}
			cs.syms.recordSymbolOnly(low.lf.Path, ev.FullName())
			return protoreflect.ValueOfEnum(ev.Number()), true
		}
		if num, ok := parseDefaultSignedInt(valEl, 32); ok {
			enumNum := protoreflect.EnumNumber(num)
			ev := ed.Values().ByNumber(enumNum)
			if ev == nil && ed.IsClosed() {
				cs.addError(low, valSpan, CodeAggregateInvalid, fmt.Sprintf(
					"Unknown enumeration value of %d for closed field %q.",
					num, fd.Name(),
				))
				return protoreflect.Value{}, false
			}
			return protoreflect.ValueOfEnum(enumNum), true
		}
		cs.addError(low, valSpan, CodeAggregateInvalid, fmt.Sprintf(
			"Expected enum identifier or integer for field %q.",
			fd.Name(),
		))
		return protoreflect.Value{}, false
	}

	return protoreflect.Value{}, false
}

func parseAggregateFloat(el cst.Element) (float64, bool) {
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
		switch strings.ToLower(tok.Text()) {
		case "inf", "infinity":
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
		// Hex (`0x...`) and octal (`07...`) integer literals are forbidden on
		// float/double fields in textformat!
		if raw == "" || token.IntBase(raw) != 10 {
			return 0, false
		}
		f, err := strconv.ParseFloat(raw, 64)
		if err != nil && !math.IsInf(f, 0) {
			return 0, false
		}
		if neg {
			f = -f
		}
		return f, true
	case token.KindFloat:
		raw := tok.Text()
		if len(raw) > 0 && (raw[len(raw)-1] == 'f' || raw[len(raw)-1] == 'F') {
			raw = raw[:len(raw)-1]
		}
		if len(raw) == 0 {
			return 0, false
		}
		last := raw[len(raw)-1]
		if last == 'e' || last == 'E' || last == '+' || last == '-' {
			return 0, false
		}
		f, ok := token.ParseFloatLiteral(raw)
		if !ok {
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

func (cs *compilerState) checkAggregateInitialized(
	low *loweredFile,
	sp span.Span,
	msg protoreflect.Message,
) bool {
	var missing []string
	collectMissingRequired(msg, "", &missing)
	if len(missing) == 0 {
		return true
	}
	slices.Sort(missing)
	cs.addError(low, sp, CodeRequiredUninitialized, fmt.Sprintf(
		"Message missing required fields: %s",
		strings.Join(missing, ", "),
	))
	return false
}

func collectMissingRequired(msg protoreflect.Message, prefix string, missing *[]string) {
	md := msg.Descriptor()
	fields := md.Fields()
	for i := range fields.Len() {
		fd := fields.Get(i)
		path := string(fd.Name())
		if prefix != "" {
			path = prefix + "." + path
		}
		if fd.Cardinality() == protoreflect.Required && !msg.Has(fd) {
			*missing = append(*missing, path)
			continue
		}
		if !msg.Has(fd) {
			continue
		}
		if fd.IsMap() {
			if fd.MapValue().Kind() == protoreflect.MessageKind {
				mv := msg.Get(fd).Map()
				mv.Range(func(k protoreflect.MapKey, v protoreflect.Value) bool {
					collectMissingRequired(v.Message(), fmt.Sprintf("%s[%v]", path, k.Interface()), missing)
					return true
				})
			}
			continue
		}
		if fd.Kind() == protoreflect.MessageKind || fd.Kind() == protoreflect.GroupKind {
			if fd.IsList() {
				lst := msg.Get(fd).List()
				for j := range lst.Len() {
					collectMissingRequired(lst.Get(j).Message(), fmt.Sprintf("%s[%d]", path, j), missing)
				}
			} else {
				collectMissingRequired(msg.Get(fd).Message(), path, missing)
			}
		}
	}

	msg.Range(func(fd protoreflect.FieldDescriptor, v protoreflect.Value) bool {
		if !fd.IsExtension() || (fd.Kind() != protoreflect.MessageKind && fd.Kind() != protoreflect.GroupKind) {
			return true
		}
		extPath := "[" + string(fd.FullName()) + "]"
		if prefix != "" {
			extPath = prefix + "." + extPath
		}
		if fd.IsList() {
			lst := v.List()
			for j := range lst.Len() {
				collectMissingRequired(lst.Get(j).Message(), fmt.Sprintf("%s[%d]", extPath, j), missing)
			}
		} else {
			collectMissingRequired(v.Message(), extPath, missing)
		}
		return true
	})
}
