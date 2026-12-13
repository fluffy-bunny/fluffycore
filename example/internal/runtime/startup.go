package runtime

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"time"

	di "github.com/fluffy-bunny/fluffy-dozm-di"
	fluffycore_async "github.com/fluffy-bunny/fluffycore/async"
	fluffycore_contracts_GRPCClientFactory "github.com/fluffy-bunny/fluffycore/contracts/GRPCClientFactory"
	fluffycore_contracts_ddprofiler "github.com/fluffy-bunny/fluffycore/contracts/ddprofiler"
	fluffycore_contracts_middleware_auth_jwt "github.com/fluffy-bunny/fluffycore/contracts/middleware/auth/jwt"
	fluffycore_contracts_otel "github.com/fluffy-bunny/fluffycore/contracts/otel"
	fluffycore_contracts_runtime "github.com/fluffy-bunny/fluffycore/contracts/runtime"
	fluffycore_contracts_tasks "github.com/fluffy-bunny/fluffycore/contracts/tasks"
	internal_auth "github.com/fluffy-bunny/fluffycore/example/internal/auth"
	contracts_config "github.com/fluffy-bunny/fluffycore/example/internal/contracts/config"
	services_greeter "github.com/fluffy-bunny/fluffycore/example/internal/services/greeter"
	services_health "github.com/fluffy-bunny/fluffycore/example/internal/services/health"
	services_mystream "github.com/fluffy-bunny/fluffycore/example/internal/services/mystream"
	services_secretstore "github.com/fluffy-bunny/fluffycore/example/internal/services/secretstore"
	services_somedisposable "github.com/fluffy-bunny/fluffycore/example/internal/services/somedisposable"
	internal_version "github.com/fluffy-bunny/fluffycore/example/internal/version"
	fluffycore_middleware_auth_jwt "github.com/fluffy-bunny/fluffycore/middleware/auth/jwt"
	mocks_contracts_oauth2 "github.com/fluffy-bunny/fluffycore/mocks/contracts/oauth2"
	mocks_oauth2_echo "github.com/fluffy-bunny/fluffycore/mocks/oauth2/echo"
	fluffycore_nats_micro_service "github.com/fluffy-bunny/fluffycore/nats/nats_micro_service"
	fluffycore_runtime_otel "github.com/fluffy-bunny/fluffycore/runtime/otel"
	fluffycore_services_GRPCClientFactory "github.com/fluffy-bunny/fluffycore/services/GRPCClientFactory"
	services_auth_FinalAuthVerificationServerOptionAccessor_claimsprincipal "github.com/fluffy-bunny/fluffycore/services/auth/FinalAuthVerificationServerOptionAccessor/claimsprincipal"
	fluffycore_services_ddprofiler "github.com/fluffy-bunny/fluffycore/services/ddprofiler"
	fluffycore_utils_redact "github.com/fluffy-bunny/fluffycore/utils/redact"
	madflojo_tasks "github.com/madflojo/tasks"
	async "github.com/reugn/async"
	zerolog "github.com/rs/zerolog"
)

type (
	startup struct {
		*fluffycore_runtime_otel.FluffyCoreOTELStartup

		configOptions *fluffycore_contracts_runtime.ConfigOptions
		config        *contracts_config.Config

		mockOAuth2Server       *mocks_oauth2_echo.MockOAuth2Service
		mockOAuth2ServerFuture async.Future[*fluffycore_async.AsyncResponse]
		ddProfiler             fluffycore_contracts_ddprofiler.IDataDogProfiler
	}
)

func NewStartup() fluffycore_contracts_runtime.IStartup {
	return &startup{
		FluffyCoreOTELStartup: fluffycore_runtime_otel.NewFluffyCoreOTELStartup(&fluffycore_runtime_otel.FluffyCoreOTELStartupConfig{
			FuncAuthGetEntryPointConfigs: internal_auth.BuildGrpcEntrypointPermissionsClaimsMap,
		}),
	}
}

func (s *startup) GetConfigOptions() *fluffycore_contracts_runtime.ConfigOptions {
	s.config = &contracts_config.Config{}
	s.configOptions = &fluffycore_contracts_runtime.ConfigOptions{
		Destination: s.config,
		RootConfig:  contracts_config.ConfigDefaultJSON,
		EnvPrefix:   "EXAMPLE",
	}
	return s.configOptions
}
func (s *startup) ConfigureServices(ctx context.Context, builder di.ContainerBuilder) {
	log := zerolog.Ctx(ctx).With().Str("method", "Configure").Logger()
	dst, err := fluffycore_utils_redact.CloneAndRedact(s.configOptions.Destination)
	if err != nil {
		panic(err)
	}
	log.Info().Interface("config", dst).Msg("config")
	config := s.configOptions.Destination.(*contracts_config.Config)
	// need to set the OTEL Config in the base startup
	if config.OTELConfig == nil {
		config.OTELConfig = &fluffycore_contracts_otel.OTELConfig{}
	}
	config.OTELConfig.ServiceName = config.ApplicationName
	s.FluffyCoreOTELStartup.SetConfig(config.OTELConfig)
	// add grpcclient factory that is config aware.  Will make sure that you get one that has otel tracing if enabled.

	// Default DDConfig before reading it: it used to be dereferenced one line too early.
	if config.DDConfig == nil {
		config.DDConfig = &fluffycore_contracts_ddprofiler.Config{}
	}
	fluffycore_services_GRPCClientFactory.AddSingletonIGRPCClientFactory(builder,
		&fluffycore_contracts_GRPCClientFactory.GRPCClientConfig{
			OTELTracingEnabled:    config.OTELConfig.TracingConfig.Enabled,
			DataDogTracingEnabled: config.DDConfig.TracingEnabled,
		})
	config.DDConfig.ApplicationEnvironment = config.ApplicationEnvironment
	config.DDConfig.ServiceName = config.ApplicationName
	config.DDConfig.Version = internal_version.Version()
	contracts_config.AddConfig(builder, config)

	fluffycore_services_ddprofiler.AddSingletonIProfiler(builder, config.DDConfig)
	services_health.AddHealthService(builder)
	services_secretstore.AddSingletonSecretStore(builder)
	services_greeter.AddGreeterService(builder)
	services_somedisposable.AddScopedSomeDisposable(builder)
	services_mystream.AddMyStreamService(builder)
	issuerConfigs, err := buildIssuerConfigs(s.config.JWTValidators.Issuers, s.config.JWTValidators.JWKSURLS)
	if err != nil {
		// ConfigureServices cannot return an error; fail startup (as the redaction above does)
		// rather than run without the configured validators.
		panic(err)
	}
	fluffycore_middleware_auth_jwt.AddValidators(builder, issuerConfigs)

	services_auth_FinalAuthVerificationServerOptionAccessor_claimsprincipal.AddFinalAuthVerificationServerOptionAccessor(builder, internal_auth.BuildGrpcEntrypointPermissionsClaimsMap())

	if config.NATSEnabled {
		fluffycore_nats_micro_service.AddNatsMicroConfig(builder, config.NATSMicroConfig)
	}
}

// buildIssuerConfigs pairs each issuer with the JWKS URL at the same index. A missing URL
// used to index past the end of JWKSURLS and panic with a bare "index out of range".
func buildIssuerConfigs(issuers, jwksURLs []string) (*fluffycore_contracts_middleware_auth_jwt.IssuerConfigs, error) {
	if len(issuers) != len(jwksURLs) {
		return nil, fmt.Errorf("jwtValidators: %d issuers but %d jwksUrls; each issuer needs the JWKS URL at the same index",
			len(issuers), len(jwksURLs))
	}
	issuerConfigs := &fluffycore_contracts_middleware_auth_jwt.IssuerConfigs{}
	for idx := range issuers {
		issuerConfigs.IssuerConfigs = append(issuerConfigs.IssuerConfigs,
			&fluffycore_contracts_middleware_auth_jwt.IssuerConfig{
				OAuth2Config: &fluffycore_contracts_middleware_auth_jwt.OAuth2Config{
					Issuer:  issuers[idx],
					JWKSUrl: jwksURLs[idx],
				},
			})
	}
	return issuerConfigs, nil
}

// clientIDs returns just the ids of clients, for logging without their secrets.
func clientIDs(clients []mocks_contracts_oauth2.Client) []string {
	ids := make([]string, 0, len(clients))
	for _, c := range clients {
		ids = append(ids, c.ClientID)
	}
	return ids
}

type taskTracker struct {
	ID    string
	Count int
}

// OnPreServerStartup ...
func (s *startup) OnPreServerStartup(ctx context.Context) error {
	log := zerolog.Ctx(ctx).With().Str("method", "OnPreServerStartup").Logger()

	err := s.FluffyCoreOTELStartup.OnPreServerStartup(ctx)
	if err != nil {
		return err
	}

	log.Info().Msg("starting up the ISingletonScheduler")
	singletonScheduler := di.Get[fluffycore_contracts_tasks.ISingletonScheduler](s.RootContainer)

	myTaskTracker := &taskTracker{}
	taskID, err := singletonScheduler.Add(&madflojo_tasks.Task{
		Interval: 5 * time.Second,
		TaskFunc: func() error {
			// Put your logic here
			if myTaskTracker.Count > 2 {
				log.Info().Interface("myTaskTracker", myTaskTracker).Msg("I am a task and I am stopping myself")
				singletonScheduler.Del(myTaskTracker.ID)
			} else {
				myTaskTracker.Count++
				log.Info().Interface("myTaskTracker", myTaskTracker).Msg("I am a task and I am running every 5 seconds")
			}
			return nil
		},
	})
	if err != nil {
		log.Error().Err(err).Msg("failed to add task")
		return err
	}
	myTaskTracker.ID = taskID

	clientsJSON, err := os.ReadFile(s.config.ConfigFiles.ClientPath)
	var clients []mocks_contracts_oauth2.Client
	if err != nil {
		return err
	}
	err = json.Unmarshal(clientsJSON, &clients)
	if err != nil {
		return err
	}

	// Log ids only: the client records carry client_secret.
	log.Info().Strs("clientIDs", clientIDs(clients)).Msg("clients")
	s.mockOAuth2Server = mocks_oauth2_echo.NewOAuth2TestServer(&mocks_contracts_oauth2.MockOAuth2Config{
		Clients: clients,
	})
	s.mockOAuth2ServerFuture = fluffycore_async.ExecuteWithPromiseAsync(func(promise async.Promise[*fluffycore_async.AsyncResponse]) {
		var err error
		defer func() {
			promise.Success(&fluffycore_async.AsyncResponse{
				Message: "End Serve - mockOAuth2Server",
				Error:   err,
			})
		}()
		log.Info().Msg("mockOAuth2Server starting up")
		err = s.mockOAuth2Server.Start(fmt.Sprintf(":%d", s.config.OAuth2Port))
		if err != nil && http.ErrServerClosed == err {
			err = nil
		}
		if err != nil {
			log.Error().Err(err).Msg("failed to start server")
		}
	})

	// TODO: is there an OTEL profiler
	s.ddProfiler, err = di.TryGet[fluffycore_contracts_ddprofiler.IDataDogProfiler](s.RootContainer)
	if err == nil {
		s.ddProfiler.Start(ctx)
	}
	return nil
}

// OnPreServerShutdown ...
func (s *startup) OnPreServerShutdown(ctx context.Context) {
	log := zerolog.Ctx(ctx).With().Str("method", "OnPreServerShutdown").Logger()
	// nil when OnPreServerStartup failed or returned before starting it.
	if s.mockOAuth2Server != nil {
		log.Info().Msg("mockOAuth2Server shutting down")
		s.mockOAuth2Server.Shutdown(ctx)
		if s.mockOAuth2ServerFuture != nil {
			s.mockOAuth2ServerFuture.Join()
		}
		log.Info().Msg("mockOAuth2Server shutdown complete")
	}
	if s.ddProfiler != nil { // nil when no profiler is registered
		log.Info().Msg("Stopping Datadog Tracer and Profiler")
		s.ddProfiler.Stop(ctx)
	}
	// OTEL is flushed and stopped in FluffyCoreOTELStartup.OnPostServerShutdown, after the
	// server has drained -- not here.

}
