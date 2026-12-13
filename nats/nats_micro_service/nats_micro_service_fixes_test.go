package nats_micro_service

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	di "github.com/fluffy-bunny/fluffy-dozm-di"
	contracts_endpoint "github.com/fluffy-bunny/fluffycore/contracts/endpoint"
	contracts_nats_micro_service "github.com/fluffy-bunny/fluffycore/contracts/nats_micro_service"
	nats "github.com/nats-io/nats.go"
	micro "github.com/nats-io/nats.go/micro"
	"github.com/stretchr/testify/require"
	grpc "google.golang.org/grpc"
	codes "google.golang.org/grpc/codes"
	grpcstatus "google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/wrapperspb"
)

// HandleRequest used to call the service with context.Background(): a hung handler stalled
// its endpoint for good. Now each request gets a deadline.
func TestHandleRequest_TimesOutHungHandler(t *testing.T) {
	saved := defaultHandlerTimeout
	defaultHandlerTimeout = 50 * time.Millisecond
	SetHandlerTimeout(0)
	t.Cleanup(func() { defaultHandlerTimeout = saved; SetHandlerTimeout(0) })

	req := &fakeRequest{subject: "svc"}
	start := time.Now()
	handle(req, okProto, func(ctx context.Context, _ *wrapperspb.StringValue) (*wrapperspb.StringValue, error) {
		if _, ok := ctx.Deadline(); !ok {
			return nil, errors.New("no deadline on the handler context")
		}
		select {
		case <-ctx.Done():
			return nil, grpcstatus.FromContextError(ctx.Err()).Err()
		case <-time.After(10 * time.Second):
			return nil, errors.New("not cancelled")
		}
	})
	require.Less(t, time.Since(start), 5*time.Second)
	require.Equal(t, 1, req.replies)
	require.Equal(t, codes.DeadlineExceeded, grpcstatus.Code(statusFromNATSResponse(req.replied)))
}

func TestSetHandlerTimeout(t *testing.T) {
	t.Cleanup(func() { SetHandlerTimeout(0) })
	require.Equal(t, defaultHandlerTimeout, handlerTimeout())
	SetHandlerTimeout(2 * time.Second)
	require.Equal(t, 2*time.Second, handlerTimeout())
	SetHandlerTimeout(-1)
	require.Equal(t, defaultHandlerTimeout, handlerTimeout())
}

// fakeService records Stop; any other micro.Service method would panic (unused here).
type fakeService struct {
	micro.Service
	mu      sync.Mutex
	stopped int
}

func (f *fakeService) Stop() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.stopped++
	return nil
}

type fakeRegistration struct {
	svc *fakeService
	err error
}

func (f *fakeRegistration) RegisterFluffyCoreNATSHandler(context.Context, *nats.Conn, *grpc.ClientConn, *contracts_nats_micro_service.NATSMicroServiceRegisrationOption) (micro.Service, error) {
	if f.err != nil {
		return nil, f.err
	}
	return f.svc, nil
}

// A failed registration used to leave the services registered before it live, and
// Shutdown did nothing because registered stayed false.
func TestRegister_FailureStopsServicesAlreadyAdded(t *testing.T) {
	ok1 := &fakeRegistration{svc: &fakeService{}}
	ok2 := &fakeRegistration{svc: &fakeService{}}
	bad := &fakeRegistration{err: errors.New("AddEndpoint failed")}

	b := di.Builder()
	di.AddInstance[contracts_endpoint.INATSEndpointRegistration](b, ok1)
	di.AddInstance[contracts_endpoint.INATSEndpointRegistration](b, ok2)
	di.AddInstance[contracts_endpoint.INATSEndpointRegistration](b, bad)
	c := NewNATSMicroServicesContainer(nil, b.Build())

	err := c.Register(context.Background(), nil)
	require.Error(t, err)
	require.Empty(t, c.natsMicroServices)
	require.True(t, c.closed, "the connection is closed after a failed registration")
	// both services were live when the third registration failed; both are stopped
	require.Equal(t, 1, ok1.svc.stopped)
	require.Equal(t, 1, ok2.svc.stopped)

	// Shutdown afterwards (and twice) is a harmless no-op; Register refuses.
	require.NoError(t, c.Shutdown(context.Background()))
	require.NoError(t, c.Shutdown(context.Background()))
	require.Error(t, c.Register(context.Background(), nil))
	require.Equal(t, 1, ok1.svc.stopped, "not stopped twice")
	require.Equal(t, 1, ok2.svc.stopped)
}

// NATSMicroConfig.TimeoutDuration used to be read nowhere.
func TestRegister_AppliesConfiguredTimeout(t *testing.T) {
	t.Cleanup(func() { SetHandlerTimeout(0) })
	b := di.Builder()
	AddNatsMicroConfig(b, &NATSMicroConfig{TimeoutDuration: "7s"})
	di.AddInstance[contracts_endpoint.INATSEndpointRegistration](b, &fakeRegistration{svc: &fakeService{}})
	c := NewNATSMicroServicesContainer(nil, b.Build())
	require.NoError(t, c.Register(context.Background(), nil))
	require.Equal(t, 7*time.Second, handlerTimeout())

	// a second Shutdown is a no-op; services are stopped once
	require.NoError(t, c.Shutdown(context.Background()))
	require.NoError(t, c.Shutdown(context.Background()))
	svc := c.natsMicroServices[0].(*fakeService)
	require.Equal(t, 1, svc.stopped)
}

// A namespace/group/annotation token with a hyphen used to split into two template tokens
// against one subject token: "token count mismatch" on every call.
func TestExtractRouteParams_HyphenatedTokens(t *testing.T) {
	params, err := ExtractRouteParams("my-team.helloworld.Greeter.SayHello.org.acme-1",
		"my-team.helloworld.Greeter.SayHello.org.${orgId}")
	require.NoError(t, err)
	require.Equal(t, map[string]string{"orgId": "acme-1"}, params)

	params, err = ExtractRouteParams("a.x-1.get-thing.y", "a.${p}.get-thing.${nested.q}")
	require.NoError(t, err)
	require.Equal(t, map[string]string{"p": "x-1", "nested.q": "y"}, params)

	_, err = ExtractRouteParams("my-tean.org.1", "my-team.org.${orgId}")
	require.Equal(t, codes.InvalidArgument, grpcstatus.Code(err))
}
