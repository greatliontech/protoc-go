// Package descriptor materializes canonical-pointer protoreflect.FileDescriptor
// graphs, lossless FileDescriptorProto projections, schema-aware
// RETENTION_SOURCE stripping, and isolated MessageSet-capable runtime type and
// extension registries.
//
// Every registry built by [NewTypes] and every descriptor graph built by
// [BuildFileDescriptorSet] or [BuildFile] is fully isolated and never reads or
// mutates protoregistry.GlobalFiles or protoregistry.GlobalTypes.
package descriptor
