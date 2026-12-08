// Package span provides half-open byte-offset spans, 0-based Protocol Buffers
// line and column coordinates, and compact line indexing with zero Protocol
// Buffers runtime dependencies.
//
// [LineIndex] interprets \n-only line breaks with 8-column tab-expanded UTF-8
// byte columns matching SourceCodeInfo and compiler diagnostics, including
// optional UTF-8 BOM handling at byte offset zero.
package span
