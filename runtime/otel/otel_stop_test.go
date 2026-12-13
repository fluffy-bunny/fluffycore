package otel

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	otel_sdk_trace "go.opentelemetry.io/otel/sdk/trace"
)

// blockingExporter never finishes a Shutdown until its context is done, like an exporter
// flushing to an unreachable collector.
type blockingExporter struct{}

func (blockingExporter) ExportSpans(ctx context.Context, _ []otel_sdk_trace.ReadOnlySpan) error {
	<-ctx.Done()
	return ctx.Err()
}
func (blockingExporter) Shutdown(ctx context.Context) error {
	<-ctx.Done()
	return ctx.Err()
}

// Stop used the caller's context as-is (context.Background() in practice), so a flush to
// an unreachable collector hung shutdown forever, and the TracerProvider error was dropped.
func TestStop_TracerProviderShutdownIsBounded(t *testing.T) {
	prev := otelShutdownTimeout
	otelShutdownTimeout = 100 * time.Millisecond
	t.Cleanup(func() { otelShutdownTimeout = prev })

	c := NewOTELContainer()
	c.TracerProvider = otel_sdk_trace.NewTracerProvider(otel_sdk_trace.WithBatcher(blockingExporter{}))
	_, span := c.TracerProvider.Tracer("t").Start(context.Background(), "pending")
	span.End()

	done := make(chan error, 1)
	go func() { done <- c.Stop(context.Background()) }()
	select {
	case err := <-done:
		require.NoError(t, err, "Stop logs shutdown errors; it does not return them")
	case <-time.After(5 * time.Second):
		t.Fatal("Stop did not honour its shutdown timeout")
	}
}

// GetOTELResource dereferenced a nil Config while every other method guarded it.
func TestGetOTELResource_NilConfig(t *testing.T) {
	c := NewOTELContainer()
	require.NotPanics(t, func() {
		require.NotNil(t, c.GetOTELResource(context.Background()))
	})
	require.NotPanics(t, func() { require.NoError(t, c.Init(context.Background())) })
}
