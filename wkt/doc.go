// Package wkt embeds the single canonical 20-file google/protobuf/*.proto
// well-known-type standard include bundle and exposes both a virtual
// [source.Resolver] and pre-materialized descriptor graphs via [DescriptorSet]
// and [FallbackResolver].
//
// All embedded well-known types are isolated from global protoregistry state.
package wkt
