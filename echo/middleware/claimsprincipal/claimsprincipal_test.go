package claimsprincipal

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	di "github.com/fluffy-bunny/fluffy-dozm-di"
	contracts_common "github.com/fluffy-bunny/fluffycore/contracts/common"
	wellknown "github.com/fluffy-bunny/fluffycore/echo/wellknown"
	middleware_oidc "github.com/fluffy-bunny/fluffycore/middleware/oidc"
	services_claimsprincipal "github.com/fluffy-bunny/fluffycore/services/common/claimsprincipal"
	echo "github.com/labstack/echo/v5"
	"github.com/stretchr/testify/require"
)

// serve runs one request through the middleware on route /p and reports whether the handler ran.
func serve(t *testing.T, claimsMap map[string]*middleware_oidc.EntryPointConfig, authenticated bool, target string) (*httptest.ResponseRecorder, bool) {
	t.Helper()
	cp := services_claimsprincipal.NewIClaimsPrincipal()
	if authenticated {
		cp.AddClaim(contracts_common.Claim{Type: wellknown.ClaimTypeAuthenticated, Value: "true"})
	}
	b := di.Builder()
	di.AddInstance[contracts_common.IClaimsPrincipal](b, cp)
	container := b.Build()

	e := echo.New()
	e.Use(func(next echo.HandlerFunc) echo.HandlerFunc {
		return func(c *echo.Context) error {
			c.Set(wellknown.SCOPED_CONTAINER_KEY, container)
			return next(c)
		}
	})
	called := false
	e.GET("/p", func(c *echo.Context) error {
		called = true
		return c.String(http.StatusOK, "ok")
	}, FinalAuthVerificationMiddlewareUsingClaimsMap(claimsMap, true))

	rec := httptest.NewRecorder()
	e.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, target, nil))
	return rec, called
}

func requireClaim() *middleware_oidc.ClaimsConfig {
	return (&middleware_oidc.ClaimsConfig{}).WithGrpcEntrypointPermissionsClaimFactsMapAND(
		&services_claimsprincipal.ClaimFact{
			Claim:     contracts_common.Claim{Type: "role"},
			Directive: services_claimsprincipal.ClaimType,
		})
}

// The login redirect used to append the request URL unescaped: /p?a=1&b=2 lost b, and an
// attacker-supplied redirect_url parameter became a second redirect_url.
func TestLoginRedirect_EscapesRequestURL(t *testing.T) {
	claimsMap := map[string]*middleware_oidc.EntryPointConfig{
		"/p": {
			ClaimsConfig: requireClaim(),
			MetaData:     map[string]interface{}{"onUnauthenticated": "login"},
		},
	}
	original := "/p?a=1&b=2&redirect_url=https://evil.example"
	rec, called := serve(t, claimsMap, false, original)
	require.False(t, called)
	require.Equal(t, http.StatusFound, rec.Code)

	loc, err := url.Parse(rec.Header().Get("Location"))
	require.NoError(t, err)
	require.Equal(t, "/login", loc.Path)
	q := loc.Query()
	require.Len(t, q, 1)
	require.Equal(t, []string{original}, q["redirect_url"])
}

// A nil entry or a nil ClaimsConfig used to panic; it must deny without running the handler.
func TestNilEntryOrClaimsConfig_Denies(t *testing.T) {
	cases := map[string]*middleware_oidc.EntryPointConfig{
		"nil entry":        nil,
		"nil ClaimsConfig": {MetaData: map[string]interface{}{"onUnauthenticated": "login"}},
	}
	for name, elem := range cases {
		for _, authenticated := range []bool{true, false} {
			t.Run(name, func(t *testing.T) {
				claimsMap := map[string]*middleware_oidc.EntryPointConfig{"/p": elem}
				var rec *httptest.ResponseRecorder
				var called bool
				require.NotPanics(t, func() { rec, called = serve(t, claimsMap, authenticated, "/p") })
				require.False(t, called, "handler must not run")
				require.NotEqual(t, http.StatusOK, rec.Code)
			})
		}
	}
}

// Sanity: a satisfied ClaimsConfig still lets the request through.
func TestSatisfiedClaimsConfig_Allows(t *testing.T) {
	claimsMap := map[string]*middleware_oidc.EntryPointConfig{
		"/p": {ClaimsConfig: &middleware_oidc.ClaimsConfig{}},
	}
	rec, called := serve(t, claimsMap, true, "/p")
	require.True(t, called)
	require.Equal(t, http.StatusOK, rec.Code)
}
