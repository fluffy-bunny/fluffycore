package client

import (
	"context"
	"strings"
	"testing"

	wellknown "github.com/fluffy-bunny/fluffycore/wellknown"
	oauth2 "golang.org/x/oauth2"
	"google.golang.org/grpc/metadata"
)

// An outgoing "authorization" metadata key used to survive next to the token source's
// "Authorization" header (nats.Header is case-sensitive); the server lowercases both and
// map iteration picked one. Only the token source's value may remain.
func TestCreateNATSRequestHeaders_TokenSourceReplacesAuthorization(t *testing.T) {
	client := &NATSClient{
		tokenSource: oauth2.StaticTokenSource(&oauth2.Token{AccessToken: "from-token-source"}),
	}
	ctx := metadata.NewOutgoingContext(context.Background(), metadata.Pairs("authorization", "Bearer caller"))
	headers, err := client.createNATSRequestHeaders(ctx)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	n := 0
	for k, v := range headers {
		if strings.EqualFold(k, wellknown.HeaderAuthorization) {
			n++
			if len(v) != 1 || v[0] != wellknown.AuthSchemeBearerPrefix+"from-token-source" {
				t.Fatalf("authorization header %q = %v", k, v)
			}
		}
	}
	if n != 1 {
		t.Fatalf("expected exactly one authorization header, got %d: %v", n, headers)
	}
}

// Without a token source, the caller's authorization metadata is passed through unchanged.
func TestCreateNATSRequestHeaders_NoTokenSourceKeepsAuthorization(t *testing.T) {
	client := &NATSClient{}
	ctx := metadata.NewOutgoingContext(context.Background(), metadata.Pairs("authorization", "Bearer caller"))
	headers, err := client.createNATSRequestHeaders(ctx)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got := headers["authorization"]; len(got) != 1 || got[0] != "Bearer caller" {
		t.Fatalf("authorization = %v", got)
	}
}
