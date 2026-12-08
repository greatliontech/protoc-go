// Package token provides edition-independent lexical scanning, lossless leading
// and trailing trivia attachment, and numeric, string, and bytes literal
// decoders for .proto and Protocol Buffers textformat sources with zero
// Protocol Buffers runtime dependencies.
//
// [Lex] is infallible and lossless: concatenating every token's leading trivia,
// raw text, and trailing trivia reproduces the input bytes verbatim while
// reporting lexical anomalies through structured diagnostics.
package token
