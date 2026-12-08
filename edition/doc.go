// Package edition implements Protocol Buffers edition admission,
// FeatureSetDefaults compilation through Edition 2026 (across all nine core
// FeatureSet fields, the four standard language feature sets pb.cpp, pb.java,
// pb.go, and pb.csharp, and custom FeatureSet extensions), pre-order FeatureSet
// inheritance, legacy Proto2 and Proto3 synthesis, and SymbolVisibility
// evaluation.
//
// Construct resolvers with [NewDefaultResolver] or [NewResolver], and compile
// custom FeatureSetDefaults tables with [CompileDefaults].
package edition
