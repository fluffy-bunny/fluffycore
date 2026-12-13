package runtime

import (
	"bytes"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"

	di "github.com/fluffy-bunny/fluffy-dozm-di"
	echo_contracts_startup "github.com/fluffy-bunny/fluffycore/echo/contracts/startup"
	echo "github.com/labstack/echo/v5"
	zerolog "github.com/rs/zerolog"
	"github.com/stretchr/testify/require"
)

type fakeStartup struct {
	echo_contracts_startup.IStartup // unimplemented methods panic
	port                            int
	configureErr                    error
	staticErr                       error
	staticCalled                    bool
}

func (f *fakeStartup) GetHooks() []*echo_contracts_startup.Hooks { return nil }
func (f *fakeStartup) GetOptions() *echo_contracts_startup.Options {
	return &echo_contracts_startup.Options{Port: f.port}
}
func (f *fakeStartup) Configure(*echo.Echo, di.Container) error { return f.configureErr }
func (f *fakeStartup) RegisterStaticRoutes(*echo.Echo) error {
	f.staticCalled = true
	return f.staticErr
}

func runFinalPhase(t *testing.T, s *Runtime) <-chan error {
	t.Helper()
	done := make(chan error, 1)
	go func() { done <- s.finalPhase() }()
	return done
}

func waitErr(t *testing.T, done <-chan error) error {
	t.Helper()
	select {
	case err := <-done:
		return err
	case <-time.After(10 * time.Second):
		t.Fatal("finalPhase did not return")
		return nil
	}
}

// A port already in use used to leave Run blocked in Wait() forever, never returning the error.
func TestFinalPhase_ServeFailureReturnsError(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	defer ln.Close()
	t.Setenv("DEV_BIND_LOCALHOST", "true")

	s := New(&fakeStartup{port: ln.Addr().(*net.TCPAddr).Port})
	s.echo = echo.New()
	require.Error(t, waitErr(t, runFinalPhase(t, s)))
}

// A Stop() that landed before the serve goroutine set s.cancel used to skip the cancel and
// hang in future.Join().
func TestFinalPhase_StopBeforeServeReturns(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	port := ln.Addr().(*net.TCPAddr).Port
	require.NoError(t, ln.Close())
	t.Setenv("DEV_BIND_LOCALHOST", "true")

	s := New(&fakeStartup{port: port})
	s.echo = echo.New()
	s.Stop()
	require.NoError(t, waitErr(t, runFinalPhase(t, s)))
}

// A Stop() while serving shuts down cleanly; a second Stop() afterwards used to block on the
// 1-buffered channel.
func TestFinalPhase_StopWhileServingAndRepeatedStop(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	port := ln.Addr().(*net.TCPAddr).Port
	require.NoError(t, ln.Close())
	t.Setenv("DEV_BIND_LOCALHOST", "true")

	s := New(&fakeStartup{port: port})
	s.echo = echo.New()
	done := runFinalPhase(t, s)
	require.Eventually(t, func() bool {
		c, err := net.Dial("tcp", "127.0.0.1:"+strconv.Itoa(port))
		if err != nil {
			return false
		}
		c.Close()
		return true
	}, 5*time.Second, 20*time.Millisecond)
	s.Stop()
	require.NoError(t, waitErr(t, done))

	stopped := make(chan struct{})
	go func() {
		s.Stop()
		s.Stop()
		close(stopped)
	}()
	select {
	case <-stopped:
	case <-time.After(2 * time.Second):
		t.Fatal("Stop() blocked after shutdown")
	}
}

// Configure / RegisterStaticRoutes errors used to be discarded and the server started anyway.
func TestPhase3_ConfigureErrorIsReturned(t *testing.T) {
	boom := errors.New("auth middleware failed")
	st := &fakeStartup{configureErr: boom}
	s := New(st)
	err := s.phase3()
	require.ErrorIs(t, err, boom)
	require.False(t, st.staticCalled, "nothing after a failed Configure may run")

	boom2 := errors.New("static failed")
	s = New(&fakeStartup{staticErr: boom2})
	require.ErrorIs(t, s.phase3(), boom2)
}

func TestRecoverMiddleware_LogsPanicWithStack(t *testing.T) {
	var buf bytes.Buffer
	logger := zerolog.New(&buf)
	e := echo.New()
	e.Use(recoverMiddleware)
	e.GET("/boom", func(c *echo.Context) error {
		c.SetRequest(c.Request().WithContext(logger.WithContext(c.Request().Context())))
		panic("kaboom")
	})
	rec := httptest.NewRecorder()
	e.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/boom", nil))
	require.Equal(t, http.StatusInternalServerError, rec.Code)
	require.Contains(t, buf.String(), "kaboom")
	require.Contains(t, buf.String(), "runtime_test.go", "stack must be logged")
}

func TestRecoverMiddleware_RepanicsErrAbortHandler(t *testing.T) {
	e := echo.New()
	e.Use(recoverMiddleware)
	e.GET("/abort", func(c *echo.Context) error { panic(http.ErrAbortHandler) })
	require.PanicsWithValue(t, http.ErrAbortHandler, func() {
		e.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/abort", nil))
	})
}
