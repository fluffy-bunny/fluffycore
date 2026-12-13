package jwt

import (
	"context"
	"sync"
	"testing"
	"time"

	di "github.com/fluffy-bunny/fluffy-dozm-di"
	fluffycore_contracts_middleware_auth_jwt "github.com/fluffy-bunny/fluffycore/contracts/middleware/auth/jwt"
	dicontext "github.com/fluffy-bunny/fluffycore/middleware/dicontext"
	fluffycore_services_common "github.com/fluffy-bunny/fluffycore/services/common"
	status "github.com/gogo/status"
	jwa "github.com/lestrrat-go/jwx/v4/jwa"
	jwxt "github.com/lestrrat-go/jwx/v4/jwt"
	"github.com/stretchr/testify/require"
	grpc "google.golang.org/grpc"
	codes "google.golang.org/grpc/codes"
	metadata "google.golang.org/grpc/metadata"
)

// The unary interceptor used to call di.Get on a nil container (and panic) when dicontext had
// not put a request scope on ctx; the stream interceptor already returned codes.Internal.
func TestUnaryInterceptor_NoRequestContainer_Internal(t *testing.T) {
	interceptor := UnaryServerInterceptor(streamTestRoot)
	ctx := metadata.NewIncomingContext(context.Background(), metadata.MD{})
	reached := false
	var err error
	require.NotPanics(t, func() {
		_, err = interceptor(ctx, nil, &grpc.UnaryServerInfo{FullMethod: "/test.Svc/M"},
			func(ctx context.Context, req interface{}) (interface{}, error) { reached = true; return nil, nil })
	})
	require.Equal(t, codes.Internal, status.Code(err))
	require.False(t, reached)
}

// A correctly signed token whose claims fail (here: expired) used to be reported as
// "token signature not valid". The code is unchanged; the message now says what failed.
func TestJWT_ClaimsFailureIsNotReportedAsBadSignature(t *testing.T) {
	idp := newFakeIdP(t)
	key := newSigningKey(t, "k1")
	idp.publish(t, key)
	interceptor := withIdP(t, idp, time.Minute)

	tok, err := jwxt.NewBuilder().Issuer(idp.issuer()).Subject("user-1").
		IssuedAt(time.Now().Add(-2 * time.Hour)).Expiration(time.Now().Add(-time.Hour)).Build()
	require.NoError(t, err)
	b, err := jwxt.Sign(tok, jwxt.WithKey(jwa.RS256(), key))
	require.NoError(t, err)

	reached, err := callWithToken(interceptor, string(b))
	require.False(t, reached)
	st, _ := status.FromError(err)
	require.Equal(t, codes.Unauthenticated, st.Code())
	require.Equal(t, "token claims not valid", st.Message())

	// A real signature failure keeps its message: signed by a key with the published kid but
	// different key material.
	impostor := newSigningKey(t, "k1")
	reached, err = callWithToken(interceptor, signedToken(t, idp.issuer(), impostor))
	require.False(t, reached)
	st, _ = status.FromError(err)
	require.Equal(t, codes.Unauthenticated, st.Code())
	require.Equal(t, "token signature not valid", st.Message())
}

// The JWKS URL used to come from a package-level map keyed by issuer, overwritten by every
// AddValidators call, while the audiences came from the validator's own config. A second
// AddValidators for the same issuer (another container in the same process) silently pointed
// the first container's validator at the second's JWKS URL.
func TestValidator_UsesItsOwnJWKSURL(t *testing.T) {
	idpA := newFakeIdP(t)
	keyA := newSigningKey(t, "kid-a")
	idpA.publish(t, keyA)
	idpB := newFakeIdP(t)
	idpB.publish(t, newSigningKey(t, "kid-b"))

	t.Cleanup(func() {
		_validatorsOnce = sync.Once{}
		_validators = nil
	})
	_validatorsOnce = sync.Once{}
	_validators = nil
	freshJWKSURL(t, idpA.jwksURL())
	freshJWKSURL(t, idpB.jwksURL())

	bA := di.Builder()
	fluffycore_services_common.AddCommonServices(bA)
	AddValidators(bA, &fluffycore_contracts_middleware_auth_jwt.IssuerConfigs{
		IssuerConfigs: []*fluffycore_contracts_middleware_auth_jwt.IssuerConfig{
			{OAuth2Config: &fluffycore_contracts_middleware_auth_jwt.OAuth2Config{Issuer: idpA.issuer(), JWKSUrl: idpA.jwksURL()}},
		},
	})
	rootA := bA.Build()
	// Same issuer string, different JWKS URL, registered afterwards.
	AddValidators(di.Builder(), &fluffycore_contracts_middleware_auth_jwt.IssuerConfigs{
		IssuerConfigs: []*fluffycore_contracts_middleware_auth_jwt.IssuerConfig{
			{OAuth2Config: &fluffycore_contracts_middleware_auth_jwt.OAuth2Config{Issuer: idpA.issuer(), JWKSUrl: idpB.jwksURL()}},
		},
	})

	interceptor := UnaryServerInterceptor(rootA)
	scoped := func(ctx context.Context, req interface{}, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (interface{}, error) {
		scope := di.Get[di.ScopeFactory](rootA).CreateScope()
		defer scope.Dispose()
		return interceptor(dicontext.SetRequestContainer(ctx, scope.Container()), req, info, handler)
	}
	reached, err := callWithToken(scoped, signedToken(t, idpA.issuer(), keyA))
	require.NoError(t, err)
	// Before the fix the validator looked up idpB's keys (no kid-a there) and rejected this.
	require.True(t, reached, "container A's validator must use container A's JWKS URL")
}

func callWithTokenCtx(ctx context.Context, interceptor grpc.UnaryServerInterceptor, token string) (reached bool, err error) {
	ctx = metadata.NewIncomingContext(ctx, metadata.Pairs("authorization", "Bearer "+token))
	_, err = interceptor(ctx, nil, &grpc.UnaryServerInfo{FullMethod: "/test.Svc/M"},
		func(ctx context.Context, req interface{}) (interface{}, error) { reached = true; return nil, nil })
	return reached, err
}

// A request whose context is cancelled must not use up the refresh gate without a fetch
// happening, or a genuine key rollover is refused for the whole interval. (With jwkfetch
// v4.0.4 a pre-cancelled ctx already fails in the cache lookup before reaching the gate, so
// this guards the end-to-end outcome and would still pass if the ctx.Err() check in
// keySetForKid/loadKeySet were removed; that check covers a cancellation that lands between
// the lookup and the stamp, and TestRefreshJWKS_DetachedFromCallerCancellation covers the
// fetch itself.)
func TestJWKS_CancelledRequestDoesNotStampTheRefreshGate(t *testing.T) {
	idp := newFakeIdP(t)
	oldKey := newSigningKey(t, "old")
	idp.publish(t, oldKey)
	interceptor := withIdP(t, idp, time.Hour)

	reached, err := callWithToken(interceptor, signedToken(t, idp.issuer(), oldKey))
	require.NoError(t, err)
	require.True(t, reached)
	// Start from a gate that allows a refresh, whichever first-load path ran; otherwise the
	// last call could be refused by the first load's stamp rather than the cancelled request's.
	expireRefreshGate(t, idp.jwksURL())

	newKey := newSigningKey(t, "new")
	idp.publish(t, newKey)
	newToken := signedToken(t, idp.issuer(), newKey)

	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	reached, _ = callWithTokenCtx(cancelled, interceptor, newToken)
	require.False(t, reached)

	reached, err = callWithToken(interceptor, newToken)
	require.NoError(t, err, "the cancelled request must not have used up the refresh for the interval")
	require.True(t, reached)
}

// refreshJWKS must not be aborted by its caller's cancellation: the gate is already stamped
// for this attempt, and every other request relies on it.
func TestRefreshJWKS_DetachedFromCallerCancellation(t *testing.T) {
	idp := newFakeIdP(t)
	key := newSigningKey(t, "k1")
	idp.publish(t, key)
	withIdPRoot(t, idp, time.Minute)

	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	set, err := refreshJWKS(cancelled, idp.jwksURL(), "test")
	require.NoError(t, err)
	_, found := set.LookupKeyID("k1")
	require.True(t, found)
}
