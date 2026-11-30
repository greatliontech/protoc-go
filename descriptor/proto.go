package descriptor

import (
	"math"
	"slices"
	"strconv"
	"strings"

	"github.com/greatliontech/protoc-go/token"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/descriptorpb"
)

// ToFileDescriptorProto copies any protoreflect.FileDescriptor into a lossless
// google.protobuf.FileDescriptorProto, preserving weak_dependency,
// public_dependency, option_dependency, edition, visibility, proto3_optional,
// Edition field label/type restoration, default_value, json_name, and SourceCodeInfo.
func ToFileDescriptorProto(file protoreflect.FileDescriptor) *descriptorpb.FileDescriptorProto {
	if file == nil {
		return nil
	}
	desc := file
	if fi, ok := file.(protoreflect.FileImport); ok {
		desc = fi.FileDescriptor
	}

	fConcrete, isOurFile := desc.(*File)
	var fopts *descriptorpb.FileOptions
	if isOurFile {
		fopts = cloneOptions(fConcrete.opts)
	} else {
		fopts = proto.Clone(desc.Options()).(*descriptorpb.FileOptions)
	}
	p := &descriptorpb.FileDescriptorProto{
		Name:    proto.String(desc.Path()),
		Options: fopts,
	}
	if desc.Package() != "" {
		p.Package = proto.String(string(desc.Package()))
	}

	imports := desc.Imports()
	for i := range imports.Len() {
		imp := imports.Get(i)
		p.Dependency = append(p.Dependency, imp.Path())
		if imp.IsPublic {
			p.PublicDependency = append(p.PublicDependency, int32(i))
		}
		if imp.IsWeak {
			p.WeakDependency = append(p.WeakDependency, int32(i))
		}
	}

	for i, optImps := 0, OptionImports(desc); i < optImps.Len(); i++ {
		p.OptionDependency = append(p.OptionDependency, optImps.Get(i).Path())
	}

	locs := desc.SourceLocations()
	if locs.Len() > 0 || (isOurFile && fConcrete.hasSourceCodeInfo) {
		p.SourceCodeInfo = &descriptorpb.SourceCodeInfo{
			Location: make([]*descriptorpb.SourceCodeInfo_Location, 0, locs.Len()),
		}
		for i := range locs.Len() {
			loc := locs.Get(i)
			lp := &descriptorpb.SourceCodeInfo_Location{
				Path:                    slices.Clone([]int32(loc.Path)),
				LeadingDetachedComments: slices.Clone(loc.LeadingDetachedComments),
			}
			emitSpan := !isOurFile || (i < len(fConcrete.locations.hasSpan) && fConcrete.locations.hasSpan[i])
			if emitSpan {
				if loc.StartLine == loc.EndLine {
					lp.Span = []int32{int32(loc.StartLine), int32(loc.StartColumn), int32(loc.EndColumn)}
				} else {
					lp.Span = []int32{int32(loc.StartLine), int32(loc.StartColumn), int32(loc.EndLine), int32(loc.EndColumn)}
				}
			}
			if loc.LeadingComments != "" {
				lp.LeadingComments = proto.String(loc.LeadingComments)
			}
			if loc.TrailingComments != "" {
				lp.TrailingComments = proto.String(loc.TrailingComments)
			}
			p.SourceCodeInfo.Location = append(p.SourceCodeInfo.Location, lp)
		}
	}

	for i, msgs := 0, desc.Messages(); i < msgs.Len(); i++ {
		p.MessageType = append(p.MessageType, ToDescriptorProto(msgs.Get(i)))
	}
	for i, enums := 0, desc.Enums(); i < enums.Len(); i++ {
		p.EnumType = append(p.EnumType, ToEnumDescriptorProto(enums.Get(i)))
	}
	for i, svcs := 0, desc.Services(); i < svcs.Len(); i++ {
		p.Service = append(p.Service, ToServiceDescriptorProto(svcs.Get(i)))
	}
	for i, exts := 0, desc.Extensions(); i < exts.Len(); i++ {
		p.Extension = append(p.Extension, ToFieldDescriptorProto(exts.Get(i)))
	}

	switch desc.Syntax() {
	case protoreflect.Proto3:
		p.Syntax = proto.String("proto3")
	case protoreflect.Editions:
		p.Syntax = proto.String("editions")
		if edIface, ok := desc.(interface{ Edition() int32 }); ok {
			p.Edition = descriptorpb.Edition(edIface.Edition()).Enum()
		}
	case protoreflect.Proto2:
		// Proto2 always omits syntax on linked FileDescriptorProto outputs.
	default:
		if f, ok := desc.(*File); ok {
			p.Syntax, p.Edition = f.ed.DescriptorSyntaxAndEdition()
		}
	}

	return p
}

// ToDescriptorProto copies message into a google.protobuf.DescriptorProto.
func ToDescriptorProto(message protoreflect.MessageDescriptor) *descriptorpb.DescriptorProto {
	if message == nil {
		return nil
	}
	mConcrete, isOurMsg := message.(*Message)
	var mopts *descriptorpb.MessageOptions
	if isOurMsg {
		mopts = cloneOptions(mConcrete.opts)
	} else {
		mopts = proto.Clone(message.Options()).(*descriptorpb.MessageOptions)
	}
	p := &descriptorpb.DescriptorProto{
		Name:    proto.String(string(message.Name())),
		Options: mopts,
	}
	for i, fields := 0, message.Fields(); i < fields.Len(); i++ {
		p.Field = append(p.Field, ToFieldDescriptorProto(fields.Get(i)))
	}
	for i, exts := 0, message.Extensions(); i < exts.Len(); i++ {
		p.Extension = append(p.Extension, ToFieldDescriptorProto(exts.Get(i)))
	}
	for i, nested := 0, message.Messages(); i < nested.Len(); i++ {
		p.NestedType = append(p.NestedType, ToDescriptorProto(nested.Get(i)))
	}
	for i, enums := 0, message.Enums(); i < enums.Len(); i++ {
		p.EnumType = append(p.EnumType, ToEnumDescriptorProto(enums.Get(i)))
	}
	for i, xranges := 0, message.ExtensionRanges(); i < xranges.Len(); i++ {
		xr := xranges.Get(i)
		var xopts *descriptorpb.ExtensionRangeOptions
		if isOurMsg {
			if i < len(mConcrete.extRangeOpts) {
				xopts = cloneOptions(mConcrete.extRangeOpts[i])
			}
		} else {
			xopts = proto.Clone(message.ExtensionRangeOptions(i)).(*descriptorpb.ExtensionRangeOptions)
		}
		p.ExtensionRange = append(p.ExtensionRange, &descriptorpb.DescriptorProto_ExtensionRange{
			Start:   proto.Int32(int32(xr[0])),
			End:     proto.Int32(int32(xr[1])),
			Options: xopts,
		})
	}
	for i, oneofs := 0, message.Oneofs(); i < oneofs.Len(); i++ {
		p.OneofDecl = append(p.OneofDecl, ToOneofDescriptorProto(oneofs.Get(i)))
	}
	for i, rranges := 0, message.ReservedRanges(); i < rranges.Len(); i++ {
		rr := rranges.Get(i)
		p.ReservedRange = append(p.ReservedRange, &descriptorpb.DescriptorProto_ReservedRange{
			Start: proto.Int32(int32(rr[0])),
			End:   proto.Int32(int32(rr[1])),
		})
	}
	for i, rnames := 0, message.ReservedNames(); i < rnames.Len(); i++ {
		p.ReservedName = append(p.ReservedName, string(rnames.Get(i)))
	}
	if vis, ok := message.(interface{ Visibility() int32 }); ok {
		if v := vis.Visibility(); v > 0 {
			p.Visibility = descriptorpb.SymbolVisibility(v).Enum()
		}
	}
	return p
}

// ToFieldDescriptorProto copies field into a google.protobuf.FieldDescriptorProto.
func ToFieldDescriptorProto(field protoreflect.FieldDescriptor) *descriptorpb.FieldDescriptorProto {
	if field == nil {
		return nil
	}
	var fopts *descriptorpb.FieldOptions
	if fc, ok := field.(*Field); ok {
		fopts = cloneOptions(fc.opts)
	} else {
		fopts = proto.Clone(field.Options()).(*descriptorpb.FieldOptions)
	}
	p := &descriptorpb.FieldDescriptorProto{
		Name:    proto.String(string(field.Name())),
		Number:  proto.Int32(int32(field.Number())),
		Label:   descriptorpb.FieldDescriptorProto_Label(field.Cardinality()).Enum(),
		Options: fopts,
	}
	if field.IsExtension() {
		p.Extendee = descriptorFullNamePtr(field.ContainingMessage())
	}
	if field.Kind().IsValid() {
		p.Type = descriptorpb.FieldDescriptorProto_Type(field.Kind()).Enum()
	}
	if field.Enum() != nil {
		p.TypeName = descriptorFullNamePtr(field.Enum())
	} else if field.Message() != nil {
		p.TypeName = descriptorFullNamePtr(field.Message())
	}
	if field.HasJSONName() {
		if f, ok := field.(*Field); ok {
			p.JsonName = proto.String(f.protoJSONName)
		} else if field.IsExtension() {
			p.JsonName = proto.String(DefaultJSONName(string(field.Name())))
		} else {
			p.JsonName = proto.String(field.JSONName())
		}
	}
	if field.Syntax() == protoreflect.Proto3 && field.HasOptionalKeyword() {
		p.Proto3Optional = proto.Bool(true)
	}
	if field.Syntax() == protoreflect.Editions {
		// Restore wire-level TYPE_MESSAGE and LABEL_OPTIONAL on Editions fields
		// whose in-memory descriptors promoted DELIMITED -> GroupKind or
		// LEGACY_REQUIRED -> Required.
		if p.GetType() == descriptorpb.FieldDescriptorProto_TYPE_GROUP {
			p.Type = descriptorpb.FieldDescriptorProto_TYPE_MESSAGE.Enum()
		}
		if p.GetLabel() == descriptorpb.FieldDescriptorProto_LABEL_REQUIRED {
			p.Label = descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum()
		}
	}
	if field.HasDefault() {
		p.DefaultValue = proto.String(FormatDefaultValue(field.Default(), field.DefaultEnumValue(), field.Kind()))
	}
	if oneof := field.ContainingOneof(); oneof != nil {
		p.OneofIndex = proto.Int32(int32(oneof.Index()))
	}
	return p
}

// ToOneofDescriptorProto copies oneof into a google.protobuf.OneofDescriptorProto.
func ToOneofDescriptorProto(oneof protoreflect.OneofDescriptor) *descriptorpb.OneofDescriptorProto {
	if oneof == nil {
		return nil
	}
	var oopts *descriptorpb.OneofOptions
	if oc, ok := oneof.(*Oneof); ok {
		oopts = cloneOptions(oc.opts)
	} else {
		oopts = proto.Clone(oneof.Options()).(*descriptorpb.OneofOptions)
	}
	return &descriptorpb.OneofDescriptorProto{
		Name:    proto.String(string(oneof.Name())),
		Options: oopts,
	}
}

// ToEnumDescriptorProto copies enum into a google.protobuf.EnumDescriptorProto.
func ToEnumDescriptorProto(enum protoreflect.EnumDescriptor) *descriptorpb.EnumDescriptorProto {
	if enum == nil {
		return nil
	}
	var eopts *descriptorpb.EnumOptions
	if ec, ok := enum.(*Enum); ok {
		eopts = cloneOptions(ec.opts)
	} else {
		eopts = proto.Clone(enum.Options()).(*descriptorpb.EnumOptions)
	}
	p := &descriptorpb.EnumDescriptorProto{
		Name:    proto.String(string(enum.Name())),
		Options: eopts,
	}
	for i, vals := 0, enum.Values(); i < vals.Len(); i++ {
		p.Value = append(p.Value, ToEnumValueDescriptorProto(vals.Get(i)))
	}
	for i, rranges := 0, enum.ReservedRanges(); i < rranges.Len(); i++ {
		rr := rranges.Get(i)
		p.ReservedRange = append(p.ReservedRange, &descriptorpb.EnumDescriptorProto_EnumReservedRange{
			Start: proto.Int32(int32(rr[0])),
			End:   proto.Int32(int32(rr[1])),
		})
	}
	for i, rnames := 0, enum.ReservedNames(); i < rnames.Len(); i++ {
		p.ReservedName = append(p.ReservedName, string(rnames.Get(i)))
	}
	if vis, ok := enum.(interface{ Visibility() int32 }); ok {
		if v := vis.Visibility(); v > 0 {
			p.Visibility = descriptorpb.SymbolVisibility(v).Enum()
		}
	}
	return p
}

// ToEnumValueDescriptorProto copies value into a google.protobuf.EnumValueDescriptorProto.
func ToEnumValueDescriptorProto(value protoreflect.EnumValueDescriptor) *descriptorpb.EnumValueDescriptorProto {
	if value == nil {
		return nil
	}
	var vopts *descriptorpb.EnumValueOptions
	if vc, ok := value.(*EnumValue); ok {
		vopts = cloneOptions(vc.opts)
	} else {
		vopts = proto.Clone(value.Options()).(*descriptorpb.EnumValueOptions)
	}
	return &descriptorpb.EnumValueDescriptorProto{
		Name:    proto.String(string(value.Name())),
		Number:  proto.Int32(int32(value.Number())),
		Options: vopts,
	}
}

// ToServiceDescriptorProto copies service into a google.protobuf.ServiceDescriptorProto.
func ToServiceDescriptorProto(service protoreflect.ServiceDescriptor) *descriptorpb.ServiceDescriptorProto {
	if service == nil {
		return nil
	}
	var sopts *descriptorpb.ServiceOptions
	if sc, ok := service.(*Service); ok {
		sopts = cloneOptions(sc.opts)
	} else {
		sopts = proto.Clone(service.Options()).(*descriptorpb.ServiceOptions)
	}
	p := &descriptorpb.ServiceDescriptorProto{
		Name:    proto.String(string(service.Name())),
		Options: sopts,
	}
	for i, methods := 0, service.Methods(); i < methods.Len(); i++ {
		p.Method = append(p.Method, ToMethodDescriptorProto(methods.Get(i)))
	}
	return p
}

// ToMethodDescriptorProto copies method into a google.protobuf.MethodDescriptorProto.
func ToMethodDescriptorProto(method protoreflect.MethodDescriptor) *descriptorpb.MethodDescriptorProto {
	if method == nil {
		return nil
	}
	var mopts *descriptorpb.MethodOptions
	if mc, ok := method.(*Method); ok {
		mopts = cloneOptions(mc.opts)
	} else {
		mopts = proto.Clone(method.Options()).(*descriptorpb.MethodOptions)
	}
	p := &descriptorpb.MethodDescriptorProto{
		Name:       proto.String(string(method.Name())),
		InputType:  descriptorFullNamePtr(method.Input()),
		OutputType: descriptorFullNamePtr(method.Output()),
		Options:    mopts,
	}
	if method.IsStreamingClient() {
		p.ClientStreaming = proto.Bool(true)
	}
	if method.IsStreamingServer() {
		p.ServerStreaming = proto.Bool(true)
	}
	return p
}

// DefaultJSONName computes the canonical Protocol Buffers JSON camelCase field
// name, capitalizing ASCII lowercase letters immediately following '_' while
// preserving the case of the leading character when not preceded by '_'.
func DefaultJSONName(fieldName string) string {
	var b strings.Builder
	b.Grow(len(fieldName))
	capNext := false
	for i := range len(fieldName) {
		c := fieldName[i]
		if c == '_' {
			capNext = true
			continue
		}
		if capNext {
			if c >= 'a' && c <= 'z' {
				c -= 'a' - 'A'
			}
			capNext = false
		}
		b.WriteByte(c)
	}
	return b.String()
}

// FormatDefaultValue formats a protoreflect.Value into its canonical
// FieldDescriptorProto.default_value string representation (including C-escaped
// ASCII for TYPE_BYTES).
func FormatDefaultValue(
	v protoreflect.Value,
	ev protoreflect.EnumValueDescriptor,
	kind protoreflect.Kind,
) string {
	switch kind {
	case protoreflect.BoolKind:
		if v.Bool() {
			return "true"
		}
		return "false"
	case protoreflect.EnumKind:
		if ev != nil {
			return string(ev.Name())
		}
		return strconv.FormatInt(int64(v.Enum()), 10)
	case protoreflect.Int32Kind, protoreflect.Sint32Kind, protoreflect.Sfixed32Kind,
		protoreflect.Int64Kind, protoreflect.Sint64Kind, protoreflect.Sfixed64Kind:
		return strconv.FormatInt(v.Int(), 10)
	case protoreflect.Uint32Kind, protoreflect.Fixed32Kind,
		protoreflect.Uint64Kind, protoreflect.Fixed64Kind:
		return strconv.FormatUint(v.Uint(), 10)
	case protoreflect.FloatKind:
		f := float32(v.Float())
		switch {
		case math.IsNaN(float64(f)):
			return "nan"
		case math.IsInf(float64(f), 1):
			return "inf"
		case math.IsInf(float64(f), -1):
			return "-inf"
		default:
			s := strconv.FormatFloat(float64(f), 'g', 6, 64)
			if parsed, err := strconv.ParseFloat(s, 32); err != nil || float32(parsed) != f {
				s = strconv.FormatFloat(float64(f), 'g', 9, 64)
			}
			return s
		}
	case protoreflect.DoubleKind:
		d := v.Float()
		switch {
		case math.IsNaN(d):
			return "nan"
		case math.IsInf(d, 1):
			return "inf"
		case math.IsInf(d, -1):
			return "-inf"
		default:
			s := strconv.FormatFloat(d, 'g', 15, 64)
			if parsed, err := strconv.ParseFloat(s, 64); err != nil || parsed != d {
				s = strconv.FormatFloat(d, 'g', 17, 64)
			}
			return s
		}
	case protoreflect.StringKind:
		return v.String()
	case protoreflect.BytesKind:
		return token.CEscapeBytes(v.Bytes())
	default:
		return ""
	}
}

func descriptorFullNamePtr(d protoreflect.Descriptor) *string {
	if d == nil {
		return nil
	}
	return proto.String("." + string(d.FullName()))
}
