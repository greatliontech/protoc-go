package protoc_test

import (
	"context"
	"fmt"
	"strings"

	protoc "github.com/greatliontech/protoc-go"
	"github.com/greatliontech/protoc-go/source"
)

func ExampleCompile() {
	opts := protoc.DefaultCompileOptions()
	opts.Resolver = source.MustNewMap(map[string][]byte{
		"acme/v1/order.proto": []byte(`edition = "2026";
package acme.v1;

import "google/protobuf/timestamp.proto";

export message Order {
  string id = 1;
  google.protobuf.Timestamp created_at = 2;
}
`),
	})
	opts.IncludeSourceInfo = true
	opts.RetainSourceOptions = true

	res, err := protoc.Compile(context.Background(), []string{"acme/v1/order.proto"}, opts)
	if err != nil {
		panic(err)
	}
	fd, ok := res.Set().FileByPath("acme/v1/order.proto")
	if !ok {
		panic("compiled file missing")
	}
	fmt.Println(fd.Messages().ByName("Order").FullName())
	// Output:
	// acme.v1.Order
}

func ExampleFormat() {
	src := []byte("syntax=\"proto3\";\npackage acme.v1;\nmessage Ping{string   msg=1;}\n")
	formatted, err := protoc.Format(src)
	if err != nil {
		panic(err)
	}
	fmt.Print(string(formatted))
	// Output:
	// syntax = "proto3";
	//
	// package acme.v1;
	//
	// message Ping {
	//   string msg = 1;
	// }
}

func ExampleParse() {
	src := []byte("syntax = \"proto3\";\nmessage Broken { string id = }\n")
	tree := protoc.Parse(src, protoc.ParseOptions{File: "broken.proto"})
	fmt.Printf("lossless=%v diagnostics=%d\n", string(tree.Green().Bytes()) == string(src), len(tree.Diagnostics()))
	// Output:
	// lossless=true diagnostics=1
}

func ExampleNewWorkspace() {
	src := []byte("edition = \"2024\";\npackage acme.v1;\nmessage Order {\n  string id = 1;\n}\n")
	opts := protoc.DefaultWorkspaceOptions()
	opts.Resolver = source.MustNewMap(map[string][]byte{
		"acme/v1/order.proto": src,
	})
	opts.Files = []string{"acme/v1/order.proto"}

	ws, err := protoc.NewWorkspace(opts)
	if err != nil {
		panic(err)
	}
	off := strings.Index(string(src), "Order")
	loc, err := ws.Snapshot().Locate("acme/v1/order.proto", off)
	if err != nil {
		panic(err)
	}
	fmt.Println(loc.Symbol.FullName)
	// Output:
	// acme.v1.Order
}
