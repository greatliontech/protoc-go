// Package plugin provides target-language-neutral Protocol Buffers
// code-generator plugin request projection, isolated descriptor hydration,
// output authoring, capability enforcement, and insertion-point splicing over
// pure virtual streams and byte slices.
//
// Use [BuildRequest] to project compiled descriptors into a CodeGeneratorRequest,
// [Run] or [Execute] to author pure virtual code-generator plugins, and
// [ApplyResponse] to splice @@protoc_insertion_point responses and shift
// GeneratedCodeInfo annotations onto an existing [*OutputSet].
package plugin
