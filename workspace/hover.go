package workspace

import (
	"fmt"
	"strings"

	"github.com/greatliontech/protoc-go/compile"
	"github.com/greatliontech/protoc-go/cst"
	"github.com/greatliontech/protoc-go/descriptor"
	"github.com/greatliontech/protoc-go/span"
	"github.com/greatliontech/protoc-go/syntax"
	"github.com/greatliontech/protoc-go/token"
	"github.com/greatliontech/protoc-go/wkt"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/descriptorpb"
)

// HoverInfo holds protocol-free hover metadata for the symbol, import, or
// package at a cursor offset.
type HoverInfo struct {
	Span          span.Span
	FullName      protoreflect.FullName
	Kind          compile.SymbolKind
	Signature     string
	Deprecated    bool
	WireInfo      string
	Features      *descriptorpb.FeatureSet
	Documentation string
	Descriptor    protoreflect.Descriptor
}

// Markdown renders h as clean GitHub-flavored Markdown suitable for hover popups.
func (h *HoverInfo) Markdown() string {
	if h == nil {
		return ""
	}
	var b strings.Builder
	if h.Signature != "" {
		b.WriteString("```protobuf\n")
		b.WriteString(h.Signature)
		b.WriteString("\n```")
	}
	if h.Deprecated {
		if b.Len() > 0 {
			b.WriteString("\n\n")
		}
		b.WriteString("*Deprecated*")
	}
	if fld, ok := h.Descriptor.(protoreflect.FieldDescriptor); ok {
		if wireLine := formatFieldWireMarkdown(fld); wireLine != "" {
			if b.Len() > 0 {
				b.WriteString("\n\n")
			}
			b.WriteString(wireLine)
		}
	} else if h.WireInfo != "" {
		if b.Len() > 0 {
			b.WriteString("\n\n")
		}
		b.WriteString("`")
		b.WriteString(h.WireInfo)
		b.WriteString("`")
	}
	if h.Features != nil {
		if featLine := formatHoverFeaturesMarkdown(h.Features, h.Kind, h.Descriptor); featLine != "" {
			if b.Len() > 0 {
				b.WriteString("\n\n")
			}
			b.WriteString(featLine)
		}
	}
	if doc := strings.TrimSpace(h.Documentation); doc != "" {
		if b.Len() > 0 {
			b.WriteString("\n\n---\n\n")
		}
		b.WriteString(doc)
	}
	return b.String()
}

// Hover returns protocol-free signature, wire encoding, resolved FeatureSet,
// and stripped documentation for the entity at byte offset in path, or (nil, nil)
// if offset does not sit on an import, package, or symbol.
func (s *Snapshot) Hover(path string, offset int) (*HoverInfo, error) {
	loc, err := s.Locate(path, offset)
	if err != nil {
		return nil, err
	}

	switch loc.Kind {
	case TargetImport:
		sig := fmt.Sprintf("import %q;", loc.ImportPath)
		var doc string
		var feats *descriptorpb.FeatureSet
		var targetFD protoreflect.FileDescriptor
		if targetTree, tErr := s.Tree(loc.ImportPath); tErr == nil {
			if pkg := filePackage(targetTree); pkg != "" {
				sig = fmt.Sprintf("import %q; // package %s", loc.ImportPath, pkg)
			}
			doc = extractLeadingDocForNode(targetTree, targetTree.Root())
		} else if preDF, ok := s.prebuiltDescriptor(loc.ImportPath); ok {
			targetFD = preDF
			if pkg := preDF.Package(); pkg != "" {
				sig = fmt.Sprintf("import %q; // package %s", loc.ImportPath, pkg)
			}
			feats = preDF.ResolvedFeatures()
			for _, p := range []protoreflect.SourcePath{{descriptor.PathFileSyntax}, {descriptor.PathFilePackage}, nil} {
				sl := preDF.SourceLocations().ByPath(p)
				if sl.LeadingComments != "" {
					doc = normalizeDocLines(sl.LeadingComments)
					break
				}
				if len(sl.LeadingDetachedComments) > 0 {
					doc = normalizeDocLines(sl.LeadingDetachedComments[0])
					break
				}
			}
		}
		if feats == nil || targetFD == nil {
			if s.isUnshadowedCanonicalWKT(loc.ImportPath) {
				if wf, ok := wkt.Lookup(loc.ImportPath); ok {
					targetFD = wf
					if feats == nil {
						feats = wf.ResolvedFeatures()
					}
				}
			} else if compRes, _, cErr := s.compileFilePartial(loc.ImportPath); cErr == nil && compRes != nil && compRes.Set() != nil {
				if df, ok := compRes.Set().FileByPath(loc.ImportPath); ok {
					targetFD = df
					if feats == nil {
						feats = df.ResolvedFeatures()
					}
				}
			}
		}
		return &HoverInfo{
			Span:          loc.RefSpan,
			Signature:     sig,
			Deprecated:    isDescriptorDeprecated(targetFD),
			Features:      feats,
			Documentation: doc,
			Descriptor:    targetFD,
		}, nil

	case TargetPackage:
		return &HoverInfo{
			Span:      loc.RefSpan,
			FullName:  loc.PackageName,
			Kind:      compile.SymbolPackage,
			Signature: fmt.Sprintf("package %s;", loc.PackageName),
		}, nil

	case TargetSymbolDecl, TargetSymbolRef:
		if loc.Symbol == nil {
			return nil, nil
		}
		sym := loc.Symbol
		compRes, _, _ := s.compileFilePartial(path)
		if sym.File != "" && sym.File != path && !sym.IsWKT && s.Exists(sym.File) {
			// Ensure the target symbol's file is also linked if unimported/partial.
			if compRes == nil || compRes.Set() == nil {
				compRes, _, _ = s.compileFilePartial(sym.File)
			} else if _, ok := compRes.Set().FileByPath(sym.File); !ok {
				compRes, _, _ = s.compileFilePartial(sym.File)
			}
		}

		info := &HoverInfo{
			Span:     loc.RefSpan,
			FullName: sym.FullName,
			Kind:     sym.Kind,
		}

		// Extract documentation and CST-fallback deprecation from the defining CST!
		if u, tErr := s.parsedUnit(sym.File); tErr == nil && u != nil {
			decls, indices := u.declarationIndices(sym.FullName)
			for _, idx := range indices {
				d := decls[idx]
				if d.kind == sym.Kind {
					info.Documentation = extractDeclarationDoc(u.structTree(), d.node)
					info.Signature = fallbackCSTSignature(d)
					info.Deprecated = d.deprecated
					break
				}
			}
		}

		// Populate rich protoreflect signature, wire info, and resolved FeatureSet when materialized!
		if desc := s.findReflectDescriptor(sym.FullName, sym.EnumParent, sym.Kind, compRes); desc != nil {
			info.Descriptor = desc
			info.Deprecated = info.Deprecated || s.isSymbolOrGroupDeprecated(sym, sym.FullName, sym.EnumParent, sym.Kind, compRes)
			sig, wire, feats := describeReflectSymbol(desc)
			if sig != "" {
				info.Signature = sig
			}
			info.WireInfo = wire
			info.Features = feats
			if info.Documentation == "" && desc.ParentFile() != nil {
				srcLoc := desc.ParentFile().SourceLocations().ByDescriptor(desc)
				info.Documentation = extractSourceLocationDoc(srcLoc)
			}
			if info.Documentation == "" {
				if fbDesc := s.findReflectDescriptor(sym.FullName, sym.EnumParent, sym.Kind, nil); fbDesc != nil && fbDesc.ParentFile() != nil {
					srcLoc := fbDesc.ParentFile().SourceLocations().ByDescriptor(fbDesc)
					info.Documentation = extractSourceLocationDoc(srcLoc)
				}
			}
		}
		if info.Signature == "" {
			info.Signature = fmt.Sprintf("%s %s", symbolKindLabel(sym.Kind), sym.FullName)
		}
		return info, nil

	default:
		return nil, nil
	}
}

func (s *Snapshot) isSymbolOrGroupDeprecated(
	sym *SymbolInfo,
	fullName protoreflect.FullName,
	enumParent protoreflect.FullName,
	kind compile.SymbolKind,
	compRes *compile.Result,
) bool {
	if isDescriptorDeprecated(s.findReflectDescriptor(fullName, enumParent, kind, compRes)) {
		return true
	}
	if sym != nil {
		if msgFull, fldFull, isGroup := s.resolveGroupDualNames(sym); isGroup {
			if msgFull != fullName && isDescriptorDeprecated(s.findReflectDescriptor(msgFull, "", compile.SymbolMessage, compRes)) {
				return true
			}
			if fldFull != fullName {
				if isDescriptorDeprecated(s.findReflectDescriptor(fldFull, "", compile.SymbolField, compRes)) ||
					isDescriptorDeprecated(s.findReflectDescriptor(fldFull, "", compile.SymbolExtension, compRes)) {
					return true
				}
			}
		}
	}
	return false
}

func isDescriptorDeprecated(d protoreflect.Descriptor) bool {
	if d == nil {
		return false
	}
	switch opts := d.Options().(type) {
	case *descriptorpb.FileOptions:
		return opts.GetDeprecated()
	case *descriptorpb.MessageOptions:
		return opts.GetDeprecated()
	case *descriptorpb.FieldOptions:
		return opts.GetDeprecated()
	case *descriptorpb.EnumOptions:
		return opts.GetDeprecated()
	case *descriptorpb.EnumValueOptions:
		return opts.GetDeprecated()
	case *descriptorpb.ServiceOptions:
		return opts.GetDeprecated()
	case *descriptorpb.MethodOptions:
		return opts.GetDeprecated()
	default:
		return false
	}
}

func extractSourceLocationDoc(sl protoreflect.SourceLocation) string {
	if sl.LeadingComments != "" {
		return normalizeDocLines(sl.LeadingComments)
	}
	if sl.TrailingComments != "" {
		return normalizeDocLines(sl.TrailingComments)
	}
	return ""
}

func (s *Snapshot) findReflectDescriptor(
	fullName protoreflect.FullName,
	enumParent protoreflect.FullName,
	kind compile.SymbolKind,
	compRes *compile.Result,
) protoreflect.Descriptor {
	lookupByFn := func(find func(protoreflect.FullName) (protoreflect.Descriptor, bool)) protoreflect.Descriptor {
		if d, ok := find(fullName); ok && d != nil {
			return d
		}
		// Oneofs are not top-level entries in protoregistry.Files.FindDescriptorByName
		// in all cases — check parent MessageDescriptor.Oneofs() when kind == SymbolOneof!
		if kind == compile.SymbolOneof && fullName.Parent() != "" {
			if pd, ok := find(fullName.Parent()); ok {
				if md, isMsg := pd.(protoreflect.MessageDescriptor); isMsg {
					if od := md.Oneofs().ByName(fullName.Name()); od != nil {
						return od
					}
				}
			}
		}
		if kind == compile.SymbolEnumValue && enumParent != "" {
			if edDesc, ok := find(enumParent); ok {
				if ed, isEnum := edDesc.(protoreflect.EnumDescriptor); isEnum {
					if ev := ed.Values().ByName(fullName.Name()); ev != nil {
						return ev
					}
				}
			}
		}
		return nil
	}

	if compRes != nil && compRes.Set() != nil {
		if d := lookupByFn(func(fn protoreflect.FullName) (protoreflect.Descriptor, bool) {
			desc, err := compRes.Set().FindDescriptorByName(fn)
			return desc, err == nil && desc != nil
		}); d != nil {
			return d
		}
	}
	return lookupByFn(s.findFallbackDescriptorByName)
}

func describeReflectSymbol(d protoreflect.Descriptor) (sig string, wire string, feats *descriptorpb.FeatureSet) {
	switch x := d.(type) {
	case protoreflect.MessageDescriptor:
		prefix := "message"
		if dm, ok := x.(*descriptor.Message); ok {
			feats = dm.ResolvedFeatures()
			switch dm.SymbolVisibility() {
			case descriptorpb.SymbolVisibility_VISIBILITY_EXPORT:
				prefix = "export message"
			case descriptorpb.SymbolVisibility_VISIBILITY_LOCAL:
				prefix = "local message"
			}
		}
		sig = fmt.Sprintf("%s %s", prefix, x.FullName())

	case protoreflect.FieldDescriptor:
		if df, ok := x.(*descriptor.Field); ok {
			feats = df.ResolvedFeatures()
		}
		typeLabel := formatFieldTypeSignature(x)
		if x.IsMap() {
			sig = fmt.Sprintf("%s %s = %d;", typeLabel, x.Name(), x.Number())
		} else if x.IsExtension() {
			card := formatFieldCardPrefix(x, feats)
			extTarget := ""
			if x.ContainingMessage() != nil {
				extTarget = string(x.ContainingMessage().FullName())
			}
			sig = fmt.Sprintf("extend %s { %s%s %s = %d; }", extTarget, card, typeLabel, x.Name(), x.Number())
		} else {
			card := formatFieldCardPrefix(x, feats)
			sig = fmt.Sprintf("%s%s %s = %d;", card, typeLabel, x.Name(), x.Number())
		}
		var parts []string
		parts = append(parts, fmt.Sprintf("tag=%d", x.Number()))
		parts = append(parts, fmt.Sprintf("wire=%s", wireTypeLabel(x.Kind())))
		if x.IsPacked() {
			parts = append(parts, "packed")
		}
		if !x.IsExtension() && x.JSONName() != "" {
			parts = append(parts, fmt.Sprintf("json=%q", x.JSONName()))
		}
		if df, ok := x.(*descriptor.Field); ok && df.HasDefault() && df.RawDefaultValue() != "" {
			parts = append(parts, fmt.Sprintf("default=%s", df.RawDefaultValue()))
		}
		wire = strings.Join(parts, ", ")

	case protoreflect.OneofDescriptor:
		if do, ok := x.(*descriptor.Oneof); ok {
			feats = do.ResolvedFeatures()
		}
		sig = fmt.Sprintf("oneof %s", x.FullName())

	case protoreflect.EnumDescriptor:
		prefix := "enum"
		if de, ok := x.(*descriptor.Enum); ok {
			feats = de.ResolvedFeatures()
			switch de.SymbolVisibility() {
			case descriptorpb.SymbolVisibility_VISIBILITY_EXPORT:
				prefix = "export enum"
			case descriptorpb.SymbolVisibility_VISIBILITY_LOCAL:
				prefix = "local enum"
			}
		}
		sig = fmt.Sprintf("%s %s", prefix, x.FullName())

	case protoreflect.EnumValueDescriptor:
		if dev, ok := x.(*descriptor.EnumValue); ok {
			feats = dev.ResolvedFeatures()
		}
		sig = fmt.Sprintf("%s = %d; // in %s", x.Name(), x.Number(), x.Parent().FullName())
		wire = fmt.Sprintf("value=%d", x.Number())

	case protoreflect.ServiceDescriptor:
		if ds, ok := x.(*descriptor.Service); ok {
			feats = ds.ResolvedFeatures()
		}
		sig = fmt.Sprintf("service %s", x.FullName())

	case protoreflect.MethodDescriptor:
		if dm, ok := x.(*descriptor.Method); ok {
			feats = dm.ResolvedFeatures()
		}
		inStream, outStream := "", ""
		if x.IsStreamingClient() {
			inStream = "stream "
		}
		if x.IsStreamingServer() {
			outStream = "stream "
		}
		var inName, outName protoreflect.FullName
		if x.Input() != nil {
			inName = x.Input().FullName()
		}
		if x.Output() != nil {
			outName = x.Output().FullName()
		}
		sig = fmt.Sprintf("rpc %s(%s%s) returns (%s%s);", x.Name(), inStream, inName, outStream, outName)
	}
	return sig, wire, feats
}

func formatFieldCardPrefix(fd protoreflect.FieldDescriptor, _ *descriptorpb.FeatureSet) string {
	switch fd.Cardinality() {
	case protoreflect.Repeated:
		return "repeated "
	case protoreflect.Required:
		return "required "
	default:
		if fd.HasPresence() &&
			(fd.ContainingOneof() == nil || fd.ContainingOneof().IsSynthetic()) &&
			fd.Message() == nil {
			return "optional "
		}
		return ""
	}
}

func formatFieldTypeSignature(fd protoreflect.FieldDescriptor) string {
	if fd.IsMap() {
		return fmt.Sprintf("map<%s, %s>", formatFieldTypeSignature(fd.MapKey()), formatFieldTypeSignature(fd.MapValue()))
	}
	switch fd.Kind() {
	case protoreflect.MessageKind, protoreflect.GroupKind:
		if fd.Message() != nil {
			return string(fd.Message().FullName())
		}
		return "message"
	case protoreflect.EnumKind:
		if fd.Enum() != nil {
			return string(fd.Enum().FullName())
		}
		return "enum"
	default:
		return fd.Kind().String()
	}
}

func wireTypeLabel(k protoreflect.Kind) string {
	switch k {
	case protoreflect.BoolKind, protoreflect.EnumKind,
		protoreflect.Int32Kind, protoreflect.Sint32Kind, protoreflect.Uint32Kind,
		protoreflect.Int64Kind, protoreflect.Sint64Kind, protoreflect.Uint64Kind:
		return "varint"
	case protoreflect.Fixed32Kind, protoreflect.Sfixed32Kind, protoreflect.FloatKind:
		return "fixed32"
	case protoreflect.Fixed64Kind, protoreflect.Sfixed64Kind, protoreflect.DoubleKind:
		return "fixed64"
	case protoreflect.GroupKind:
		return "start_group"
	default:
		return "bytes"
	}
}

func formatFieldWireMarkdown(fld protoreflect.FieldDescriptor) string {
	if fld == nil {
		return ""
	}
	packed := ""
	if fld.IsList() && fld.IsPacked() {
		packed = " (`packed = true`, wire `LEN`)"
	}
	return fmt.Sprintf("**Wire:** tag `%d`, kind `%s` (wire `%s`), cardinality `%s`%s",
		fld.Number(), fld.Kind().String(), protoWireEncodingName(fld.Kind()), fld.Cardinality().String(), packed)
}

func protoWireEncodingName(k protoreflect.Kind) string {
	switch k {
	case protoreflect.BoolKind, protoreflect.EnumKind,
		protoreflect.Int32Kind, protoreflect.Int64Kind,
		protoreflect.Uint32Kind, protoreflect.Uint64Kind,
		protoreflect.Sint32Kind, protoreflect.Sint64Kind:
		return "VARINT"
	case protoreflect.Fixed64Kind, protoreflect.Sfixed64Kind, protoreflect.DoubleKind:
		return "I64"
	case protoreflect.Fixed32Kind, protoreflect.Sfixed32Kind, protoreflect.FloatKind:
		return "I32"
	case protoreflect.GroupKind:
		return "SGROUP/EGROUP"
	default:
		return "LEN"
	}
}

func formatHoverFeaturesMarkdown(fs *descriptorpb.FeatureSet, kind compile.SymbolKind, desc protoreflect.Descriptor) string {
	if fs == nil || kind.IsPackage() {
		return ""
	}
	var pairs []string
	addIf := func(cond bool, key, val string) {
		if cond {
			pairs = append(pairs, fmt.Sprintf("`%s=%s`", key, val))
		}
	}
	switch kind {
	case compile.SymbolField, compile.SymbolExtension:
		addIf(fs.FieldPresence != nil, "field_presence", fs.GetFieldPresence().String())
		addIf(fs.RepeatedFieldEncoding != nil, "repeated_field_encoding", fs.GetRepeatedFieldEncoding().String())
		addIf(fs.Utf8Validation != nil, "utf8_validation", fs.GetUtf8Validation().String())
		addIf(fs.MessageEncoding != nil, "message_encoding", fs.GetMessageEncoding().String())
	case compile.SymbolEnum:
		addIf(fs.EnumType != nil, "enum_type", fs.GetEnumType().String())
	case compile.SymbolMessage:
		addIf(fs.MessageEncoding != nil, "message_encoding", fs.GetMessageEncoding().String())
		addIf(fs.JsonFormat != nil, "json_format", fs.GetJsonFormat().String())
	default:
		if _, isFile := desc.(protoreflect.FileDescriptor); isFile {
			addIf(fs.FieldPresence != nil, "field_presence", fs.GetFieldPresence().String())
			addIf(fs.EnumType != nil, "enum_type", fs.GetEnumType().String())
			addIf(fs.RepeatedFieldEncoding != nil, "repeated_field_encoding", fs.GetRepeatedFieldEncoding().String())
			addIf(fs.Utf8Validation != nil, "utf8_validation", fs.GetUtf8Validation().String())
			addIf(fs.MessageEncoding != nil, "message_encoding", fs.GetMessageEncoding().String())
			addIf(fs.JsonFormat != nil, "json_format", fs.GetJsonFormat().String())
		} else {
			return ""
		}
	}
	if len(pairs) == 0 {
		return ""
	}
	return "**Features:** " + strings.Join(pairs, ", ")
}

func fallbackCSTSignature(d cstDeclEntry) string {
	switch d.kind {
	case compile.SymbolMessage:
		return fmt.Sprintf("message %s", d.fullName)
	case compile.SymbolEnum:
		return fmt.Sprintf("enum %s", d.fullName)
	case compile.SymbolEnumValue:
		if ev, ok := syntax.CastEnumValueDecl(d.node); ok {
			if el, nOK := ev.NumberElement(); nOK {
				return fmt.Sprintf("%s = %s;", d.name, strings.TrimSpace(elementText(el)))
			}
		}
		return d.name
	case compile.SymbolField, compile.SymbolExtension:
		if fd, ok := syntax.CastFieldDecl(d.node); ok {
			tName := "unknown"
			if mt, mOK := fd.MapType(); mOK {
				var ktStr, vtStr string
				if kt, kOK := mt.KeyType(); kOK {
					ktStr = kt.Text()
				}
				if vt, vOK := mt.ValueType(); vOK {
					vtStr = vt.Text()
				}
				tName = fmt.Sprintf("map<%s, %s>", ktStr, vtStr)
			} else if tr, tOK := fd.TypeRef(); tOK {
				tName = tr.Text()
			}
			if tag, tagOK := fd.TagToken(); tagOK {
				return fmt.Sprintf("%s %s = %s;", tName, d.name, tag.Text())
			}
			return fmt.Sprintf("%s %s;", tName, d.name)
		}
		return fmt.Sprintf("field %s", d.fullName)
	case compile.SymbolOneof:
		return fmt.Sprintf("oneof %s", d.fullName)
	case compile.SymbolService:
		return fmt.Sprintf("service %s", d.fullName)
	case compile.SymbolMethod:
		return fmt.Sprintf("rpc %s", d.fullName)
	default:
		return string(d.fullName)
	}
}

func extractDeclarationDoc(_ *syntax.Tree, declNode cst.Node) string {
	firstTok, ok := declNode.FirstToken()
	if !ok {
		return ""
	}
	if _, _, lead := cst.HarvestBetween(cst.Token{}, firstTok); strings.TrimSpace(lead) != "" {
		return normalizeDocLines(lead)
	}
	// Fallback to trailing inline comment on the declaration's closing `;` or `{`!
	for tok := range declNode.ChildTokens() {
		if tok.Kind() == token.KindSymbol && (tok.Text() == ";" || tok.Text() == "{") {
			for tr := range tok.Trailing() {
				switch tr.Kind() {
				case token.TriviaLineComment:
					return normalizeDocLines(cst.StripLineComment(tr.Text(), false))
				case token.TriviaBlockComment:
					return normalizeDocLines(cst.StripBlockComment(tr.Text()))
				}
			}
			break
		}
	}
	return ""
}

func extractLeadingDocForNode(_ *syntax.Tree, n cst.Node) string {
	firstTok, ok := n.FirstToken()
	if !ok {
		return ""
	}
	_, _, lead := cst.HarvestBetween(cst.Token{}, firstTok)
	return normalizeDocLines(lead)
}

func normalizeDocLines(raw string) string {
	trimmed := strings.TrimRight(raw, "\r\n\t ")
	if trimmed == "" {
		return ""
	}
	lines := strings.Split(trimmed, "\n")
	for i, line := range lines {
		lines[i] = strings.TrimRight(strings.TrimPrefix(line, " "), "\r\t ")
	}
	return strings.TrimSpace(strings.Join(lines, "\n"))
}

func elementText(el cst.Element) string {
	if tok, ok := el.AsToken(); ok {
		return tok.Text()
	}
	if nd, ok := el.AsNode(); ok {
		return string(nd.Green().Bytes())
	}
	return ""
}

func symbolKindLabel(k compile.SymbolKind) string {
	switch k {
	case compile.SymbolMessage:
		return "message"
	case compile.SymbolEnum:
		return "enum"
	case compile.SymbolEnumValue:
		return "enum value"
	case compile.SymbolField:
		return "field"
	case compile.SymbolExtension:
		return "extension"
	case compile.SymbolOneof:
		return "oneof"
	case compile.SymbolService:
		return "service"
	case compile.SymbolMethod:
		return "rpc"
	case compile.SymbolPackage, compile.SymbolSubpackage:
		return "package"
	default:
		return "symbol"
	}
}
