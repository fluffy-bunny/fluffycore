package runtime

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"testing"
	"time"

	di "github.com/fluffy-bunny/fluffy-dozm-di"
	fluffycore_contracts_config "github.com/fluffy-bunny/fluffycore/contracts/config"
	fluffycore_contract_endpoint "github.com/fluffy-bunny/fluffycore/contracts/endpoint"
	fluffycore_contract_runtime "github.com/fluffy-bunny/fluffycore/contracts/runtime"
	grpc_gateway_runtime "github.com/grpc-ecosystem/grpc-gateway/v2/runtime"
	"github.com/stretchr/testify/require"
	grpc "google.golang.org/grpc"
	connectivity "google.golang.org/grpc/connectivity"
	insecure "google.golang.org/grpc/credentials/insecure"
	keepalive "google.golang.org/grpc/keepalive"
	emptypb "google.golang.org/protobuf/types/known/emptypb"
)

// blockerDesc is a hand-written bidi-streaming service whose handler never returns on its
// own: it holds the stream open until the server closes the connection, like a long-lived
// watch stream, so GracefulStop alone waits for it forever.
func blockerDesc(started chan<- struct{}) *grpc.ServiceDesc {
	return &grpc.ServiceDesc{
		ServiceName: "fluffycore.test.Blocker",
		HandlerType: (*any)(nil),
		Streams: []grpc.StreamDesc{{
			StreamName:    "Block",
			ServerStreams: true,
			ClientStreams: true,
			Handler: func(_ any, stream grpc.ServerStream) error {
				select {
				case started <- struct{}{}:
				default:
				}
				<-stream.Context().Done()
				return nil
			},
		}},
	}
}

type blockerEndpoint struct{ started chan struct{} }

func (e *blockerEndpoint) RegisterFluffyCoreGRPCService(s *grpc.Server) {
	s.RegisterService(blockerDesc(e.started), struct{}{})
}
func (e *blockerEndpoint) RegisterFluffyCoreHandler(*grpc_gateway_runtime.ServeMux, *grpc.ClientConn) {
}

// openBlockingStream opens a Block stream to addr and waits until its handler is running.
func openBlockingStream(t *testing.T, addr string, started <-chan struct{}) {
	t.Helper()
	conn, err := grpc.NewClient(addr, grpc.WithTransportCredentials(insecure.NewCredentials()))
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close() })
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	desc := blockerDesc(nil)
	stream, err := conn.NewStream(ctx, &desc.Streams[0], "/fluffycore.test.Blocker/Block")
	require.NoError(t, err)
	require.NoError(t, stream.SendMsg(&emptypb.Empty{}))
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("blocking stream never reached its handler")
	}
}

type testStartup struct {
	fluffycore_contract_runtime.UnimplementedStartup
	rootConfig string
	endpoint   fluffycore_contract_endpoint.IEndpointRegistration
	serverOpts []grpc.ServerOption
}

func (s *testStartup) GetConfigOptions() *fluffycore_contract_runtime.ConfigOptions {
	return &fluffycore_contract_runtime.ConfigOptions{
		RootConfig:  []byte(s.rootConfig),
		Destination: &fluffycore_contracts_config.CoreConfig{},
	}
}
func (s *testStartup) ConfigureServices(_ context.Context, builder di.ContainerBuilder) {
	if s.endpoint != nil {
		ep := s.endpoint
		di.AddSingleton[fluffycore_contract_endpoint.IEndpointRegistration](builder, func() fluffycore_contract_endpoint.IEndpointRegistration { return ep })
	}
}
func (s *testStartup) ConfigureServerOpts(context.Context) []grpc.ServerOption {
	return s.serverOpts
}

const noGatewayConfig = `{"APPLICATION_NAME":"runtime-test","GRPC_GATEWAY_ENABLED":false}`

// startRuntime runs rt.StartWithListenter in the background; the returned channel is
// closed when it returns.
func startRuntime(rt *Runtime, lis net.Listener, startup fluffycore_contract_runtime.IStartup) <-chan struct{} {
	done := make(chan struct{})
	go func() {
		defer close(done)
		rt.StartWithListenter(lis, startup)
	}()
	return done
}

func requireReturns(t *testing.T, done <-chan struct{}, within time.Duration, msg string) {
	t.Helper()
	select {
	case <-done:
	case <-time.After(within):
		t.Fatal(msg)
	}
}

func localListener(t *testing.T) net.Listener {
	t.Helper()
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	return lis
}

// GracefulStop used to have no deadline, so one long-lived stream hung shutdown forever.
func TestGracefulStopGRPC_FallsBackToStopAfterTimeout(t *testing.T) {
	started := make(chan struct{}, 1)
	srv := grpc.NewServer()
	srv.RegisterService(blockerDesc(started), struct{}{})
	lis := localListener(t)
	go func() { _ = srv.Serve(lis) }()
	openBlockingStream(t, lis.Addr().String(), started)

	done := make(chan bool, 1)
	go func() { done <- gracefulStopGRPC(context.Background(), srv, 200*time.Millisecond) }()
	select {
	case graceful := <-done:
		require.False(t, graceful, "the stream never ends, so the stop must have been forced")
	case <-time.After(10 * time.Second):
		t.Fatal("gracefulStopGRPC did not fall back to Stop")
	}
}

func TestGracefulStopGRPC_ForceContextStopsImmediately(t *testing.T) {
	started := make(chan struct{}, 1)
	srv := grpc.NewServer()
	srv.RegisterService(blockerDesc(started), struct{}{})
	lis := localListener(t)
	go func() { _ = srv.Serve(lis) }()
	openBlockingStream(t, lis.Addr().String(), started)

	force, cancel := context.WithCancel(context.Background())
	done := make(chan bool, 1)
	go func() { done <- gracefulStopGRPC(force, srv, time.Hour) }()
	time.Sleep(100 * time.Millisecond)
	cancel()
	select {
	case graceful := <-done:
		require.False(t, graceful)
	case <-time.After(10 * time.Second):
		t.Fatal("cancelling the force context did not stop the server")
	}
}

func TestGracefulStopGRPC_IdleServerIsGraceful(t *testing.T) {
	srv := grpc.NewServer()
	lis := localListener(t)
	go func() { _ = srv.Serve(lis) }()
	require.True(t, gracefulStopGRPC(context.Background(), srv, 10*time.Second))
}

// The gateway's Shutdown used context.Background(): a stuck request hung shutdown forever.
func TestShutdownHTTPServer_BoundedByTimeout(t *testing.T) {
	inHandler := make(chan struct{})
	release := make(chan struct{})
	defer close(release)
	srv := newGatewayHTTPServer("127.0.0.1:0", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(inHandler)
		<-release
	}))
	lis := localListener(t)
	go func() { _ = srv.Serve(lis) }()
	go func() { _, _ = http.Get("http://" + lis.Addr().String() + "/") }()
	<-inHandler

	done := make(chan struct{})
	go func() {
		shutdownHTTPServer(context.Background(), srv, 200*time.Millisecond)
		close(done)
	}()
	requireReturns(t, done, 10*time.Second, "shutdownHTTPServer did not honour its timeout")
}

func TestNewGatewayHTTPServer_Timeouts(t *testing.T) {
	srv := newGatewayHTTPServer(":0", http.NotFoundHandler())
	require.Equal(t, 10*time.Second, srv.ReadHeaderTimeout)
	require.Equal(t, 120*time.Second, srv.IdleTimeout)
	require.Zero(t, srv.ReadTimeout, "a ReadTimeout would cut off client-streaming through the gateway")
	require.Zero(t, srv.WriteTimeout, "a WriteTimeout would cut off server-streaming through the gateway")
}

// End to end: with a stream that never ends, a single stop must still finish once the
// shutdown timeout elapses.
func TestRuntime_ShutdownTimeoutForcesStop(t *testing.T) {
	started := make(chan struct{}, 1)
	rt := NewRuntime()
	rt.ShutdownTimeout = 300 * time.Millisecond
	lis := localListener(t)
	done := startRuntime(rt, lis, &testStartup{rootConfig: noGatewayConfig, endpoint: &blockerEndpoint{started: started}})
	openBlockingStream(t, lis.Addr().String(), started)

	rt.Stop()
	requireReturns(t, done, 15*time.Second, "runtime did not stop after its shutdown timeout")
}

// A second stop request during shutdown used to be swallowed. It must force an immediate stop
// even though the shutdown timeout is long.
func TestRuntime_SecondStopForcesShutdown(t *testing.T) {
	started := make(chan struct{}, 1)
	rt := NewRuntime()
	rt.ShutdownTimeout = time.Hour
	lis := localListener(t)
	done := startRuntime(rt, lis, &testStartup{rootConfig: noGatewayConfig, endpoint: &blockerEndpoint{started: started}})
	openBlockingStream(t, lis.Addr().String(), started)

	rt.Stop()
	// Wait until the first stop has been consumed, so the second is not simply coalesced
	// into it by the 1-slot channel.
	require.Eventually(t, func() bool { return len(rt.waitChannel) == 0 }, 5*time.Second, 5*time.Millisecond)
	select {
	case <-done:
		t.Fatal("runtime stopped without waiting for the open stream; the test proves nothing")
	case <-time.After(300 * time.Millisecond):
	}
	rt.Stop()
	requireReturns(t, done, 15*time.Second, "second stop did not force shutdown")
}

// A gRPC Serve failure used to be only logged; the process stayed up serving nothing.
func TestRuntime_GRPCServeFailureStopsRuntime(t *testing.T) {
	lis := localListener(t)
	require.NoError(t, lis.Close()) // Serve fails immediately on a closed listener
	rt := NewRuntime()
	done := startRuntime(rt, lis, &testStartup{rootConfig: noGatewayConfig})
	requireReturns(t, done, 15*time.Second, "runtime kept running after gRPC Serve failed")
}

// A gateway ListenAndServe failure (port taken) used to be only logged.
func TestRuntime_GatewayListenFailureStopsRuntime(t *testing.T) {
	t.Setenv("DEV_BIND_LOCALHOST", "true")
	taken := localListener(t)
	defer taken.Close()
	port := taken.Addr().(*net.TCPAddr).Port

	rt := NewRuntime()
	done := startRuntime(rt, localListener(t), &testStartup{
		rootConfig: fmt.Sprintf(`{"APPLICATION_NAME":"runtime-test","GRPC_GATEWAY_ENABLED":true,"REST_PORT":%d}`, port),
	})
	requireReturns(t, done, 15*time.Second, "runtime kept running after the gateway failed to listen")
}

// The framework's default KeepaliveParams used to be appended after the startup's options and
// so silently replaced them (last option wins). A startup's short MaxConnectionIdle must now
// take effect: the server closes the idle connection and the client goes IDLE.
func TestRuntime_StartupKeepaliveParamsWin(t *testing.T) {
	rt := NewRuntime()
	lis := localListener(t)
	done := startRuntime(rt, lis, &testStartup{
		rootConfig: noGatewayConfig,
		serverOpts: []grpc.ServerOption{grpc.KeepaliveParams(keepalive.ServerParameters{MaxConnectionIdle: 300 * time.Millisecond})},
	})
	defer func() {
		rt.Stop()
		requireReturns(t, done, 15*time.Second, "runtime did not stop")
	}()

	conn, err := grpc.NewClient(lis.Addr().String(), grpc.WithTransportCredentials(insecure.NewCredentials()))
	require.NoError(t, err)
	defer conn.Close()
	conn.Connect()

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	sawReady := false
	for {
		state := conn.GetState()
		if state == connectivity.Ready {
			sawReady = true
		}
		if sawReady && state == connectivity.Idle {
			return // the server enforced the startup's MaxConnectionIdle
		}
		if !conn.WaitForStateChange(ctx, state) {
			t.Fatalf("connection never went idle (last state %s, saw ready %v): the startup's KeepaliveParams were overridden", state, sawReady)
		}
	}
}
