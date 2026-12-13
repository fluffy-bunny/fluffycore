package client_credentials

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	fluffycore_contracts_tokensource "github.com/fluffy-bunny/fluffycore/contracts/tokensource"
	"github.com/stretchr/testify/require"
)

// The token source used http.DefaultClient, so a token endpoint that never answers blocked
// Token() (and every RPC behind it) forever. It must now give up after the timeout.
func TestTokenSource_StalledEndpointTimesOut(t *testing.T) {
	prev := tokenEndpointTimeout
	tokenEndpointTimeout = 200 * time.Millisecond
	t.Cleanup(func() { tokenEndpointTimeout = prev })

	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-release:
		case <-r.Context().Done():
		}
	}))
	t.Cleanup(func() { close(release); srv.Close() })

	svc, err := stemService.Ctor(&fluffycore_contracts_tokensource.AppTokenSourceConfig{
		ClientID:     "id",
		ClientSecret: "secret",
		TokenURL:     srv.URL,
	})
	require.NoError(t, err)
	ts, err := svc.GetTokenSource()
	require.NoError(t, err)

	done := make(chan error, 1)
	go func() {
		_, err := ts.Token()
		done <- err
	}()
	select {
	case err := <-done:
		require.Error(t, err)
	case <-time.After(5 * time.Second):
		t.Fatal("Token() did not time out against a stalled token endpoint")
	}
}
