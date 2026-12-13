package main

import (
	"strings"
	"testing"

	protogen "google.golang.org/protobuf/compiler/protogen"
	"google.golang.org/protobuf/proto"
	descriptorpb "google.golang.org/protobuf/types/descriptorpb"
	pluginpb "google.golang.org/protobuf/types/pluginpb"
)

// testRequest builds a one-file plugin request: service Greeter with SayHello and Hidden
// (the latter marked fluffycore:nats:ignore), in package pkg ("" for none).
func testRequest(pkg string) *pluginpb.CodeGeneratorRequest {
	typeName := ".Msg"
	if pkg != "" {
		typeName = "." + pkg + ".Msg"
	}
	fd := &descriptorpb.FileDescriptorProto{
		Name:    proto.String("test.proto"),
		Syntax:  proto.String("proto3"),
		Options: &descriptorpb.FileOptions{GoPackage: proto.String("example.com/test;test")},
		MessageType: []*descriptorpb.DescriptorProto{
			{Name: proto.String("Msg")},
		},
		Service: []*descriptorpb.ServiceDescriptorProto{{
			Name: proto.String("Greeter"),
			Method: []*descriptorpb.MethodDescriptorProto{
				{Name: proto.String("SayHello"), InputType: proto.String(typeName), OutputType: proto.String(typeName)},
				{Name: proto.String("Hidden"), InputType: proto.String(typeName), OutputType: proto.String(typeName)},
			},
		}},
		SourceCodeInfo: &descriptorpb.SourceCodeInfo{Location: []*descriptorpb.SourceCodeInfo_Location{{
			// service 0, method 1
			Path:            []int32{6, 0, 2, 1},
			Span:            []int32{0, 0, 0},
			LeadingComments: proto.String(" fluffycore:nats:ignore\n"),
		}}},
	}
	if pkg != "" {
		fd.Package = proto.String(pkg)
	}
	return &pluginpb.CodeGeneratorRequest{
		FileToGenerate: []string{"test.proto"},
		ProtoFile:      []*descriptorpb.FileDescriptorProto{fd},
	}
}

func generate(t *testing.T, pkg string) string {
	t.Helper()
	gen, err := protogen.Options{}.New(testRequest(pkg))
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range gen.Files {
		if f.Generate {
			generateFile(gen, f)
		}
	}
	resp := gen.Response()
	if resp.Error != nil {
		t.Fatalf("generator error: %s", resp.GetError())
	}
	if len(resp.File) != 1 {
		t.Fatalf("expected 1 generated file, got %d", len(resp.File))
	}
	return resp.File[0].GetContent()
}

// The client struct is returned as GreeterClient, so an ignored method still needs a
// method on it; it used to be skipped and the generated code did not compile.
func TestGenerate_IgnoredMethodGetsUnimplementedClientStub(t *testing.T) {
	out := generate(t, "hello")
	if !strings.Contains(out, "func (s *GreeterNATSMicroClient) Hidden(") {
		t.Fatalf("no client stub for the ignored method:\n%s", out)
	}
	if !strings.Contains(out, "codes.Unimplemented") {
		t.Fatalf("ignored stub does not return Unimplemented:\n%s", out)
	}
	if strings.Contains(out, `m.AddEndpoint("Hidden"`) {
		t.Fatalf("the ignored method must not get an endpoint:\n%s", out)
	}
	// An AddEndpoint failure stops the service already added.
	if !strings.Contains(out, "svc.Stop()") {
		t.Fatalf("AddEndpoint failure does not stop the service:\n%s", out)
	}
	// unchanged for a packaged proto
	if !strings.Contains(out, `"/hello.Greeter/SayHello"`) || !strings.Contains(out, `"hello.Greeter"`) {
		t.Fatalf("method key / group name changed:\n%s", out)
	}
}

// A .proto with no package used to panic the plugin on *proto.Package.
func TestGenerate_NoPackageDoesNotPanic(t *testing.T) {
	out := generate(t, "")
	if !strings.Contains(out, `"/Greeter/SayHello"`) {
		t.Fatalf("expected the gRPC full method name without a package:\n%s", out)
	}
}
