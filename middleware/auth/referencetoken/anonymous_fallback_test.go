package referencetoken

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	di "github.com/fluffy-bunny/fluffy-dozm-di"
	fluffycore_contracts_common "github.com/fluffy-bunny/fluffycore/contracts/common"
	middleware_auth_jwt "github.com/fluffy-bunny/fluffycore/middleware/auth/jwt"
	dicontext "github.com/fluffy-bunny/fluffycore/middleware/dicontext"
	fluffycore_services_common "github.com/fluffy-bunny/fluffycore/services/common"
	servicescache "github.com/fluffy-bunny/fluffycore/services/common/cache"
	fluffycore_wellknown "github.com/fluffy-bunny/fluffycore/wellknown"
	"github.com/stretchr/testify/require"
	grpc "google.golang.org/grpc"
	metadata "google.golang.org/grpc/metadata"
)

// anonFallbackRoot carries what the real JWT interceptor needs per request (claims principal
// and logging property bag) and registers no JWT validators, so every JWT it sees fails
// validation -- standing in for a transient failure (JWKS fetch error, unknown kid inside the
// refresh gate, ...).
var anonFallbackRoot = func() di.Container {
	b := di.Builder()
	fluffycore_services_common.AddCommonServices(b)
	return b.Build()
}()

func anonFallbackCtx(t *testing.T, authHeader string) context.Context {
	t.Helper()
	scope := di.Get[di.ScopeFactory](anonFallbackRoot).CreateScope()
	t.Cleanup(scope.Dispose)
	ctx := dicontext.SetRequestContainer(context.Background(), scope.Container())
	return metadata.NewIncomingContext(ctx, metadata.New(map[string]string{"authorization": authHeader}))
}

func isAnonymousPrincipal(ctx context.Context) bool {
	return claimsPrincipalOf(ctx).HasClaim(fluffycore_contracts_common.Claim{
		Type: fluffycore_wellknown.ClaimTypeSub, Value: fluffycore_wellknown.AnonymousSubject,
	})
}

// A reference token resolving to a JWT, wrapped around a JWT interceptor built
// WithAnonymousOnFailure: when the JWT fails validation the request proceeds as anonymous.
// That anonymous principal used to be cached under the reference token, so every later
// request with the token was a cache hit running as anonymous for the whole TTL -- even
// after the IdP recovered. Nothing may be cached, and the next request must re-resolve.
func TestUnary_DelegateToJWT_AnonymousOnFailure_NothingCached(t *testing.T) {
	cache := servicescache.NewMemoryCache()
	t.Cleanup(func() { _ = cache.Close() })
	exp := time.Now().Add(time.Hour)
	token := jwtRefPrefix + signedJWT(t, &exp)
	jwtInterceptor := middleware_auth_jwt.UnaryServerInterceptor(anonFallbackRoot, middleware_auth_jwt.WithAnonymousOnFailure())
	interceptor := UnaryServerInterceptor(testRootContainer, jwtInterceptor, WithCache(cache), WithKnownPrefixes(jwtRefPrefix))

	before := atomic.LoadInt32(&theStubResolver.calls)
	for i := 0; i < 2; i++ {
		ctx := anonFallbackCtx(t, "Bearer "+token)
		handler := &recordingHandler{}
		_, err := interceptor(ctx, "req", &grpc.UnaryServerInfo{}, handler.handler())
		require.NoError(t, err)
		require.EqualValues(t, 1, handler.calls, "the request proceeds (as anonymous)")
		require.True(t, isAnonymousPrincipal(ctx))
		require.Nil(t, cachedClaims(t, cache, token), "an anonymous fallback must not be cached")
	}
	require.EqualValues(t, before+2, atomic.LoadInt32(&theStubResolver.calls),
		"the second request must re-resolve, not be served an anonymous cache entry")
}

func TestStream_DelegateToJWT_AnonymousOnFailure_NothingCached(t *testing.T) {
	cache := servicescache.NewMemoryCache()
	t.Cleanup(func() { _ = cache.Close() })
	exp := time.Now().Add(time.Hour)
	token := jwtRefPrefix + signedJWT(t, &exp)
	jwtInterceptor := middleware_auth_jwt.StreamServerInterceptor(anonFallbackRoot, middleware_auth_jwt.WithAnonymousOnFailure())
	interceptor := StreamServerInterceptor(testRootContainer, jwtInterceptor, WithCache(cache), WithKnownPrefixes(jwtRefPrefix))

	before := atomic.LoadInt32(&theStubResolver.calls)
	for i := 0; i < 2; i++ {
		ctx := anonFallbackCtx(t, "Bearer "+token)
		reached := false
		err := interceptor(nil, &fakeServerStream{ctx: ctx}, &grpc.StreamServerInfo{}, func(srv interface{}, ss grpc.ServerStream) error {
			reached = true
			return nil
		})
		require.NoError(t, err)
		require.True(t, reached, "the stream proceeds (as anonymous)")
		require.True(t, isAnonymousPrincipal(ctx))
		require.Nil(t, cachedClaims(t, cache, token), "an anonymous fallback must not be cached")
	}
	require.EqualValues(t, before+2, atomic.LoadInt32(&theStubResolver.calls),
		"the second stream must re-resolve, not be served an anonymous cache entry")
}
