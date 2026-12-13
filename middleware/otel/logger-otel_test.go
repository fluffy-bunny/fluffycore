package otel

import (
	"bytes"
	"context"
	"encoding/json"
	"sync"
	"testing"

	fluffycore_wellknown "github.com/fluffy-bunny/fluffycore/wellknown"
	zerolog "github.com/rs/zerolog"
	"github.com/stretchr/testify/require"
	grpc "google.golang.org/grpc"
	metadata "google.golang.org/grpc/metadata"
)

// fakeTransportStream records header calls, standing in for gRPC's server transport stream.
type fakeTransportStream struct {
	mu        sync.Mutex
	headers   metadata.MD
	sent      bool
	sendCalls int
}

func (s *fakeTransportStream) Method() string { return "/test.Svc/M" }
func (s *fakeTransportStream) SetHeader(md metadata.MD) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.sent {
		return errHeadersSent
	}
	s.headers = metadata.Join(s.headers, md)
	return nil
}
func (s *fakeTransportStream) SendHeader(md metadata.MD) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sendCalls++
	if s.sent {
		return errHeadersSent
	}
	s.headers = metadata.Join(s.headers, md)
	s.sent = true
	return nil
}
func (s *fakeTransportStream) SetTrailer(metadata.MD) error { return nil }

type headersSentError struct{}

func (headersSentError) Error() string { return "headers already sent" }

var errHeadersSent = headersSentError{}

// The interceptor used to call grpc.SendHeader, which flushes headers so the handler's own
// grpc.SetHeader failed afterwards. Both sets of headers must now reach the response.
func TestOtelInterceptor_HandlerCanStillSetHeader(t *testing.T) {
	interceptor := EnsureOpenTelemetryUnaryServerInterceptor()
	ts := &fakeTransportStream{}
	ctx := grpc.NewContextWithServerTransportStream(
		metadata.NewIncomingContext(context.Background(), metadata.Pairs(fluffycore_wellknown.XCorrelationIDName, "corr-1")), ts)

	var handlerErr error
	_, err := interceptor(ctx, nil, &grpc.UnaryServerInfo{FullMethod: "/test.Svc/M"},
		func(ctx context.Context, req interface{}) (interface{}, error) {
			handlerErr = grpc.SetHeader(ctx, metadata.Pairs("x-handler", "yes"))
			return nil, nil
		})
	require.NoError(t, err)
	require.NoError(t, handlerErr, "the handler's SetHeader must still work")
	require.Zero(t, ts.sendCalls, "the interceptor must not flush headers")
	require.Equal(t, []string{"corr-1"}, ts.headers.Get(fluffycore_wellknown.XCorrelationIDName))
	require.Equal(t, []string{"yes"}, ts.headers.Get("x-handler"))
}

// With no logger on ctx but zerolog.DefaultContextLogger set, the interceptor used to
// UpdateContext that shared logger on every request: fields piled up on it without bound
// (and concurrent requests raced on it). The shared logger must be left untouched, while the
// handler still sees the correlation id on its own logger.
func TestOtelInterceptor_DoesNotMutateDefaultContextLogger(t *testing.T) {
	var shared bytes.Buffer
	defaultLogger := zerolog.New(&shared)
	prev := zerolog.DefaultContextLogger
	zerolog.DefaultContextLogger = &defaultLogger
	t.Cleanup(func() { zerolog.DefaultContextLogger = prev })

	interceptor := EnsureOpenTelemetryUnaryServerInterceptor()
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ctx := grpc.NewContextWithServerTransportStream(
				metadata.NewIncomingContext(context.Background(), metadata.MD{}), &fakeTransportStream{})
			_, err := interceptor(ctx, nil, &grpc.UnaryServerInfo{FullMethod: "/test.Svc/M"},
				func(ctx context.Context, req interface{}) (interface{}, error) {
					var own bytes.Buffer
					l := zerolog.Ctx(ctx).Output(&own)
					l.Info().Msg("in handler")
					var line map[string]interface{}
					if err := json.Unmarshal(own.Bytes(), &line); err != nil {
						return nil, err
					}
					if line[fluffycore_wellknown.LogCorrelationIDName] == nil {
						t.Errorf("handler logger is missing %s: %v", fluffycore_wellknown.LogCorrelationIDName, line)
					}
					return nil, nil
				})
			require.NoError(t, err)
		}()
	}
	wg.Wait()

	defaultLogger.Info().Msg("after")
	var line map[string]interface{}
	require.NoError(t, json.Unmarshal(shared.Bytes(), &line))
	require.NotContains(t, line, fluffycore_wellknown.LogCorrelationIDName, "the shared default logger must not be mutated")
	require.NotContains(t, line, fluffycore_wellknown.LogSpanName)
}
