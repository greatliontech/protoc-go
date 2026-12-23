package descriptor

import (
	"cmp"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"

	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/reflect/protoregistry"
	"google.golang.org/protobuf/runtime/protoiface"
	"google.golang.org/protobuf/runtime/protoimpl"
	"google.golang.org/protobuf/types/dynamicpb"
)

const (
	msFieldItem    protowire.Number = 1
	msFieldTypeID  protowire.Number = 2
	msFieldMessage protowire.Number = 3
)

// IsMessageSetDescriptor reports whether md uses MessageSet wire framing.
func IsMessageSetDescriptor(md protoreflect.MessageDescriptor) bool {
	if md == nil {
		return false
	}
	xmd, ok := md.(interface{ IsMessageSet() bool })
	return ok && xmd.IsMessageSet()
}

// IsMessageSetTypeExtension reports whether xd is a nested optional message
// extension extending a MessageSet whose payload type is its enclosing message
// (enabling `[pkg.ExtMsg]` type-name syntax).
func IsMessageSetTypeExtension(xd protoreflect.FieldDescriptor) bool {
	if xd == nil || !xd.IsExtension() {
		return false
	}
	if !IsMessageSetDescriptor(xd.ContainingMessage()) {
		return false
	}
	if xd.Cardinality() != protoreflect.Optional || xd.Kind() != protoreflect.MessageKind || xd.Message() == nil {
		return false
	}
	return xd.FullName().Parent() == xd.Message().FullName()
}

// Types is an isolated runtime MessageTypeResolver and ExtensionTypeResolver
// supporting Edition 2026 and MessageSet wire codecs without global registry access.
type Types struct {
	messagesByName      map[protoreflect.FullName]protoreflect.MessageType
	enumsByName         map[protoreflect.FullName]protoreflect.EnumType
	extsByName          map[protoreflect.FullName]protoreflect.ExtensionType
	msgSetExtByMsgName  map[protoreflect.FullName]protoreflect.ExtensionType
	msgSetExtByPair     map[[2]protoreflect.FullName]protoreflect.ExtensionType
	extsByMessageNumber map[protoreflect.FullName]map[protoreflect.FieldNumber]protoreflect.ExtensionType
}

// NewTypes constructs an isolated *Types registry populated recursively from files.
func NewTypes(files ...protoreflect.FileDescriptor) (*Types, error) {
	t := &Types{
		messagesByName:      make(map[protoreflect.FullName]protoreflect.MessageType),
		enumsByName:         make(map[protoreflect.FullName]protoreflect.EnumType),
		extsByName:          make(map[protoreflect.FullName]protoreflect.ExtensionType),
		msgSetExtByMsgName:  make(map[protoreflect.FullName]protoreflect.ExtensionType),
		msgSetExtByPair:     make(map[[2]protoreflect.FullName]protoreflect.ExtensionType),
		extsByMessageNumber: make(map[protoreflect.FullName]map[protoreflect.FieldNumber]protoreflect.ExtensionType),
	}
	for _, rawF := range files {
		f := unwrapFileDescriptor(rawF)
		if f == nil || f.IsPlaceholder() {
			continue
		}
		if err := t.registerFile(f); err != nil {
			return nil, err
		}
	}
	return t, nil
}

func (t *Types) registerFile(f protoreflect.FileDescriptor) error {
	for i, enums := 0, f.Enums(); i < enums.Len(); i++ {
		t.registerEnum(enums.Get(i))
	}
	for i, exts := 0, f.Extensions(); i < exts.Len(); i++ {
		t.registerExtension(exts.Get(i))
	}
	for i, msgs := 0, f.Messages(); i < msgs.Len(); i++ {
		t.registerMessageTree(msgs.Get(i))
	}
	return nil
}

func (t *Types) registerEnum(ed protoreflect.EnumDescriptor) {
	if _, exists := t.enumsByName[ed.FullName()]; !exists {
		t.enumsByName[ed.FullName()] = dynamicpb.NewEnumType(ed)
	}
}

func (t *Types) registerMessageTree(md protoreflect.MessageDescriptor) {
	t.registerMessageTreeDepth(md, 0)
}

func (t *Types) registerMessageTreeDepth(md protoreflect.MessageDescriptor, depth int) {
	if md == nil || depth > maxDescriptorMessageDepth {
		return
	}
	if _, exists := t.messagesByName[md.FullName()]; !exists {
		t.messagesByName[md.FullName()] = NewMessageType(md)
	}
	for i, enums := 0, md.Enums(); i < enums.Len(); i++ {
		t.registerEnum(enums.Get(i))
	}
	for i, exts := 0, md.Extensions(); i < exts.Len(); i++ {
		xd := exts.Get(i)
		xt := t.registerExtension(xd)
		if IsMessageSetTypeExtension(xd) {
			if _, exists := t.msgSetExtByMsgName[md.FullName()]; !exists {
				t.msgSetExtByMsgName[md.FullName()] = xt
			}
			pair := [2]protoreflect.FullName{xd.ContainingMessage().FullName(), md.FullName()}
			if _, exists := t.msgSetExtByPair[pair]; !exists {
				t.msgSetExtByPair[pair] = xt
			}
		}
	}
	for i, nested := 0, md.Messages(); i < nested.Len(); i++ {
		t.registerMessageTreeDepth(nested.Get(i), depth+1)
	}
}

func (t *Types) registerExtension(xd protoreflect.ExtensionDescriptor) protoreflect.ExtensionType {
	var xt protoreflect.ExtensionType
	if existing, ok := t.extsByName[xd.FullName()]; ok {
		if SameExtensionDescriptor(existing.TypeDescriptor(), xd) {
			return existing
		}
		xt = NewExtensionType(xd)
	} else {
		xt = NewExtensionType(xd)
		t.extsByName[xd.FullName()] = xt
	}
	if extendee := xd.ContainingMessage(); extendee != nil {
		byNum := t.extsByMessageNumber[extendee.FullName()]
		if byNum == nil {
			byNum = make(map[protoreflect.FieldNumber]protoreflect.ExtensionType)
			t.extsByMessageNumber[extendee.FullName()] = byNum
		}
		if _, exists := byNum[xd.Number()]; !exists {
			byNum[xd.Number()] = xt
		}
	}
	return xt
}

// FindMessageByName looks up a registered message type by fully qualified name.
func (t *Types) FindMessageByName(message protoreflect.FullName) (protoreflect.MessageType, error) {
	if t == nil {
		return nil, protoregistry.NotFound
	}
	if mt, ok := t.messagesByName[message]; ok {
		return mt, nil
	}
	return nil, protoregistry.NotFound
}

// FindMessageByURL looks up a registered message type by google.protobuf.Any
// type URL (extracting the full message name after the final '/').
func (t *Types) FindMessageByURL(url string) (protoreflect.MessageType, error) {
	if t == nil {
		return nil, protoregistry.NotFound
	}
	name := protoreflect.FullName(url)
	if idx := strings.LastIndexByte(url, '/'); idx >= 0 {
		name = protoreflect.FullName(url[idx+1:])
	}
	return t.FindMessageByName(name)
}

// FindEnumByName looks up a registered enum type by fully qualified name.
func (t *Types) FindEnumByName(enum protoreflect.FullName) (protoreflect.EnumType, error) {
	if t == nil {
		return nil, protoregistry.NotFound
	}
	if et, ok := t.enumsByName[enum]; ok {
		return et, nil
	}
	return nil, protoregistry.NotFound
}

// FindExtensionByName looks up a registered extension by its full extension
// name or, for MessageSet extensions, by its enclosing message full name
// (`[pkg.ExtMsg]`).
func (t *Types) FindExtensionByName(field protoreflect.FullName) (protoreflect.ExtensionType, error) {
	if t == nil {
		return nil, protoregistry.NotFound
	}
	if xt, ok := t.extsByName[field]; ok {
		return xt, nil
	}
	if xt, ok := t.msgSetExtByMsgName[field]; ok {
		return xt, nil
	}
	return nil, protoregistry.NotFound
}

// FindMessageSetExtension looks up a nested MessageSet type-name extension on
// message targeting the specific MessageSet extendee (`[pkg.ExtMsg]`).
func (t *Types) FindMessageSetExtension(
	extendee protoreflect.FullName,
	message protoreflect.FullName,
) (protoreflect.ExtensionType, error) {
	if t == nil {
		return nil, protoregistry.NotFound
	}
	if xt, ok := t.msgSetExtByPair[[2]protoreflect.FullName{extendee, message}]; ok {
		return xt, nil
	}
	return nil, protoregistry.NotFound
}

// FindExtensionByNumber looks up a registered extension by extendee message full
// name and tag number.
func (t *Types) FindExtensionByNumber(
	message protoreflect.FullName,
	field protoreflect.FieldNumber,
) (protoreflect.ExtensionType, error) {
	if t == nil {
		return nil, protoregistry.NotFound
	}
	if xt, ok := t.extsByMessageNumber[message][field]; ok {
		return xt, nil
	}
	return nil, protoregistry.NotFound
}

// NewMessage constructs a new mutable dynamic protoreflect.Message for md,
// equipped with MessageSet wire methods when IsMessageSetDescriptor(md) is true.
func NewMessage(md protoreflect.MessageDescriptor) protoreflect.Message {
	return newDynamicMessage(md, false)
}

// NewMessageType constructs a protoreflect.MessageType (and MessageFieldTypes)
// for md with MessageSet wire support.
func NewMessageType(md protoreflect.MessageDescriptor) protoreflect.MessageType {
	return messageType{desc: md}
}

type messageType struct {
	desc protoreflect.MessageDescriptor
}

func (mt messageType) New() protoreflect.Message                  { return newDynamicMessage(mt.desc, false) }
func (mt messageType) Zero() protoreflect.Message                 { return newDynamicMessage(mt.desc, true) }
func (mt messageType) Descriptor() protoreflect.MessageDescriptor { return mt.desc }

func (mt messageType) Enum(i int) protoreflect.EnumType {
	if ed := mt.desc.Fields().Get(i).Enum(); ed != nil {
		return dynamicpb.NewEnumType(ed)
	}
	return nil
}

func (mt messageType) Message(i int) protoreflect.MessageType {
	if md := mt.desc.Fields().Get(i).Message(); md != nil {
		return messageType{desc: md}
	}
	return nil
}

// NewExtensionType constructs a protoreflect.ExtensionType for xd whose
// composite values preserve MessageSet wire methods at every nesting depth.
func NewExtensionType(xd protoreflect.ExtensionDescriptor) protoreflect.ExtensionType {
	if xtd, ok := xd.(protoreflect.ExtensionTypeDescriptor); ok {
		xd = xtd.Descriptor()
	}
	return extType{desc: extTypeDesc{ExtensionDescriptor: xd}}
}

type extTypeDesc struct {
	protoreflect.ExtensionDescriptor
}

func (d extTypeDesc) Type() protoreflect.ExtensionType             { return extType{desc: d} }
func (d extTypeDesc) Descriptor() protoreflect.ExtensionDescriptor { return d.ExtensionDescriptor }

func (d extTypeDesc) EnforceUTF8() bool {
	if ef, ok := d.ExtensionDescriptor.(interface{ EnforceUTF8() bool }); ok {
		return ef.EnforceUTF8()
	}
	return d.ExtensionDescriptor.Syntax() == protoreflect.Proto3
}

func (d extTypeDesc) IsLazy() bool {
	if lf, ok := d.ExtensionDescriptor.(interface{ IsLazy() bool }); ok {
		return lf.IsLazy()
	}
	return false
}

type extType struct {
	desc extTypeDesc
}

func (xt extType) TypeDescriptor() protoreflect.ExtensionTypeDescriptor { return xt.desc }

func (xt extType) New() protoreflect.Value {
	base := dynamicpb.NewExtensionType(xt.desc.ExtensionDescriptor)
	switch {
	case xt.desc.IsList() && xt.desc.Message() != nil:
		return protoreflect.ValueOfList(msgListWrapper{
			List:    base.New().List(),
			msgDesc: xt.desc.Message(),
		})
	case xt.desc.Message() != nil && !xt.desc.IsList() && !xt.desc.IsMap():
		return protoreflect.ValueOfMessage(newDynamicMessage(xt.desc.Message(), false))
	default:
		return base.New()
	}
}

func (xt extType) Zero() protoreflect.Value {
	if xt.desc.Message() != nil && !xt.desc.IsList() && !xt.desc.IsMap() {
		return protoreflect.ValueOfMessage(newDynamicMessage(xt.desc.Message(), true))
	}
	return dynamicpb.NewExtensionType(xt.desc.ExtensionDescriptor).Zero()
}

func (xt extType) ValueOf(iv any) protoreflect.Value {
	if wl, ok := iv.(msgListWrapper); ok {
		iv = wl.List
	}
	return dynamicpb.NewExtensionType(xt.desc.ExtensionDescriptor).ValueOf(iv)
}

func (xt extType) InterfaceOf(v protoreflect.Value) any {
	if wl, ok := v.Interface().(msgListWrapper); ok {
		v = protoreflect.ValueOfList(wl.List)
	}
	return dynamicpb.NewExtensionType(xt.desc.ExtensionDescriptor).InterfaceOf(v)
}

func (xt extType) IsValidValue(v protoreflect.Value) bool {
	if wl, ok := v.Interface().(msgListWrapper); ok {
		v = protoreflect.ValueOfList(wl.List)
	}
	if dm, ok := v.Interface().(*dynamicMessage); ok && dm.readOnly {
		return false
	}
	return dynamicpb.NewExtensionType(xt.desc.ExtensionDescriptor).IsValidValue(v)
}

func (xt extType) IsValidInterface(iv any) bool {
	if wl, ok := iv.(msgListWrapper); ok {
		iv = wl.List
	}
	if dm, ok := iv.(*dynamicMessage); ok && dm.readOnly {
		return false
	}
	return dynamicpb.NewExtensionType(xt.desc.ExtensionDescriptor).IsValidInterface(iv)
}

type dynamicMessage struct {
	inner        protoreflect.Message
	desc         protoreflect.MessageDescriptor
	isMessageSet bool
	readOnly     bool
}

var (
	_ protoreflect.Message      = (*dynamicMessage)(nil)
	_ protoreflect.ProtoMessage = (*dynamicMessage)(nil)
	_ protoiface.MessageV1      = (*dynamicMessage)(nil)
)

func newDynamicMessage(md protoreflect.MessageDescriptor, readOnly bool) *dynamicMessage {
	var inner protoreflect.Message
	if readOnly {
		inner = dynamicpb.NewMessageType(md).Zero()
	} else {
		inner = dynamicpb.NewMessage(md).ProtoReflect()
	}
	return &dynamicMessage{
		inner:        inner,
		desc:         md,
		isMessageSet: IsMessageSetDescriptor(md),
		readOnly:     readOnly,
	}
}

func (m *dynamicMessage) ProtoMessage()                              {}
func (m *dynamicMessage) ProtoReflect() protoreflect.Message         { return m }
func (m *dynamicMessage) String() string                             { return protoimpl.X.MessageStringOf(m) }
func (m *dynamicMessage) Descriptor() protoreflect.MessageDescriptor { return m.desc }
func (m *dynamicMessage) Type() protoreflect.MessageType             { return messageType{desc: m.desc} }
func (m *dynamicMessage) New() protoreflect.Message                  { return newDynamicMessage(m.desc, false) }
func (m *dynamicMessage) Interface() protoreflect.ProtoMessage       { return m }

func (m *dynamicMessage) Reset() {
	if m.readOnly {
		panic(fmt.Sprintf("%s: modification of read-only message", m.desc.FullName()))
	}
	m.inner = dynamicpb.NewMessage(m.desc).ProtoReflect()
}

func (m *dynamicMessage) ProtoMethods() *protoiface.Methods {
	if m.isMessageSet {
		return &protoiface.Methods{
			Flags:     protoiface.SupportMarshalDeterministic | protoiface.SupportUnmarshalDiscardUnknown,
			Size:      sizeMessageSet,
			Marshal:   marshalMessageSet,
			Unmarshal: unmarshalMessageSet,
		}
	}
	return nil
}

func (m *dynamicMessage) Range(f func(protoreflect.FieldDescriptor, protoreflect.Value) bool) {
	m.inner.Range(func(fd protoreflect.FieldDescriptor, v protoreflect.Value) bool {
		return f(fd, wrapCompositeValue(fd, v))
	})
}

func (m *dynamicMessage) Has(fd protoreflect.FieldDescriptor) bool { return m.inner.Has(fd) }
func (m *dynamicMessage) Clear(fd protoreflect.FieldDescriptor)    { m.inner.Clear(fd) }
func (m *dynamicMessage) WhichOneof(od protoreflect.OneofDescriptor) protoreflect.FieldDescriptor {
	return m.inner.WhichOneof(od)
}
func (m *dynamicMessage) GetUnknown() protoreflect.RawFields  { return m.inner.GetUnknown() }
func (m *dynamicMessage) SetUnknown(r protoreflect.RawFields) { m.inner.SetUnknown(r) }
func (m *dynamicMessage) IsValid() bool                       { return !m.readOnly && m.inner.IsValid() }

func (m *dynamicMessage) Get(fd protoreflect.FieldDescriptor) protoreflect.Value {
	if !m.inner.Has(fd) && !fd.IsList() && !fd.IsMap() && fd.Message() != nil {
		return protoreflect.ValueOfMessage(newDynamicMessage(fd.Message(), true))
	}
	return wrapCompositeValue(fd, m.inner.Get(fd))
}

func (m *dynamicMessage) Set(fd protoreflect.FieldDescriptor, v protoreflect.Value) {
	if dm, ok := v.Interface().(*dynamicMessage); ok && dm.readOnly {
		panic(fmt.Sprintf("%s: assigning read-only zero message", fd.FullName()))
	}
	m.inner.Set(fd, unwrapCompositeValue(v))
}

func (m *dynamicMessage) Mutable(fd protoreflect.FieldDescriptor) protoreflect.Value {
	if m.readOnly {
		panic(fmt.Sprintf("%s: modification of read-only message", m.desc.FullName()))
	}
	if !fd.IsList() && !fd.IsMap() && fd.Message() != nil {
		if m.inner.Has(fd) {
			return m.inner.Get(fd)
		}
		child := newDynamicMessage(fd.Message(), false)
		val := protoreflect.ValueOfMessage(child)
		m.inner.Set(fd, val)
		return val
	}
	return wrapCompositeValue(fd, m.inner.Mutable(fd))
}

func (m *dynamicMessage) NewField(fd protoreflect.FieldDescriptor) protoreflect.Value {
	if !fd.IsList() && !fd.IsMap() && fd.Message() != nil {
		return protoreflect.ValueOfMessage(newDynamicMessage(fd.Message(), false))
	}
	return wrapCompositeValue(fd, m.inner.NewField(fd))
}

func wrapCompositeValue(fd protoreflect.FieldDescriptor, v protoreflect.Value) protoreflect.Value {
	if !v.IsValid() {
		return v
	}
	switch {
	case fd.IsList() && fd.Message() != nil:
		if _, already := v.Interface().(msgListWrapper); already {
			return v
		}
		return protoreflect.ValueOfList(msgListWrapper{List: v.List(), msgDesc: fd.Message()})
	case fd.IsMap() && fd.MapValue().Message() != nil:
		if _, already := v.Interface().(msgMapWrapper); already {
			return v
		}
		return protoreflect.ValueOfMap(msgMapWrapper{Map: v.Map(), valMsgDesc: fd.MapValue().Message()})
	default:
		return v
	}
}

func unwrapCompositeValue(v protoreflect.Value) protoreflect.Value {
	switch x := v.Interface().(type) {
	case msgListWrapper:
		return protoreflect.ValueOfList(x.List)
	case msgMapWrapper:
		return protoreflect.ValueOfMap(x.Map)
	default:
		return v
	}
}

type msgListWrapper struct {
	protoreflect.List
	msgDesc protoreflect.MessageDescriptor
}

func (l msgListWrapper) NewElement() protoreflect.Value {
	return protoreflect.ValueOfMessage(newDynamicMessage(l.msgDesc, false))
}

func (l msgListWrapper) AppendMutable() protoreflect.Value {
	elem := l.NewElement()
	l.List.Append(elem)
	return elem
}

type msgMapWrapper struct {
	protoreflect.Map
	valMsgDesc protoreflect.MessageDescriptor
}

func (mw msgMapWrapper) NewValue() protoreflect.Value {
	return protoreflect.ValueOfMessage(newDynamicMessage(mw.valMsgDesc, false))
}

func (mw msgMapWrapper) Mutable(k protoreflect.MapKey) protoreflect.Value {
	if mw.Map.Has(k) {
		return mw.Map.Get(k)
	}
	v := mw.NewValue()
	mw.Map.Set(k, v)
	return v
}

// Custom protoiface.Methods implementing MessageSet wire framing without `-tags=protolegacy`.

func sizeMessageSetItemHeader(num protowire.Number) int {
	return 2*protowire.SizeTag(msFieldItem) +
		protowire.SizeTag(msFieldTypeID) +
		protowire.SizeVarint(uint64(num))
}

func sizeMessageSet(in protoiface.SizeInput) protoiface.SizeOutput {
	m := in.Message
	marshalOpts := proto.MarshalOptions{
		AllowPartial:  true,
		Deterministic: in.Flags&protoiface.MarshalDeterministic != 0,
	}
	var size int
	m.Range(func(fd protoreflect.FieldDescriptor, v protoreflect.Value) bool {
		if fd.Kind() != protoreflect.MessageKind || fd.IsList() || fd.IsMap() {
			return true
		}
		msgSize := marshalOpts.Size(v.Message().Interface())
		size += sizeMessageSetItemHeader(fd.Number())
		size += protowire.SizeTag(msFieldMessage) + protowire.SizeBytes(msgSize)
		return true
	})
	unknown := m.GetUnknown()
	for len(unknown) > 0 {
		num, typ, n := protowire.ConsumeTag(unknown)
		if n < 0 || typ != protowire.BytesType {
			break
		}
		unknown = unknown[n:]
		_, vn := protowire.ConsumeBytes(unknown)
		if vn < 0 {
			break
		}
		unknown = unknown[vn:]
		size += sizeMessageSetItemHeader(num) + protowire.SizeTag(msFieldMessage) + vn
	}
	return protoiface.SizeOutput{Size: size}
}

func marshalMessageSet(in protoiface.MarshalInput) (protoiface.MarshalOutput, error) {
	m := in.Message
	b := in.Buf
	deterministic := in.Flags&protoiface.MarshalDeterministic != 0
	marshalOpts := proto.MarshalOptions{
		AllowPartial:  true,
		Deterministic: deterministic,
	}

	type entry struct {
		fd protoreflect.FieldDescriptor
		v  protoreflect.Value
	}
	var entries []entry
	m.Range(func(fd protoreflect.FieldDescriptor, v protoreflect.Value) bool {
		entries = append(entries, entry{fd: fd, v: v})
		return true
	})
	if deterministic {
		slices.SortFunc(entries, func(a, b entry) int {
			return cmp.Compare(a.fd.Number(), b.fd.Number())
		})
	}

	for _, e := range entries {
		if e.fd.Kind() != protoreflect.MessageKind || e.fd.IsList() || e.fd.IsMap() {
			return protoiface.MarshalOutput{Buf: b}, &Error{
				FullName: string(e.fd.FullName()),
				Reason:   "MessageSet extension must be a singular message",
				Err:      ErrMessageSetWire,
			}
		}
		payload, err := marshalOpts.Marshal(e.v.Message().Interface())
		if err != nil {
			return protoiface.MarshalOutput{Buf: b}, err
		}
		b = appendMessageSetItem(b, e.fd.Number(), payload)
	}

	unknown := m.GetUnknown()
	for len(unknown) > 0 {
		num, typ, n := protowire.ConsumeTag(unknown)
		if n < 0 || typ != protowire.BytesType {
			return protoiface.MarshalOutput{Buf: b}, &Error{
				FullName: string(m.Descriptor().FullName()),
				Reason:   "invalid unknown field bytes in MessageSet",
				Err:      ErrMessageSetWire,
			}
		}
		unknown = unknown[n:]
		payload, vn := protowire.ConsumeBytes(unknown)
		if vn < 0 {
			return protoiface.MarshalOutput{Buf: b}, &Error{
				FullName: string(m.Descriptor().FullName()),
				Reason:   "truncated unknown field bytes in MessageSet",
				Err:      ErrMessageSetWire,
			}
		}
		unknown = unknown[vn:]
		b = appendMessageSetItem(b, num, payload)
	}

	return protoiface.MarshalOutput{Buf: b}, nil
}

func appendMessageSetItem(b []byte, typeID protowire.Number, payload []byte) []byte {
	b = protowire.AppendTag(b, msFieldItem, protowire.StartGroupType)
	b = protowire.AppendTag(b, msFieldTypeID, protowire.VarintType)
	b = protowire.AppendVarint(b, uint64(typeID))
	b = protowire.AppendTag(b, msFieldMessage, protowire.BytesType)
	b = protowire.AppendBytes(b, payload)
	b = protowire.AppendTag(b, msFieldItem, protowire.EndGroupType)
	return b
}

func unmarshalMessageSet(in protoiface.UnmarshalInput) (protoiface.UnmarshalOutput, error) {
	if in.Depth <= 0 {
		var fullName string
		if in.Message != nil && in.Message.Descriptor() != nil {
			fullName = string(in.Message.Descriptor().FullName())
		}
		return protoiface.UnmarshalOutput{}, &Error{
			FullName: fullName,
			Reason:   "exceeded maximum recursion depth in MessageSet",
			Err:      ErrMessageSetWire,
		}
	}
	m := in.Message
	md := m.Descriptor()
	b := in.Buf
	discardUnknown := in.Flags&protoiface.UnmarshalDiscardUnknown != 0
	res := in.Resolver
	if res == nil {
		// Prevent google.golang.org/protobuf from falling back to protoregistry.GlobalTypes.
		res = (*Types)(nil)
	}
	childOpts := proto.UnmarshalOptions{
		Merge:          true,
		AllowPartial:   true,
		DiscardUnknown: discardUnknown,
		Resolver:       res,
		RecursionLimit: in.Depth - 1,
	}

	for len(b) > 0 {
		num, wtyp, tagLen := protowire.ConsumeTag(b)
		if tagLen < 0 {
			return protoiface.UnmarshalOutput{}, protowire.ParseError(tagLen)
		}
		b = b[tagLen:]
		if num != msFieldItem || wtyp != protowire.StartGroupType {
			valLen := protowire.ConsumeFieldValue(num, wtyp, b)
			if valLen < 0 {
				return protoiface.UnmarshalOutput{}, protowire.ParseError(valLen)
			}
			b = b[valLen:]
			continue
		}

		typeID, payload, consumed, err := consumeMessageSetItemGroup(b)
		if err != nil {
			return protoiface.UnmarshalOutput{}, err
		}
		b = b[consumed:]
		if typeID == 0 {
			continue
		}

		var xt protoreflect.ExtensionType
		if md.ExtensionRanges().Has(typeID) {
			found, findErr := res.FindExtensionByNumber(md.FullName(), typeID)
			if findErr != nil && !errors.Is(findErr, protoregistry.NotFound) {
				return protoiface.UnmarshalOutput{}, &Error{
					FullName: string(md.FullName()),
					Reason:   fmt.Sprintf("resolving MessageSet extension %d", typeID),
					Err:      ErrMessageSetWire,
					Cause:    findErr,
				}
			}
			xt = found
		}
		if xt == nil {
			if !discardUnknown {
				unk := m.GetUnknown()
				unk = protowire.AppendTag(unk, typeID, protowire.BytesType)
				unk = protowire.AppendBytes(unk, payload)
				m.SetUnknown(unk)
			}
			continue
		}

		// Guard against in.Depth == 1 before calling childOpts.Unmarshal, because
		// proto.UnmarshalOptions treats RecursionLimit == 0 as "reset to 10,000".
		if in.Depth <= 1 {
			return protoiface.UnmarshalOutput{}, &Error{
				FullName: string(md.FullName()),
				Reason:   "exceeded maximum recursion depth in MessageSet",
				Err:      ErrMessageSetWire,
			}
		}
		xd := xt.TypeDescriptor()
		if xd.Kind() != protoreflect.MessageKind || xd.IsList() || xd.IsMap() {
			return protoiface.UnmarshalOutput{}, &Error{
				FullName: string(xd.FullName()),
				Reason:   "MessageSet extension must be a singular message",
				Err:      ErrMessageSetWire,
			}
		}
		targetMsg := m.Mutable(xd).Message()
		if err := childOpts.Unmarshal(payload, targetMsg.Interface()); err != nil {
			return protoiface.UnmarshalOutput{}, err
		}
	}

	return protoiface.UnmarshalOutput{}, nil
}

func consumeMessageSetItemGroup(b []byte) (typeID protowire.Number, payload []byte, consumed int, err error) {
	origLen := len(b)
	var hasPayload bool
	for {
		num, wtyp, tagLen := protowire.ConsumeTag(b)
		if tagLen < 0 {
			return 0, nil, 0, protowire.ParseError(tagLen)
		}
		b = b[tagLen:]
		switch {
		case num == msFieldItem && wtyp == protowire.EndGroupType:
			return typeID, payload, origLen - len(b), nil
		case num == msFieldTypeID && wtyp == protowire.VarintType:
			v, vn := protowire.ConsumeVarint(b)
			if vn < 0 {
				return 0, nil, 0, protowire.ParseError(vn)
			}
			b = b[vn:]
			if v < 1 || v > math.MaxInt32 {
				return 0, nil, 0, &Error{
					Reason: "invalid type_id in MessageSet item",
					Err:    ErrMessageSetWire,
				}
			}
			typeID = protowire.Number(v)
		case num == msFieldMessage && wtyp == protowire.BytesType:
			chunk, vn := protowire.ConsumeBytes(b)
			if vn < 0 {
				return 0, nil, 0, protowire.ParseError(vn)
			}
			b = b[vn:]
			if !hasPayload {
				payload = chunk[:len(chunk):len(chunk)]
				hasPayload = true
			} else {
				payload = append(payload, chunk...)
			}
		default:
			vn := protowire.ConsumeFieldValue(num, wtyp, b)
			if vn < 0 {
				return 0, nil, 0, protowire.ParseError(vn)
			}
			b = b[vn:]
		}
	}
}
