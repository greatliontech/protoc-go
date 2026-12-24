package descriptor

import (
	"bytes"
	"errors"
	"strconv"
	"testing"

	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/reflect/protoregistry"
	"google.golang.org/protobuf/runtime/protoiface"
	"google.golang.org/protobuf/types/descriptorpb"
	"pgregory.net/rapid"
)

func buildMessageSetFixture(t *testing.T) *Set {
	t.Helper()
	fdp := &descriptorpb.FileDescriptorProto{
		Name:    proto.String("acme/mset.proto"),
		Package: proto.String("acme"),
		Syntax:  proto.String("proto2"),
		MessageType: []*descriptorpb.DescriptorProto{
			{
				Name:    proto.String("BusMessageSet"),
				Options: &descriptorpb.MessageOptions{MessageSetWireFormat: proto.Bool(true)},
				ExtensionRange: []*descriptorpb.DescriptorProto_ExtensionRange{
					{Start: proto.Int32(4), End: proto.Int32(2147483647)},
				},
			},
			{
				Name: proto.String("PayloadA"),
				Field: []*descriptorpb.FieldDescriptorProto{
					{
						Name:   proto.String("text"),
						Number: proto.Int32(1),
						Label:  descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(),
						Type:   descriptorpb.FieldDescriptorProto_TYPE_STRING.Enum(),
					},
				},
				Extension: []*descriptorpb.FieldDescriptorProto{
					{
						Name:     proto.String("ext_a"), // note: not named message_set_extension!
						Number:   proto.Int32(1000),
						Label:    descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(),
						Type:     descriptorpb.FieldDescriptorProto_TYPE_MESSAGE.Enum(),
						TypeName: proto.String(".acme.PayloadA"),
						Extendee: proto.String(".acme.BusMessageSet"),
					},
				},
			},
			{
				Name: proto.String("HighTagPayload"),
				Field: []*descriptorpb.FieldDescriptorProto{
					{
						Name:   proto.String("code"),
						Number: proto.Int32(1),
						Label:  descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(),
						Type:   descriptorpb.FieldDescriptorProto_TYPE_INT32.Enum(),
					},
				},
				Extension: []*descriptorpb.FieldDescriptorProto{
					{
						Name:     proto.String("message_set_extension"),
						Number:   proto.Int32(2147483646), // 31-bit tag > 536870911!
						Label:    descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(),
						Type:     descriptorpb.FieldDescriptorProto_TYPE_MESSAGE.Enum(),
						TypeName: proto.String(".acme.HighTagPayload"),
						Extendee: proto.String(".acme.BusMessageSet"),
					},
				},
			},
			{
				Name: proto.String("Envelope"),
				Field: []*descriptorpb.FieldDescriptorProto{
					{
						Name:     proto.String("bus"),
						Number:   proto.Int32(1),
						Label:    descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(),
						Type:     descriptorpb.FieldDescriptorProto_TYPE_MESSAGE.Enum(),
						TypeName: proto.String(".acme.BusMessageSet"),
					},
					{
						Name:     proto.String("buses"),
						Number:   proto.Int32(2),
						Label:    descriptorpb.FieldDescriptorProto_LABEL_REPEATED.Enum(),
						Type:     descriptorpb.FieldDescriptorProto_TYPE_MESSAGE.Enum(),
						TypeName: proto.String(".acme.BusMessageSet"),
					},
				},
			},
		},
	}

	set, err := BuildFileDescriptorSet(&descriptorpb.FileDescriptorSet{
		File: []*descriptorpb.FileDescriptorProto{fdp},
	}, DefaultBuildOptions())
	if err != nil {
		t.Fatalf("BuildFileDescriptorSet(mset) error: %v", err)
	}
	return set
}

func TestMessageSetRegistryTypeNameResolutionAndNestedCodecs(t *testing.T) {
	t.Parallel()

	set := buildMessageSetFixture(t)
	types := set.Types()

	// Resolve BOTH full extension names AND `[acme.PayloadA]` / `[acme.HighTagPayload]` MessageSet type names!
	extA1, err := types.FindExtensionByName("acme.PayloadA.ext_a")
	if err != nil {
		t.Fatalf("FindExtensionByName(full) error: %v", err)
	}
	extA2, err := types.FindExtensionByName("acme.PayloadA")
	if err != nil || extA2.TypeDescriptor().Number() != extA1.TypeDescriptor().Number() {
		t.Fatalf("FindExtensionByName([acme.PayloadA]) = (%v, %v)", extA2, err)
	}
	highExt, err := types.FindExtensionByName("acme.HighTagPayload")
	if err != nil || highExt.TypeDescriptor().Number() != 2147483646 {
		t.Fatalf("FindExtensionByName([acme.HighTagPayload]) = (%v, %v)", highExt, err)
	}

	// Build a nested Envelope containing MessageSets in both singular and repeated fields!
	envMT, err := types.FindMessageByURL("type.googleapis.com/acme.Envelope")
	if err != nil {
		t.Fatalf("FindMessageByURL error: %v", err)
	}
	env := envMT.New()
	busField := env.Descriptor().Fields().ByName("bus")
	busesField := env.Descriptor().Fields().ByName("buses")

	bus := env.Mutable(busField).Message()
	pa := bus.Mutable(extA2.TypeDescriptor()).Message()
	pa.Set(pa.Descriptor().Fields().ByName("text"), protoreflect.ValueOfString("hello-mset"))
	hp := bus.Mutable(highExt.TypeDescriptor()).Message()
	hp.Set(hp.Descriptor().Fields().ByName("code"), protoreflect.ValueOfInt32(777))

	elemBus := env.Mutable(busesField).List().AppendMutable().Message()
	pa2 := elemBus.Mutable(extA2.TypeDescriptor()).Message()
	pa2.Set(pa2.Descriptor().Fields().ByName("text"), protoreflect.ValueOfString("in-list"))

	// Deterministic marshal + clone + unmarshal WITH AND WITHOUT DiscardUnknown, with zero build tags!
	wire, err := proto.MarshalOptions{Deterministic: true}.Marshal(env.Interface())
	if err != nil {
		t.Fatalf("Marshal(Envelope with nested MessageSet) error: %v", err)
	}
	if sz := proto.Size(env.Interface()); sz != len(wire) {
		t.Fatalf("proto.Size = %d, len(wire) = %d", sz, len(wire))
	}

	cloned := proto.Clone(env.Interface())
	clonedWire, err := proto.MarshalOptions{Deterministic: true}.Marshal(cloned)
	if err != nil || !bytes.Equal(wire, clonedWire) {
		t.Fatalf("proto.Clone MessageSet mismatch: err=%v", err)
	}

	decoded := envMT.New()
	if err := (proto.UnmarshalOptions{Resolver: types, DiscardUnknown: true}).Unmarshal(wire, decoded.Interface()); err != nil {
		t.Fatalf("Unmarshal(DiscardUnknown: true) error: %v", err)
	}
	gotBus := decoded.Get(busField).Message()
	if got := gotBus.Get(extA2.TypeDescriptor()).Message().Get(pa.Descriptor().Fields().ByName("text")).String(); got != "hello-mset" {
		t.Fatalf("decoded PayloadA.text = %q, want hello-mset", got)
	}
	if got := gotBus.Get(highExt.TypeDescriptor()).Message().Get(hp.Descriptor().Fields().ByName("code")).Int(); got != 777 {
		t.Fatalf("decoded HighTagPayload.code = %d, want 777", got)
	}

	// Test reversed Item group field order (message=3 BEFORE type_id=2) + unknown type_id preservation!
	busMT, _ := types.FindMessageByName("acme.BusMessageSet")
	var customItem []byte
	customItem = protowire.AppendTag(customItem, 1, protowire.StartGroupType)
	customItem = protowire.AppendTag(customItem, 3, protowire.BytesType)
	customItem = protowire.AppendBytes(customItem, []byte{0x08, 0x2a}) // code = 42
	customItem = protowire.AppendTag(customItem, 2, protowire.VarintType)
	customItem = protowire.AppendVarint(customItem, 2147483646)
	customItem = protowire.AppendTag(customItem, 1, protowire.EndGroupType)
	// Append an unknown extension type_id = 555555!
	customItem = appendMessageSetItem(customItem, 555555, []byte{0x08, 0x01})

	busDecoded := busMT.New()
	if err := (proto.UnmarshalOptions{Resolver: types}).Unmarshal(customItem, busDecoded.Interface()); err != nil {
		t.Fatalf("Unmarshal reversed Item + unknown error: %v", err)
	}
	if got := busDecoded.Get(highExt.TypeDescriptor()).Message().Get(hp.Descriptor().Fields().ByName("code")).Int(); got != 42 {
		t.Fatalf("reversed Item group decode code = %d, want 42", got)
	}
	if len(busDecoded.GetUnknown()) == 0 {
		t.Fatalf("expected unknown MessageSet item 555555 to be retained when DiscardUnknown=false")
	}
	remarshaled, err := proto.MarshalOptions{Deterministic: true}.Marshal(busDecoded.Interface())
	if err != nil || proto.Size(busDecoded.Interface()) != len(remarshaled) {
		t.Fatalf("remarshal with unknown MessageSet item error: %v", err)
	}

	// Verify RecursionLimit == 1 rejects nested MessageSet item payload (never resetting 1-1=0 to 10,000!)
	// and nil Resolver in raw UnmarshalInput does not fall back to GlobalTypes!
	if err := (proto.UnmarshalOptions{Resolver: types, RecursionLimit: 1}).Unmarshal(remarshaled, busMT.New().Interface()); !errors.Is(err, ErrMessageSetWire) {
		t.Fatalf("RecursionLimit: 1 unmarshaling MessageSet item payload err = %v, want ErrMessageSetWire", err)
	}
	rawTarget := busMT.New()
	if _, err := rawTarget.ProtoMethods().Unmarshal(protoiface.UnmarshalInput{
		Message:  rawTarget,
		Buf:      remarshaled,
		Resolver: nil,
		Depth:    10,
	}); err != nil {
		t.Fatalf("Unmarshal with nil Resolver failed: %v", err)
	}
	if rawTarget.Has(highExt.TypeDescriptor()) {
		t.Fatalf("nil Resolver unexpectedly resolved extension")
	}

	// Verify extendee-scoped FindMessageSetExtension!
	if xt, err := types.FindMessageSetExtension("acme.BusMessageSet", "acme.PayloadA"); err != nil || xt.TypeDescriptor().Number() != 1000 {
		t.Fatalf("FindMessageSetExtension(BusMessageSet, PayloadA) = (%v, %v)", xt, err)
	}
	if _, err := types.FindMessageSetExtension("acme.OtherBus", "acme.PayloadA"); !errors.Is(err, protoregistry.NotFound) {
		t.Fatalf("FindMessageSetExtension with wrong extendee err = %v, want protoregistry.NotFound", err)
	}
}

func TestMessageSetWireRoundTripRapid(t *testing.T) {
	t.Parallel()

	slotTags := []int32{
		4,
		15,
		128,
		1000,
		1 << 20,
		(1 << 20) + 777,
		536870911,
		2147483646,
	}
	msgTypes := []*descriptorpb.DescriptorProto{{
		Name:    proto.String("BusMessageSet"),
		Options: &descriptorpb.MessageOptions{MessageSetWireFormat: proto.Bool(true)},
		ExtensionRange: []*descriptorpb.DescriptorProto_ExtensionRange{
			{Start: proto.Int32(4), End: proto.Int32(2147483647)},
		},
	}}
	var topExts []*descriptorpb.FieldDescriptorProto
	for i, tag := range slotTags {
		msgName := "Item" + strconv.Itoa(i)
		m := &descriptorpb.DescriptorProto{
			Name: proto.String(msgName),
			Field: []*descriptorpb.FieldDescriptorProto{
				{
					Name:   proto.String("text"),
					Number: proto.Int32(1),
					Label:  descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(),
					Type:   descriptorpb.FieldDescriptorProto_TYPE_STRING.Enum(),
				},
				{
					Name:   proto.String("num"),
					Number: proto.Int32(2),
					Label:  descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(),
					Type:   descriptorpb.FieldDescriptorProto_TYPE_INT64.Enum(),
				},
			},
		}
		extProto := &descriptorpb.FieldDescriptorProto{
			Number:   proto.Int32(tag),
			Label:    descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(),
			Type:     descriptorpb.FieldDescriptorProto_TYPE_MESSAGE.Enum(),
			TypeName: proto.String(".acme." + msgName),
			Extendee: proto.String(".acme.BusMessageSet"),
		}
		if i%2 == 0 {
			extProto.Name = proto.String("message_set_extension")
			m.Extension = []*descriptorpb.FieldDescriptorProto{extProto}
		} else {
			extProto.Name = proto.String("top_ext_" + strconv.Itoa(i))
			topExts = append(topExts, extProto)
		}
		msgTypes = append(msgTypes, m)
	}

	set, err := BuildFileDescriptorSet(&descriptorpb.FileDescriptorSet{
		File: []*descriptorpb.FileDescriptorProto{{
			Name:        proto.String("acme/rapid_mset.proto"),
			Package:     proto.String("acme"),
			Syntax:      proto.String("proto2"),
			MessageType: msgTypes,
			Extension:   topExts,
		}},
	}, DefaultBuildOptions())
	if err != nil {
		t.Fatalf("BuildFileDescriptorSet(rapid_mset) error: %v", err)
	}
	types := set.Types()
	busMT, err := types.FindMessageByName("acme.BusMessageSet")
	if err != nil {
		t.Fatal(err)
	}
	type knownSlot struct {
		tag int32
		xt  protoreflect.ExtensionType
	}
	slots := make([]knownSlot, len(slotTags))
	for i, tag := range slotTags {
		xt, findErr := types.FindExtensionByNumber("acme.BusMessageSet", protoreflect.FieldNumber(tag))
		if findErr != nil {
			t.Fatalf("FindExtensionByNumber(%d) error: %v", tag, findErr)
		}
		slots[i] = knownSlot{tag: tag, xt: xt}
	}

	type knownItemPlan struct {
		slot         knownSlot
		text         string
		num          int64
		reverseOrder bool
		splitPayload bool
	}
	type unknownItemPlan struct {
		typeID       int32
		val          uint64
		reverseOrder bool
	}

	knownItemGen := rapid.Custom(func(rt *rapid.T) knownItemPlan {
		return knownItemPlan{
			slot:         rapid.SampledFrom(slots).Draw(rt, "slot"),
			text:         rapid.String().Draw(rt, "text"),
			num:          rapid.Int64().Draw(rt, "num"),
			reverseOrder: rapid.Bool().Draw(rt, "reverse"),
			splitPayload: rapid.Bool().Draw(rt, "split"),
		}
	})
	unknownTagGen := rapid.OneOf(
		rapid.Int32Range(2000, 4095),
		rapid.Int32Range((1<<20)+1000, 2147483645),
	)
	unknownItemGen := rapid.Custom(func(rt *rapid.T) unknownItemPlan {
		return unknownItemPlan{
			typeID:       unknownTagGen.Draw(rt, "unk_id"),
			val:          rapid.Uint64().Draw(rt, "unk_val"),
			reverseOrder: rapid.Bool().Draw(rt, "unk_reverse"),
		}
	})

	knownSliceGen := rapid.SliceOfNDistinct(knownItemGen, 0, len(slots), func(p knownItemPlan) int32 {
		return p.slot.tag
	})
	unknownSliceGen := rapid.SliceOfNDistinct(unknownItemGen, 0, 4, func(p unknownItemPlan) int32 {
		return p.typeID
	})

	appendCustomItem := func(dst []byte, typeID int32, chunks [][]byte, reverseOrder bool) []byte {
		dst = protowire.AppendTag(dst, msFieldItem, protowire.StartGroupType)
		if !reverseOrder {
			dst = protowire.AppendTag(dst, msFieldTypeID, protowire.VarintType)
			dst = protowire.AppendVarint(dst, uint64(typeID))
		}
		for _, ch := range chunks {
			dst = protowire.AppendTag(dst, msFieldMessage, protowire.BytesType)
			dst = protowire.AppendBytes(dst, ch)
		}
		if reverseOrder {
			dst = protowire.AppendTag(dst, msFieldTypeID, protowire.VarintType)
			dst = protowire.AppendVarint(dst, uint64(typeID))
		}
		dst = protowire.AppendTag(dst, msFieldItem, protowire.EndGroupType)
		return dst
	}

	rapid.Check(t, func(rt *rapid.T) {
		knownPlans := knownSliceGen.Draw(rt, "known")
		unknownPlans := unknownSliceGen.Draw(rt, "unknown")

		m := busMT.New()
		var customWire []byte
		for _, kp := range knownPlans {
			xt := kp.slot.xt
			xd := xt.TypeDescriptor()
			sub := m.Mutable(xd).Message()
			textFD := sub.Descriptor().Fields().ByName("text")
			numFD := sub.Descriptor().Fields().ByName("num")
			sub.Set(textFD, protoreflect.ValueOfString(kp.text))
			sub.Set(numFD, protoreflect.ValueOfInt64(kp.num))

			chunk1 := protowire.AppendString(protowire.AppendTag(nil, 1, protowire.BytesType), kp.text)
			chunk2 := protowire.AppendVarint(protowire.AppendTag(nil, 2, protowire.VarintType), uint64(kp.num))
			var chunks [][]byte
			if kp.splitPayload {
				chunks = [][]byte{chunk1, chunk2}
			} else {
				merged := append(append([]byte(nil), chunk1...), chunk2...)
				chunks = [][]byte{merged}
			}
			customWire = appendCustomItem(customWire, kp.slot.tag, chunks, kp.reverseOrder)
		}
		for _, up := range unknownPlans {
			unkPayload := protowire.AppendVarint(protowire.AppendTag(nil, 1, protowire.VarintType), up.val)
			customWire = appendCustomItem(customWire, up.typeID, [][]byte{unkPayload}, up.reverseOrder)
		}

		// 1. Deterministic programmatic Marshal / Size / Unmarshal round-trip.
		w1, err := proto.MarshalOptions{Deterministic: true}.Marshal(m.Interface())
		if err != nil {
			rt.Fatalf("Marshal error: %v", err)
		}
		if sz := proto.Size(m.Interface()); sz != len(w1) {
			rt.Fatalf("Size=%d != len=%d", sz, len(w1))
		}
		m2 := busMT.New()
		if err := (proto.UnmarshalOptions{Resolver: types}).Unmarshal(w1, m2.Interface()); err != nil {
			rt.Fatalf("Unmarshal error: %v", err)
		}
		w2, err := proto.MarshalOptions{Deterministic: true}.Marshal(m2.Interface())
		if err != nil {
			rt.Fatalf("second Marshal error: %v", err)
		}
		if !bytes.Equal(w1, w2) {
			rt.Fatalf("deterministic MessageSet wire mismatch:\nw1=%x\nw2=%x", w1, w2)
		}

		// 2. Adversarial wire decoding (out-of-order message/type_id, split payload chunks, and unknown extensions).
		mKeepUnk := busMT.New()
		if err := (proto.UnmarshalOptions{Resolver: types, DiscardUnknown: false}).Unmarshal(customWire, mKeepUnk.Interface()); err != nil {
			rt.Fatalf("Unmarshal(customWire, DiscardUnknown=false) error: %v", err)
		}
		for _, kp := range knownPlans {
			xd := kp.slot.xt.TypeDescriptor()
			if !mKeepUnk.Has(xd) {
				rt.Fatalf("decoded customWire missing known tag %d", kp.slot.tag)
			}
			gotSub := mKeepUnk.Get(xd).Message()
			if gotText := gotSub.Get(gotSub.Descriptor().Fields().ByName("text")).String(); gotText != kp.text {
				rt.Fatalf("tag %d text = %q, want %q", kp.slot.tag, gotText, kp.text)
			}
			if gotNum := gotSub.Get(gotSub.Descriptor().Fields().ByName("num")).Int(); gotNum != kp.num {
				rt.Fatalf("tag %d num = %d, want %d", kp.slot.tag, gotNum, kp.num)
			}
		}
		if (len(unknownPlans) > 0) != (len(mKeepUnk.GetUnknown()) > 0) {
			rt.Fatalf("unknown preservation mismatch: len(unknownPlans)=%d len(GetUnknown)=%d", len(unknownPlans), len(mKeepUnk.GetUnknown()))
		}
		wKeep, err := proto.MarshalOptions{Deterministic: true}.Marshal(mKeepUnk.Interface())
		if err != nil {
			rt.Fatalf("Marshal(mKeepUnk) error: %v", err)
		}
		if sz := proto.Size(mKeepUnk.Interface()); sz != len(wKeep) {
			rt.Fatalf("Size(mKeepUnk)=%d != len(wKeep)=%d", sz, len(wKeep))
		}
		mKeepUnk2 := busMT.New()
		if err := (proto.UnmarshalOptions{Resolver: types, DiscardUnknown: false}).Unmarshal(wKeep, mKeepUnk2.Interface()); err != nil {
			rt.Fatalf("re-Unmarshal(wKeep) error: %v", err)
		}
		wKeep2, err := proto.MarshalOptions{Deterministic: true}.Marshal(mKeepUnk2.Interface())
		if err != nil || !bytes.Equal(wKeep, wKeep2) {
			rt.Fatalf("unknown-preserving MessageSet wire round-trip mismatch: err=%v", err)
		}

		// 3. DiscardUnknown=true strips unknown MessageSet items cleanly back to w1.
		mDropUnk := busMT.New()
		if err := (proto.UnmarshalOptions{Resolver: types, DiscardUnknown: true}).Unmarshal(customWire, mDropUnk.Interface()); err != nil {
			rt.Fatalf("Unmarshal(customWire, DiscardUnknown=true) error: %v", err)
		}
		wDrop, err := proto.MarshalOptions{Deterministic: true}.Marshal(mDropUnk.Interface())
		if err != nil {
			rt.Fatalf("Marshal(mDropUnk) error: %v", err)
		}
		if !bytes.Equal(wDrop, w1) {
			rt.Fatalf("DiscardUnknown=true wire = %x, want canonical known-only wire %x", wDrop, w1)
		}
	})
}

func TestDynamicMessageAndTypesFullProtoreflectSurface(t *testing.T) {
	t.Parallel()

	fdp := &descriptorpb.FileDescriptorProto{
		Name:    proto.String("acme/dyn.proto"),
		Package: proto.String("acme"),
		Syntax:  proto.String("proto3"),
		EnumType: []*descriptorpb.EnumDescriptorProto{{
			Name: proto.String("State"),
			Value: []*descriptorpb.EnumValueDescriptorProto{
				{Name: proto.String("STATE_ZERO"), Number: proto.Int32(0)},
				{Name: proto.String("STATE_READY"), Number: proto.Int32(1)},
			},
		}},
		MessageType: []*descriptorpb.DescriptorProto{
			{
				Name: proto.String("Sub"),
				Field: []*descriptorpb.FieldDescriptorProto{
					{Name: proto.String("note"), Number: proto.Int32(1), Label: descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(), Type: descriptorpb.FieldDescriptorProto_TYPE_STRING.Enum()},
				},
			},
			{
				Name: proto.String("Envelope"),
				OneofDecl: []*descriptorpb.OneofDescriptorProto{
					{Name: proto.String("choice")},
				},
				Field: []*descriptorpb.FieldDescriptorProto{
					{Name: proto.String("state"), Number: proto.Int32(1), Label: descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(), Type: descriptorpb.FieldDescriptorProto_TYPE_ENUM.Enum(), TypeName: proto.String(".acme.State")},
					{Name: proto.String("sub"), Number: proto.Int32(2), Label: descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(), Type: descriptorpb.FieldDescriptorProto_TYPE_MESSAGE.Enum(), TypeName: proto.String(".acme.Sub"), OneofIndex: proto.Int32(0)},
				},
			},
		},
	}
	set, err := BuildFileDescriptorSet(&descriptorpb.FileDescriptorSet{File: []*descriptorpb.FileDescriptorProto{fdp}}, DefaultBuildOptions())
	if err != nil {
		t.Fatalf("BuildFileDescriptorSet: %v", err)
	}
	types := set.Types()

	var nilTypes *Types
	if _, err := nilTypes.FindEnumByName("acme.State"); !errors.Is(err, protoregistry.NotFound) {
		t.Fatalf("nil Types.FindEnumByName err = %v, want protoregistry.NotFound", err)
	}
	et, err := types.FindEnumByName("acme.State")
	if err != nil || et.Descriptor().FullName() != "acme.State" {
		t.Fatalf("FindEnumByName(acme.State) = (%v, %v)", et, err)
	}
	if _, err := types.FindEnumByName("acme.Missing"); !errors.Is(err, protoregistry.NotFound) {
		t.Fatalf("FindEnumByName(acme.Missing) err = %v, want protoregistry.NotFound", err)
	}

	mt, err := types.FindMessageByName("acme.Envelope")
	if err != nil {
		t.Fatalf("FindMessageByName: %v", err)
	}
	mft := mt.(protoreflect.MessageFieldTypes)
	if mft.Enum(0) == nil || mft.Enum(1) != nil {
		t.Fatalf("MessageType.Enum(0/1) mismatch")
	}
	if mft.Message(1) == nil || mft.Message(0) != nil {
		t.Fatalf("MessageType.Message(1/0) mismatch")
	}

	zeroMsg := mt.Zero()
	if zeroMsg.IsValid() {
		t.Fatalf("mt.Zero().IsValid() = true, want false")
	}

	dyn := NewMessage(mt.Descriptor())
	dyn.Interface().(protoiface.MessageV1).ProtoMessage()
	if dyn.Type().Descriptor() != mt.Descriptor() {
		t.Fatalf("dyn.Type().Descriptor() mismatch")
	}
	subFD := mt.Descriptor().Fields().ByName("sub")
	oneofDesc := mt.Descriptor().Oneofs().ByName("choice")
	if dyn.WhichOneof(oneofDesc) != nil {
		t.Fatalf("expected nil WhichOneof before setting sub")
	}
	subVal := dyn.NewField(subFD)
	subVal.Message().Set(subVal.Message().Descriptor().Fields().ByName("note"), protoreflect.ValueOfString("hello"))
	dyn.Set(subFD, subVal)
	if dyn.WhichOneof(oneofDesc) != subFD {
		t.Fatalf("WhichOneof = %v, want %v", dyn.WhichOneof(oneofDesc), subFD)
	}
	if s := dyn.Interface().(interface{ String() string }).String(); s == "" {
		t.Fatalf("expected non-empty dynamicMessage.String()")
	}

	// ExtensionType Zero / ValueOf / InterfaceOf / IsValidValue / IsValidInterface on MessageSet fixture.
	mset := buildMessageSetFixture(t)
	extA, err := mset.Types().FindExtensionByName("acme.PayloadA")
	if err != nil {
		t.Fatalf("FindExtensionByName(PayloadA): %v", err)
	}
	zeroExt := extA.Zero()
	if extA.IsValidValue(zeroExt) || extA.IsValidInterface(zeroExt.Interface()) {
		t.Fatalf("read-only Zero() extension value reported valid")
	}
	mutExt := extA.New()
	if !extA.IsValidValue(mutExt) || !extA.IsValidInterface(mutExt.Interface()) {
		t.Fatalf("mutable New() extension value reported invalid")
	}
	roundVal := extA.ValueOf(extA.InterfaceOf(mutExt))
	if !extA.IsValidValue(roundVal) {
		t.Fatalf("ValueOf(InterfaceOf(mutExt)) reported invalid")
	}

	// Non-message extension returned by a caller-supplied Resolver for a MessageSet
	// must return an error rather than panicking inside unmarshalMessageSet/marshalMessageSet.
	badSet, err := BuildFileDescriptorSet(&descriptorpb.FileDescriptorSet{
		File: []*descriptorpb.FileDescriptorProto{{
			Name:    proto.String("bad_ms.proto"),
			Package: proto.String("badms"),
			Syntax:  proto.String("proto2"),
			MessageType: []*descriptorpb.DescriptorProto{{
				Name:           proto.String("MS"),
				Options:        &descriptorpb.MessageOptions{MessageSetWireFormat: proto.Bool(true)},
				ExtensionRange: []*descriptorpb.DescriptorProto_ExtensionRange{{Start: proto.Int32(4), End: proto.Int32(1000)}},
			}},
			Extension: []*descriptorpb.FieldDescriptorProto{{
				Name:     proto.String("scalar_ext"),
				Number:   proto.Int32(100),
				Label:    descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(),
				Type:     descriptorpb.FieldDescriptorProto_TYPE_INT32.Enum(),
				Extendee: proto.String(".badms.MS"),
			}},
		}},
	}, DefaultBuildOptions())
	if err != nil {
		t.Fatalf("BuildFileDescriptorSet(bad_ms): %v", err)
	}
	msMT, err := badSet.Types().FindMessageByName("badms.MS")
	if err != nil {
		t.Fatal(err)
	}
	scalarXT, err := badSet.Types().FindExtensionByName("badms.scalar_ext")
	if err != nil {
		t.Fatal(err)
	}
	msWire := appendMessageSetItem(nil, 100, []byte{0x08, 0x01})
	uErr := (proto.UnmarshalOptions{Resolver: badSet.Types()}).Unmarshal(msWire, msMT.New().Interface())
	if !errors.Is(uErr, ErrMessageSetWire) {
		t.Fatalf("expected ErrMessageSetWire from unmarshalMessageSet, got %v", uErr)
	}
	msBadVal := msMT.New()
	msBadVal.Set(scalarXT.TypeDescriptor(), protoreflect.ValueOfInt32(7))
	_ = proto.Size(msBadVal.Interface())
	_, mErr := proto.Marshal(msBadVal.Interface())
	if !errors.Is(mErr, ErrMessageSetWire) {
		t.Fatalf("expected ErrMessageSetWire from marshalMessageSet, got %v", mErr)
	}
}
