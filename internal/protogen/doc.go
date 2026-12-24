// Package protogen provides shared test-only rapid property-testing generators
// for Protocol Buffers lexical trivia, abstract syntax trees, multi-file schema
// directed acyclic graphs, descriptor dependency multigraphs, and stateful
// transition machines.
//
// Confinement and Purity Laws:
//   - Zero internal protoc-go package imports so in-package unit test suites
//     across every tier can import internal/protogen without import cycles.
//   - Zero production callers (enforced mechanically by internal/arch).
//   - Zero ambient OS filesystem, subprocess, or network access.
//   - Zero access to process-global Protocol Buffers registries or bare wire
//     unmarshaling.
//
// Shrink-Monotonicity Laws:
//   - Compose structured generators exclusively with rapid.Custom,
//     rapid.Deferred, rapid.SliceOfN, rapid.SliceOfNDistinct, rapid.MapOfN,
//     rapid.OneOf, and rapid.SampledFrom with the simplest or empty choice at
//     index 0.
//   - Never branch on switch rapid.IntRange(...).
//   - Never draw values inside index-coupled or count-coupled for loops.
//   - Never gate optional features with inverted IntRange(...) <= pct or == 0
//     comparisons that activate complex features when shrinking toward zero.
//   - Map fractional index draws onto dynamic bounds via FracGen and ScaleFrac
//     rather than modulo wrap-around.
//   - Drive stateful action sequences through rt.Repeat action maps.
package protogen
