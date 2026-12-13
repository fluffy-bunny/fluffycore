package logger

import (
	"net/http"
	"net/http/httptest"
	"testing"

	fluffycore_wellknown "github.com/fluffy-bunny/fluffycore/wellknown"
	echo "github.com/labstack/echo/v5"
	"github.com/stretchr/testify/require"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	tracetest "go.opentelemetry.io/otel/sdk/trace/tracetest"
)

// The correlation middleware built a context with the IDs but never put it on the request,
// and it replaced the incoming span with a fresh ID before storing it as the parent.
func TestEnsureContextLoggerCorrelation_PropagatesIDs(t *testing.T) {
	e := echo.New()
	e.Use(EnsureContextLoggerCorrelation(nil))
	var got map[string]any
	e.GET("/x", func(c *echo.Context) error {
		ctx := c.Request().Context()
		got = map[string]any{
			"correlation": ctx.Value(fluffycore_wellknown.XCorrelationIDName),
			"parent":      ctx.Value(fluffycore_wellknown.XParentName),
			"span":        ctx.Value(fluffycore_wellknown.XSpanName),
		}
		return c.NoContent(http.StatusOK)
	})

	req := httptest.NewRequest(http.MethodGet, "/x", nil)
	req.Header.Set(fluffycore_wellknown.XCorrelationIDName, "corr-1")
	req.Header.Set(fluffycore_wellknown.XSpanName, "incoming-span")
	e.ServeHTTP(httptest.NewRecorder(), req)

	require.Equal(t, "corr-1", got["correlation"])
	require.Equal(t, "incoming-span", got["parent"])
	span, _ := got["span"].(string)
	require.NotEmpty(t, span)
	require.NotEqual(t, "incoming-span", span)
}

func otelServe(t *testing.T, register func(e *echo.Echo), target string) []sdktrace.ReadOnlySpan {
	t.Helper()
	rec := tracetest.NewSpanRecorder()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(rec))
	e := echo.New()
	e.Use(EnsureContextLoggerOTEL(nil, func(c *traceConfig) { c.tracer = tp.Tracer("test") }))
	register(e)
	req := httptest.NewRequest(http.MethodGet, target, nil)
	require.NotPanics(t, func() { e.ServeHTTP(httptest.NewRecorder(), req) })
	return rec.Ended()
}

// The span used to be named from r.RequestURI: full path plus query string (unbounded
// cardinality, secrets in traces).
func TestEnsureContextLoggerOTEL_SpanNamedFromRoutePattern(t *testing.T) {
	spans := otelServe(t, func(e *echo.Echo) {
		e.GET("/users/:id", func(c *echo.Context) error { return c.NoContent(http.StatusOK) })
	}, "/users/42?token=secret")
	require.Len(t, spans, 1)
	require.Equal(t, "GET /users/:id", spans[0].Name())
}

// An empty RequestURI used to panic in uri[1:].
func TestEnsureContextLoggerOTEL_EmptyRequestURI(t *testing.T) {
	rec := tracetest.NewSpanRecorder()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(rec))
	e := echo.New()
	e.Use(EnsureContextLoggerOTEL(nil, func(c *traceConfig) { c.tracer = tp.Tracer("test") }))
	e.GET("/", func(c *echo.Context) error { return c.NoContent(http.StatusOK) })
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.RequestURI = ""
	require.NotPanics(t, func() { e.ServeHTTP(httptest.NewRecorder(), req) })
	require.Len(t, rec.Ended(), 1)
	require.Equal(t, "GET /", rec.Ended()[0].Name())
}

func TestSpanNameFor_FallsBackToMethod(t *testing.T) {
	c := echo.New().NewContext(httptest.NewRequest(http.MethodPost, "/anything?q=1", nil), httptest.NewRecorder())
	require.Equal(t, http.MethodPost, spanNameFor(c))
}
