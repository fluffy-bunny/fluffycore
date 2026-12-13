package runtime

import (
	"context"
	"testing"

	mocks_contracts_oauth2 "github.com/fluffy-bunny/fluffycore/mocks/contracts/oauth2"
	"github.com/stretchr/testify/require"
)

func TestBuildIssuerConfigs_MismatchedLengthsIsAnError(t *testing.T) {
	_, err := buildIssuerConfigs([]string{"https://a", "https://b"}, []string{"https://a/jwks"})
	require.Error(t, err)
	require.Contains(t, err.Error(), "2 issuers but 1 jwksUrls")

	cfgs, err := buildIssuerConfigs([]string{"https://a"}, []string{"https://a/jwks"})
	require.NoError(t, err)
	require.Len(t, cfgs.IssuerConfigs, 1)
	require.Equal(t, "https://a", cfgs.IssuerConfigs[0].OAuth2Config.Issuer)
	require.Equal(t, "https://a/jwks", cfgs.IssuerConfigs[0].OAuth2Config.JWKSUrl)

	cfgs, err = buildIssuerConfigs(nil, nil)
	require.NoError(t, err)
	require.Empty(t, cfgs.IssuerConfigs)
}

func TestClientIDs_OmitsSecrets(t *testing.T) {
	ids := clientIDs([]mocks_contracts_oauth2.Client{{ClientID: "a", ClientSecret: "s3cr3t"}, {ClientID: "b"}})
	require.Equal(t, []string{"a", "b"}, ids)
}

func TestOnPreServerShutdown_NilMockServerDoesNotPanic(t *testing.T) {
	s := &startup{}
	require.NotPanics(t, func() { s.OnPreServerShutdown(context.Background()) })
}
