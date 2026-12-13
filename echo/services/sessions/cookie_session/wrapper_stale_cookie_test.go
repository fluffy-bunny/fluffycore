package cookie_session

import (
	"net/http"
	"net/http/httptest"
	"testing"

	di "github.com/fluffy-bunny/fluffy-dozm-di"
	contracts_sessions "github.com/fluffy-bunny/fluffycore/echo/contracts/sessions"
	cookie_session_store "github.com/fluffy-bunny/fluffycore/echo/services/sessions/cookie_session_store"
	"github.com/stretchr/testify/require"
)

// realStore builds the ICookieSessionStore that production code gets from the container,
// i.e. the fluffycore wrapper around gorilla's CookieStore, not a raw gorilla store.
func realStore(t *testing.T, authKey, encKey string) contracts_sessions.ICookieSessionStore {
	t.Helper()
	b := di.Builder()
	di.AddInstance[*contracts_sessions.SessionConfig](b, &contracts_sessions.SessionConfig{
		AuthenticationKey: authKey,
		EncryptionKey:     encKey,
		Domain:            "example.com",
	})
	cookie_session_store.AddSingletonCookieSessionStore(b)
	return di.Get[contracts_sessions.ICookieSessionStore](b.Build())
}

// The store wrapper used to return (nil, err) for an undecodable cookie, so Initialize's
// stale-cookie recovery never ran through the real store and a rotated key locked users out.
func TestInitialize_UnreadableCookieThroughRealStoreWrapper(t *testing.T) {
	old := realStore(t, "old-auth-old-auth-old-auth-old-!", "old-enc-old-enc-old-enc-old-enc!")
	current := realStore(t, "new-auth-new-auth-new-auth-new-!", "new-enc-new-enc-new-enc-new-enc!")

	// A cookie written under the old keys.
	r0 := httptest.NewRequest(http.MethodGet, "/", nil)
	rec0 := httptest.NewRecorder()
	s0, err := old.New(r0, "sess")
	require.NoError(t, err)
	s0.Values["user"] = "alice"
	require.NoError(t, old.Save(r0, rec0, s0))

	r := httptest.NewRequest(http.MethodGet, "/", nil)
	r.AddCookie(rec0.Result().Cookies()[0])
	acc, rec := newAccessor(r)

	s, err := stemService.Ctor(current)
	require.NoError(t, err)
	require.NoError(t, s.Initialize(&contracts_sessions.InitializeRequest{Name: "sess", EchoContextAccessor: acc}))
	_, err = s.Get("user")
	require.Error(t, err, "nothing from the unreadable cookie may leak through")

	require.NoError(t, s.Set("user", "bob"))
	require.NoError(t, s.Save())
	next := httptest.NewRequest(http.MethodGet, "/", nil)
	next.AddCookie(rec.Result().Cookies()[0])
	fresh, err := current.Get(next, "sess")
	require.NoError(t, err)
	require.Equal(t, "bob", fresh.Values["user"])
}
