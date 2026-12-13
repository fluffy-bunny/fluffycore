package client_credentials

import (
	"context"
	"net/http"
	"time"

	di "github.com/fluffy-bunny/fluffy-dozm-di"
	fluffycore_contracts_tokensource "github.com/fluffy-bunny/fluffycore/contracts/tokensource"
	oauth2 "golang.org/x/oauth2"
	cc "golang.org/x/oauth2/clientcredentials"
)

type (
	service struct {
		tokenSource oauth2.TokenSource
		config      *fluffycore_contracts_tokensource.AppTokenSourceConfig
	}
)

var stemService = (*service)(nil)

var _ fluffycore_contracts_tokensource.IAppTokenSource = stemService

// tokenEndpointTimeout bounds each call to the token endpoint. The token source used to
// use http.DefaultClient (no timeout), so a stalled token endpoint blocked every caller
// waiting on the token source's mutex forever. A var so tests can shorten it.
var tokenEndpointTimeout = 30 * time.Second

func (s *service) Ctor(config *fluffycore_contracts_tokensource.AppTokenSourceConfig) (fluffycore_contracts_tokensource.IAppTokenSource, error) {

	clientId := config.ClientID
	clientSecret := config.ClientSecret
	tokenUrl := config.TokenURL
	scopes := config.Scopes // space separated

	ccConfig := &cc.Config{
		ClientID:     clientId,
		ClientSecret: clientSecret,
		TokenURL:     tokenUrl,
		Scopes:       scopes,
	}

	ctx := context.WithValue(context.Background(), oauth2.HTTPClient, &http.Client{
		Timeout: tokenEndpointTimeout,
	})
	tokenSource := ccConfig.TokenSource(ctx)
	return &service{
		config:      config,
		tokenSource: tokenSource,
	}, nil
}

// AddSingletonIAppTokenSource ...
func AddSingletonIAppTokenSource(builder di.ContainerBuilder, config *fluffycore_contracts_tokensource.AppTokenSourceConfig) {
	di.AddInstance[*fluffycore_contracts_tokensource.AppTokenSourceConfig](builder, config)
	di.AddSingleton[fluffycore_contracts_tokensource.IAppTokenSource](builder, stemService.Ctor)
}

func (s *service) GetTokenSource() (oauth2.TokenSource, error) {
	return s.tokenSource, nil
}
