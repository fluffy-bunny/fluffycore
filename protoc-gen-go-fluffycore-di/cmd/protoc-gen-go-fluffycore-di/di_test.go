package main

import (
	"testing"

	protogen "google.golang.org/protobuf/compiler/protogen"
	"google.golang.org/protobuf/proto"
	descriptorpb "google.golang.org/protobuf/types/descriptorpb"
	pluginpb "google.golang.org/protobuf/types/pluginpb"
)

// A .proto with no package used to panic the plugin on *proto.Package.
func TestGenerate_NoPackageDoesNotPanic(t *testing.T) {
	if grpcGatewayEnabled == nil { // normally set from the plugin flags in main
		off := false
		grpcGatewayEnabled = &off
		t.Cleanup(func() { grpcGatewayEnabled = nil })
	}
	fd := &descriptorpb.FileDescriptorProto{
		Name:        proto.String("test.proto"),
		Syntax:      proto.String("proto3"),
		Options:     &descriptorpb.FileOptions{GoPackage: proto.String("example.com/test;test")},
		MessageType: []*descriptorpb.DescriptorProto{{Name: proto.String("Msg")}},
		Service: []*descriptorpb.ServiceDescriptorProto{{
			Name: proto.String("Greeter"),
			Method: []*descriptorpb.MethodDescriptorProto{
				{Name: proto.String("SayHello"), InputType: proto.String(".Msg"), OutputType: proto.String(".Msg")},
			},
		}},
	}
	gen, err := protogen.Options{}.New(&pluginpb.CodeGeneratorRequest{
		FileToGenerate: []string{"test.proto"},
		ProtoFile:      []*descriptorpb.FileDescriptorProto{fd},
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range gen.Files {
		if f.Generate {
			generateFile(gen, f)
		}
	}
	if resp := gen.Response(); resp.Error != nil {
		t.Fatalf("generator error: %s", resp.GetError())
	}
}

func TestProtoPackagePrefix(t *testing.T) {
	if got := protoPackagePrefix(&descriptorpb.FileDescriptorProto{}); got != "" {
		t.Errorf("no package: got %q", got)
	}
	if got := protoPackagePrefix(&descriptorpb.FileDescriptorProto{Package: proto.String("a.b")}); got != "a.b." {
		t.Errorf("package: got %q", got)
	}
}
