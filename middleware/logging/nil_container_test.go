package logging

import (
	"context"
	"testing"

	status "github.com/gogo/status"
	"github.com/stretchr/testify/require"
	grpc "google.golang.org/grpc"
	codes "google.golang.org/grpc/codes"
)

// Without dicontext's request scope on ctx, the interceptor used to call di.Get on a nil
// container and panic. It now fails the request with codes.Internal instead.
func TestEnsureContextLoggingUnary_NoRequestContainer_ReturnsInternal(t *testing.T) {
	interceptor := EnsureContextLoggingUnaryServerInterceptor()
	reached := false
	var err error
	require.NotPanics(t, func() {
		_, err = interceptor(context.Background(), nil, &grpc.UnaryServerInfo{FullMethod: "/test.Svc/M"},
			func(ctx context.Context, req interface{}) (interface{}, error) { reached = true; return nil, nil })
	})
	require.Equal(t, codes.Internal, status.Code(err))
	require.False(t, reached)
}
