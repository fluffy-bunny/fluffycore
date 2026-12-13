package runtime

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	structs "github.com/fatih/structs"
	di "github.com/fluffy-bunny/fluffy-dozm-di"
	fluffycore_async "github.com/fluffy-bunny/fluffycore/async"
	fluffycore_contracts_config "github.com/fluffy-bunny/fluffycore/contracts/config"
	contracts_profiler "github.com/fluffy-bunny/fluffycore/contracts/ddprofiler"
	fluffycore_contracts_ddprofiler "github.com/fluffy-bunny/fluffycore/contracts/ddprofiler"
	fluffycore_contract_endpoint "github.com/fluffy-bunny/fluffycore/contracts/endpoint"
	fluffycore_contracts_health "github.com/fluffy-bunny/fluffycore/contracts/health"
	fluffycore_contract_runtime "github.com/fluffy-bunny/fluffycore/contracts/runtime"
	fluffycore_contracts_tasks "github.com/fluffy-bunny/fluffycore/contracts/tasks"
	services_health "github.com/fluffy-bunny/fluffycore/internal/services/health"
	fluffycore_middleware "github.com/fluffy-bunny/fluffycore/middleware"
	fluffycore_nats_micro_service "github.com/fluffy-bunny/fluffycore/nats/nats_micro_service"
	fluffycore_servertls "github.com/fluffy-bunny/fluffycore/runtime/servertls"
	fluffycore_services_common "github.com/fluffy-bunny/fluffycore/services/common"
	fluffycore_services_common_AppContext "github.com/fluffy-bunny/fluffycore/services/common/AppContext"
	fluffycore_utils "github.com/fluffy-bunny/fluffycore/utils"
	viperEx "github.com/fluffy-bunny/viperEx"
	"github.com/go-viper/mapstructure/v2"
	grpc_gateway_runtime "github.com/grpc-ecosystem/grpc-gateway/v2/runtime"
	async "github.com/reugn/async"
	zerolog "github.com/rs/zerolog"
	log "github.com/rs/zerolog/log"
	pkgerrors "github.com/rs/zerolog/pkgerrors"
	viper "github.com/spf13/viper"
	grpc "google.golang.org/grpc"
	grpc_health "google.golang.org/grpc/health/grpc_health_v1"
	keepalive "google.golang.org/grpc/keepalive"
	grpc_reflection "google.golang.org/grpc/reflection"
	grpctrace "gopkg.in/DataDog/dd-trace-go.v1/contrib/google.golang.org/grpc"
)

// ServerInstance holds the state for a running gRPC server, including the gRPC-Gateway HTTP server,
// NATS micro services, and the DI root container.
type ServerInstance struct {
	Server *grpc.Server
	Future async.Future[*fluffycore_async.AsyncResponse]

	ServerGRPCGatewayMux *http.Server
	FutureGRPCGatewayMux async.Future[*fluffycore_async.AsyncResponse]

	Endpoints     []interface{}
	RootContainer di.Container
	logSetupOnce  sync.Once
	Scheduler     fluffycore_contracts_tasks.ISingletonScheduler

	NATSMicroServicesContainer *fluffycore_nats_micro_service.NATSMicroServicesContainer
	DataDogProfiler            fluffycore_contracts_ddprofiler.IDataDogProfiler
}

// Runtime manages the lifecycle of a gRPC server instance and handles OS signal shutdown.
type Runtime struct {
	ServerInstance *ServerInstance
	waitChannel    chan os.Signal

	// ShutdownTimeout bounds each graceful-shutdown phase (the gRPC-Gateway HTTP server's
	// Shutdown and the gRPC server's GracefulStop). When it elapses the server is stopped
	// hard. Zero (the default) means defaultShutdownTimeout (30s). A second stop request
	// (signal or Stop) during shutdown always forces an immediate hard stop.
	ShutdownTimeout time.Duration
}

// defaultShutdownTimeout is used when Runtime.ShutdownTimeout is zero. Shutdown used to have
// no deadline at all: one long-lived stream or a stuck gateway request hung the process.
var defaultShutdownTimeout = 30 * time.Second

// gRPC-Gateway HTTP server timeouts. ReadTimeout/WriteTimeout are deliberately left unset:
// they bound the whole request/response and would cut off streaming calls through the gateway.
const (
	gatewayReadHeaderTimeout = 10 * time.Second
	gatewayIdleTimeout       = 120 * time.Second
)

func (s *Runtime) shutdownTimeout() time.Duration {
	if s.ShutdownTimeout > 0 {
		return s.ShutdownTimeout
	}
	return defaultShutdownTimeout
}

// NewRuntime returns an instance of a new Runtime
func NewRuntime() *Runtime {
	return &Runtime{
		waitChannel:    make(chan os.Signal, 1),
		ServerInstance: &ServerInstance{},
	}
}

// Stop signals the runtime to shut down. It never blocks: a stop that is already pending
// is enough, so repeated calls (e.g. a second POST /stop on the control server) are no-ops
// instead of wedging the caller on the 1-slot channel forever.
func (s *Runtime) Stop() {
	select {
	case s.waitChannel <- os.Interrupt:
	default:
	}
}

// Wait for someone to call stop
func (s *Runtime) Wait() {
	signal.Notify(
		s.waitChannel,
		os.Interrupt,
		syscall.SIGINT,
		syscall.SIGQUIT,
		syscall.SIGTERM,
	)
	<-s.waitChannel
}

const (
	maxMsgSizeMegs = 128 // 128MB
	minMsgSizeMegs = 4   // 4MB
)

// getBindAddress returns "127.0.0.1" when DEV_BIND_LOCALHOST is true,
// otherwise returns "" (all interfaces).
func getBindAddress() string {
	if fluffycore_utils.BoolEnv("DEV_BIND_LOCALHOST", false) {
		return "127.0.0.1"
	}
	return ""
}

func getGRPCMsgSizeLimits() (int, int) {
	grpcMaxReceiveMsgSizeMegs := fluffycore_utils.IntEnv("GRPC_MAX_RECEIVE_MSG_SIZE_MEGS", minMsgSizeMegs)
	grpcMaxSendMsgSizeMegs := fluffycore_utils.IntEnv("GRPC_MAX_SEND_MSG_SIZE_MEGS", minMsgSizeMegs)

	if grpcMaxReceiveMsgSizeMegs > maxMsgSizeMegs {
		grpcMaxReceiveMsgSizeMegs = maxMsgSizeMegs
	}
	if grpcMaxSendMsgSizeMegs > maxMsgSizeMegs {
		grpcMaxSendMsgSizeMegs = maxMsgSizeMegs
	}
	if grpcMaxReceiveMsgSizeMegs < minMsgSizeMegs {
		grpcMaxReceiveMsgSizeMegs = minMsgSizeMegs
	}
	if grpcMaxSendMsgSizeMegs < minMsgSizeMegs {
		grpcMaxSendMsgSizeMegs = minMsgSizeMegs
	}

	return grpcMaxReceiveMsgSizeMegs * 1024 * 1024, grpcMaxSendMsgSizeMegs * 1024 * 1024
}
func (s *Runtime) SetNATSMicroServicesContainer(container *fluffycore_nats_micro_service.NATSMicroServicesContainer) {
	s.ServerInstance.NATSMicroServicesContainer = container
}

func (s *Runtime) StartWithListenter(lis net.Listener, startup fluffycore_contract_runtime.IStartup) {
	ctx := context.Background()
	var err error

	// start the pprof web server
	pProfServer := NewPProfServer()
	pProfServer.Start()
	defer func() {
		pProfServer.Stop()
	}()

	// start the go profiler
	pprof := NewPProf()
	pprof.Start()
	defer func() {
		pprof.Stop()
	}()

	control := NewControl(s)
	control.Start()
	defer func() {
		control.Stop()
	}()
	logFormat := fluffycore_utils.StringEnv("LOG_FORMAT", "json")
	logFileName := fluffycore_utils.StringEnv("LOG_FILE", "stderr")

	var logFile *os.File
	// validate log destination
	var target io.Writer
	switch logFileName {
	case "stderr":
		target = os.Stderr
	case "stdout":
		target = os.Stdout
	default:
		// Open the log file
		logFileName = fixPath(logFileName)
		if logFile, err = os.Create(logFileName); err != nil {
			log.Fatal().Err(err).Msg("Creating log file")
		}
		defer func() {
			if logFile != nil {
				logFile.Close()
			}
		}()
		// Pass the ioWriter to the logger
		target = logFile
	}

	maxRecvMsgSize, maxSendMsgSize := getGRPCMsgSizeLimits()

	logLevel := fluffycore_utils.StringEnv("LOG_LEVEL", "info")
	prettyLog := fluffycore_utils.BoolEnv("PRETTY_LOG", false)

	if prettyLog || logFormat == "pretty" {
		target = zerolog.ConsoleWriter{Out: target}
	}
	log.Logger = log.Output(target)
	ctx = log.Logger.With().Caller().Logger().WithContext(ctx)

	// do once
	// race condition here with zerolog under test
	s.ServerInstance.logSetupOnce.Do(func() {
		zerolog.TimeFieldFormat = zerolog.TimeFormatUnix
		zerolog.ErrorStackMarshaler = pkgerrors.MarshalStack

		level, parseErr := zerolog.ParseLevel(strings.ToLower(logLevel))
		if parseErr != nil {
			log.Warn().Str("LOG_LEVEL", logLevel).Msg("Unknown log level, defaulting to info")
			level = zerolog.InfoLevel
		}
		zerolog.SetGlobalLevel(level)
	})
	builder := di.Builder()
	builder.ConfigureOptions(func(o *di.Options) {
		o.ValidateScopes = true
		o.ValidateOnBuild = true
	})
	// default health service
	services_health.AddHealthService(builder)
	fluffycore_services_common.AddCommonServices(builder)

	configOptions := startup.GetConfigOptions()
	if configOptions == nil {
		log.Fatal().Msg("configOptions is nil")
	}
	if configOptions.Destination == nil {
		log.Info().Msg("configOptions.Destination is nil, use default")
		configOptions.Destination = &fluffycore_contracts_config.CoreConfig{}
	}
	err = LoadConfig(configOptions)
	if err != nil {
		log.Fatal().Err(err).Msg("Failed to load config")
	}
	// configOptions.Destination contains *fluffycore_contracts_config.CoreConfig
	configBytes, err := json.Marshal(configOptions.Destination)
	if err != nil {
		log.Fatal().Err(err).Msg("Failed to marshal config")
	}
	var coreConfig *fluffycore_contracts_config.CoreConfig
	err = json.Unmarshal(configBytes, &coreConfig)
	if err != nil {
		log.Fatal().Err(err).Msg("Failed to unmarshal core config")
	}
	di.AddInstance[*fluffycore_contracts_config.CoreConfig](builder, coreConfig)
	// set the global context
	fluffycore_services_common_AppContext.SetAppContext(ctx)
	// register a func to access it
	fluffycore_services_common_AppContext.AddAppContext(builder)
	si := s.ServerInstance
	startup.ConfigureServices(ctx, builder)
	si.RootContainer = builder.Build()
	defer func() {
		// Dispose root
		si.RootContainer.(di.Disposable).Dispose()
	}()
	log.Info().Msg("starting up the ISingletonScheduler")
	si.Scheduler = di.Get[fluffycore_contracts_tasks.ISingletonScheduler](si.RootContainer)
	err = si.Scheduler.Start()
	if err != nil {
		log.Fatal().Err(err).Msg("Failed to start scheduler")
	}
	unaryServerInterceptorBuilder := fluffycore_middleware.NewUnaryServerInterceptorBuilder()
	streamServerInterceptorBuilder := fluffycore_middleware.NewStreamServerInterceptorBuilder()
	startup.SetRootContainer(si.RootContainer)
	var serverOpts []grpc.ServerOption

	serverOpts = append(serverOpts, grpc.MaxRecvMsgSize(maxRecvMsgSize))
	serverOpts = append(serverOpts, grpc.MaxSendMsgSize(maxSendMsgSize))
	// Framework default keepalive. It must come BEFORE the startup's options: for
	// grpc.KeepaliveParams the last option wins, and it used to be appended after
	// ConfigureServerOpts, silently overriding a startup's own KeepaliveParams.
	serverOpts = append(serverOpts, grpc.KeepaliveParams(keepalive.ServerParameters{
		MaxConnectionIdle: 5 * time.Minute,
	}))

	ddConfig, err := di.TryGet[*contracts_profiler.Config](si.RootContainer)
	if err == nil && ddConfig.TracingEnabled {
		// Datadog tracing interceptors
		unaryTraceInterceptor := grpctrace.UnaryServerInterceptor()
		streamTraceInterceptor := grpctrace.StreamServerInterceptor()
		serverOpts = append(serverOpts, grpc.ChainUnaryInterceptor(unaryTraceInterceptor))
		serverOpts = append(serverOpts, grpc.ChainStreamInterceptor(streamTraceInterceptor))
	}
	// we are using the datadog profiler
	//
	serverOpts = append(serverOpts, startup.ConfigureServerOpts(ctx)...)
	startup.Configure(ctx, si.RootContainer, unaryServerInterceptorBuilder, streamServerInterceptorBuilder)

	unaryInterceptors := unaryServerInterceptorBuilder.GetUnaryServerInterceptors()
	if len(unaryInterceptors) != 0 {
		serverOpts = append(serverOpts, grpc.ChainUnaryInterceptor(unaryInterceptors...))
	}
	streamInterceptors := streamServerInterceptorBuilder.GetStreamServerInterceptors()
	if len(streamInterceptors) != 0 {
		serverOpts = append(serverOpts, grpc.ChainStreamInterceptor(streamInterceptors...))
	}

	grpcServer := grpc.NewServer(
		serverOpts...,
	)
	enableGRPCReflection := fluffycore_utils.BoolEnv("ENABLE_GRPC_SERVER_REFLECTION", false)
	if enableGRPCReflection {
		log.Info().Msg("Enabling GRPC Server Reflection")
		grpc_reflection.Register(grpcServer)
	}
	if grpcServer == nil {
		log.Fatal().Msg("grpc server is nil")
	}
	endpoints := di.Get[[]fluffycore_contract_endpoint.IEndpointRegistration](si.RootContainer)
	for _, endpoint := range endpoints {
		endpoint.RegisterFluffyCoreGRPCService(grpcServer)
	}

	healthServer := di.Get[fluffycore_contracts_health.IHealthServer](si.RootContainer)
	grpc_health.RegisterHealthServer(grpcServer, healthServer)
	// A status-tracking health server (services/health) answers Check for named services
	// only once they have a status: mark every registered service SERVING, as the old
	// always-SERVING health service effectively did.
	if statusSetter, ok := healthServer.(interface {
		SetServingStatus(string, grpc_health.HealthCheckResponse_ServingStatus)
	}); ok {
		for name := range grpcServer.GetServiceInfo() {
			statusSetter.SetServingStatus(name, grpc_health.HealthCheckResponse_SERVING)
		}
	}

	log.Info().Msg("Checking for DataDog Profiler")
	si.DataDogProfiler, err = di.TryGet[fluffycore_contracts_ddprofiler.IDataDogProfiler](si.RootContainer)
	if err == nil && si.DataDogProfiler != nil {
		log.Info().Msg("Starting DataDog Profiler")
		si.DataDogProfiler.Start(ctx)
	} else {
		log.Info().Msg("DataDog Profiler not configured")
	}

	err = startup.OnPreServerStartup(ctx)
	if err != nil {
		log.Fatal().Err(err).Msg("OnPreServerStartup failed")
	}

	if lis == nil {
		if coreConfig.PORT == 0 {
			log.Fatal().Msg("port is not set")
		}
		bindAddr := getBindAddress()
		lis, err = net.Listen("tcp", fmt.Sprintf("%s:%d", bindAddr, coreConfig.PORT))
		if err != nil {
			log.Fatal().Err(err).Msg("Failed to listen")
		}
	}

	// A Serve that fails (rather than returning because we stopped it) used to be only
	// logged: the process stayed up serving nothing until signalled. Run the normal stop path.
	future := asyncServeGRPC(ctx, grpcServer, lis, func(error) { s.Stop() })
	si.Server = grpcServer
	si.Future = future

	// Create a client connection to the gRPC server we just started
	// This is where the gRPC-Gateway proxies the requests
	//
	// It used to always dial plaintext to bindAddr:PORT: that broke the gateway, healthz and
	// the NATS bridge whenever the server ran TLS, ignored a listener passed in (e.g. on a
	// different or ephemeral port), and dialed 0.0.0.0, which isn't connectable everywhere.
	serverTLS := false
	if reporter, ok := startup.(interface{ ServerTLSEnabled() bool }); ok {
		serverTLS = reporter.ServerTLSEnabled()
	}
	loopbackCreds, err := fluffycore_servertls.LoopbackClientCredentials(coreConfig, serverTLS)
	if err != nil {
		log.Fatal().Err(err).Msg("Failed to build loopback client credentials")
	}
	if serverTLS && fluffycore_servertls.RequiresClientCert(coreConfig) {
		log.Warn().Msg("tlsClientAuth=require: the in-process grpc-gateway, healthz and NATS bridge cannot present a client certificate and will fail to connect")
	}
	opts := []grpc.DialOption{
		grpc.WithTransportCredentials(loopbackCreds),
	}
	endpoint := fluffycore_servertls.LoopbackTarget(lis.Addr(), coreConfig.PORT)
	// Create a client connection to the gRPC server we just started
	// This is where the gRPC-Gateway proxies the requests
	conn, err := grpc.NewClient(endpoint, opts...)
	if err != nil {
		log.Fatal().Err(err).Msg("Failed to create gRPC client connection")
	}
	defer func() {
		if cerr := conn.Close(); cerr != nil {
			log.Warn().Err(cerr).Msgf("Failed to close conn to %s", endpoint)
		}
	}()

	// now we add NATS
	// ===============================================================
	if err := StartNATSHandlerGateway(ctx, &StartNATSHandlerGatewayRequest{
		Container: si.RootContainer,
		Conn:      conn,
		Callback:  s,
	}); err != nil {
		log.Error().Err(err).Msg("Failed to start NATS handler gateway")
	}

	if coreConfig.GRPCGateWayEnabled {
		// the framework already is putting in the metadata like authorization when it forwards the request
		// the POST request has
		// --header 'Authorization: Bearer {{token}}
		// which gets put into a grpc metadata header
		// https://grpc-ecosystem.github.io/grpc-gateway/docs/mapping/customizing_your_gateway/
		serveMuxOptions := []grpc_gateway_runtime.ServeMuxOption{
			//grpc_gateway_runtime.WithIncomingHeaderMatcher(CustomIncomingHeaderMatcher),
			grpc_gateway_runtime.WithErrorHandler(FluffyGRPCGatewayDefaultHTTPErrorHandler),
			grpc_gateway_runtime.WithHealthzEndpoint(grpc_health.NewHealthClient(conn)),
		}

		gwmux := grpc_gateway_runtime.NewServeMux(
			serveMuxOptions...,
		)
		for _, endpoint := range endpoints {
			endpoint.RegisterFluffyCoreHandler(gwmux, conn)
		}

		restBindAddr := getBindAddress()
		gwServer := newGatewayHTTPServer(fmt.Sprintf("%s:%d", restBindAddr, coreConfig.RESTPort), gwmux)
		si.ServerGRPCGatewayMux = gwServer
		future := asyncServeGRPCGatewayMux(gwServer, func(error) { s.Stop() })
		si.FutureGRPCGatewayMux = future
	}
	// Stop capturing signals once the runtime returns, so they get their default behaviour
	// (and are not silently swallowed by a channel nobody reads) again.
	defer signal.Stop(s.waitChannel)
	s.Wait()
	log.Info().Msg("Interrupt triggered")

	// A second stop request (Ctrl-C, SIGTERM, Stop) during shutdown forces an immediate
	// hard stop. The signal channel used to be read only once, so it was swallowed.
	forceCtx, forceStop := context.WithCancel(context.Background())
	defer forceStop()
	go func() {
		select {
		case <-s.waitChannel:
			log.Warn().Msg("Second stop request received during shutdown: forcing immediate stop")
			forceStop()
		case <-forceCtx.Done():
		}
	}()
	shutdownTimeout := s.shutdownTimeout()
	// Report NOT_SERVING before draining so load balancers stop sending new traffic; the
	// health service used to say SERVING right up to the end.
	if shutdowner, ok := healthServer.(interface{ Shutdown() }); ok {
		shutdowner.Shutdown()
	}
	if coreConfig.NATSEnabled {
		if si.NATSMicroServicesContainer != nil {
			err = si.NATSMicroServicesContainer.Shutdown(ctx)
			if err != nil {
				log.Error().Err(err).Msg("Failed to Shutdown NATSMicroServicesContainer")
			}
		}
	}

	startup.OnPreServerShutdown(ctx)
	if si.ServerGRPCGatewayMux != nil {
		shutdownHTTPServer(forceCtx, si.ServerGRPCGatewayMux, shutdownTimeout)
	}
	si.Scheduler.Stop()
	gracefulStopGRPC(forceCtx, si.Server, shutdownTimeout)
	startup.OnPostServerShutdown(ctx)
	if si.FutureGRPCGatewayMux != nil {
		si.FutureGRPCGatewayMux.Join()
	}
	if si.DataDogProfiler != nil {
		log.Info().Msg("Stopping DataDog Profiler")
		si.DataDogProfiler.Stop(ctx)
	}
	si.Future.Join()

}

// FluffyGRPCGatewayDefaultHTTPErrorHandler is a gRPC-Gateway HTTP error handler that ensures
// server metadata is present in the context before delegating to the default handler.
func FluffyGRPCGatewayDefaultHTTPErrorHandler(ctx context.Context, mux *grpc_gateway_runtime.ServeMux, marshaler grpc_gateway_runtime.Marshaler, w http.ResponseWriter, r *http.Request, err error) {
	// we need to set the metadata so we don't get a nonsense log that it doesn't exist
	var metadata grpc_gateway_runtime.ServerMetadata
	ctx = grpc_gateway_runtime.NewServerMetadataContext(ctx, metadata)
	grpc_gateway_runtime.DefaultHTTPErrorHandler(ctx, mux, marshaler, w, r, err)
}

// LoadConfig loads configuration from JSON files and environment variables using viper.
func LoadConfig(configOptions *fluffycore_contract_runtime.ConfigOptions) error {
	v := viper.NewWithOptions(viper.KeyDelimiter("__"))
	var err error
	v.SetConfigType("json")
	if !fluffycore_utils.IsEmptyOrNil(configOptions.EnvPrefix) {
		v.SetEnvPrefix(configOptions.EnvPrefix)
	}
	// Environment Variables override everything.
	v.AutomaticEnv()

	// 1. Read in as buffer to set a default baseline.
	rootConfigMap := make(map[string]interface{})
	err = json.Unmarshal(configOptions.RootConfig, &rootConfigMap)
	if err != nil {
		log.Error().Err(err).Msg("ConfigDefaultJSON did not unmarshal")
		return err
	}

	if _, ok := rootConfigMap["APPLICATION_ENVIRONMENT"]; !ok {
		rootConfigMap["APPLICATION_ENVIRONMENT"] = "in-environment"
	}
	if _, ok := rootConfigMap["APPLICATION_NAME"]; !ok {
		rootConfigMap["APPLICATION_NAME"] = "in-environment"
	}
	if _, ok := rootConfigMap["PORT"]; !ok {
		rootConfigMap["PORT"] = 0
	}

	rootConfigMap["NATS_ENABLED"] = fluffycore_utils.BoolEnv("NATS_ENABLED", false)

	if _, ok := rootConfigMap["GRPC_GATEWAY_ENABLED"]; !ok {
		rootConfigMap["GRPC_GATEWAY_ENABLED"] = true
	}
	if _, ok := rootConfigMap["REST_PORT"]; !ok {
		rootConfigMap["REST_PORT"] = 0
	}
	if _, ok := rootConfigMap["PRETTY_LOG"]; !ok {
		rootConfigMap["PRETTY_LOG"] = true
	}
	if _, ok := rootConfigMap["LOG_LEVEL"]; !ok {
		rootConfigMap["LOG_LEVEL"] = "info"
	}
	if _, ok := rootConfigMap["ddProfilerConfig"]; !ok {
		rootConfigMap["ddProfilerConfig"] = map[string]interface{}{
			"enabled":                false,
			"serviceName":            "in-environment",
			"applicationEnvironment": "in-environment",
			"version":                "in-environment",
		}
	}
	rootConfig, err := json.Marshal(rootConfigMap)
	if err != nil {
		log.Error().Err(err).Msg("ConfigDefaultJSON did not marshal")
		return err
	}
	configOptions.RootConfig = rootConfig
	err = v.ReadConfig(bytes.NewBuffer(configOptions.RootConfig))
	if err != nil {
		log.Error().Err(err).Msg("ConfigDefaultJSON did not read in")
		return err
	}

	environment := os.Getenv("APPLICATION_ENVIRONMENT")

	if len(environment) > 0 && len(configOptions.ConfigPath) != 0 {
		v.AddConfigPath(configOptions.ConfigPath)

		configFile := "appsettings." + environment + ".json"
		configPath := path.Join(configOptions.ConfigPath, configFile)
		err = ValidateConfigPath(configPath)
		if err == nil {
			v.SetConfigFile(configPath)
			err = v.MergeInConfig()
			if err != nil {
				return err
			}
			log.Info().Str("configPath", configPath).Msg("Merging in config")
		} else {
			log.Info().Str("configPath", configPath).Msg("Config file not present")
		}
	}

	// we need to do a viper Unmarshal because that is the only way we get the
	// ENV variables to come in
	err = v.Unmarshal(configOptions.Destination, viper.DecodeHook(
		mapstructure.ComposeDecodeHookFunc(
			mapstructure.StringToTimeDurationHookFunc(),
			mapstructure.StringToSliceHookFunc(","),
			mapstructure.TextUnmarshallerHookFunc(),
		),
	))
	if err != nil {
		return err
	}
	// we do all settings here, because a v.AllSettings will NOT bring in the ENV variables
	structs.DefaultTagName = "mapstructure"
	allSettings := structs.Map(configOptions.Destination)

	// normal viper stuff
	myViperEx, err := viperEx.New(allSettings,
		viperEx.WithEnvPrefix(configOptions.EnvPrefix),
		viperEx.WithDelimiter("__"))
	if err != nil {
		return err
	}
	myViperEx.UpdateFromEnv()
	err = myViperEx.Unmarshal(configOptions.Destination)
	return err
}

// ValidateConfigPath just makes sure, that the path provided is a file,
// that can be read
func ValidateConfigPath(configPath string) error {
	s, err := os.Stat(configPath)
	if err != nil {
		return err
	}
	if s.IsDir() {
		return fmt.Errorf("'%s' is a directory, not a normal file", configPath)
	}
	return nil
}
func fixPath(fpath string) string {
	if fpath == "" {
		return ""
	}
	if fpath == "stdout" || fpath == "stderr" {
		return fpath
	}

	// Is it already absolute?
	if filepath.IsAbs(fpath) {
		return filepath.Clean(fpath)
	}

	// Make it absolute
	absPath, err := filepath.Abs(fpath)
	if err != nil {
		return fpath // Return original if Abs fails
	}

	return absPath
}

// asyncServeGRPC serves grpcServer on lis. onError (if non-nil) is called when Serve exits
// with an error other than the normal result of stopping the server, so the runtime can shut
// down instead of staying up serving nothing.
func asyncServeGRPC(ctx context.Context, grpcServer *grpc.Server, lis net.Listener, onError func(error)) async.Future[*fluffycore_async.AsyncResponse] {
	log := zerolog.Ctx(ctx).With().Logger()
	return fluffycore_async.ExecuteWithPromiseAsync(func(promise async.Promise[*fluffycore_async.AsyncResponse]) {
		var err error
		log.Info().Msg("gRPC server starting up")

		defer func() {
			promise.Success(&fluffycore_async.AsyncResponse{
				Message: "End Serve - grpc Server",
				Error:   err,
			})
		}()

		if err = grpcServer.Serve(lis); err != nil {
			if errors.Is(err, grpc.ErrServerStopped) {
				// Serve was called after Stop/GracefulStop: a normal shutdown, not a failure.
				log.Info().Msg("gRPC server has shut down")
				return
			}
			log.Error().Err(err).Msg("gRPC server exited with error; stopping the runtime")
			if onError != nil {
				onError(err)
			}
			return
		}
		log.Info().Msg("gRPC server has shut down")
	})
}

// asyncServeGRPCGatewayMux runs httpServer.ListenAndServe. onError (if non-nil) is called
// when it exits with an error other than http.ErrServerClosed (e.g. the port is taken).
func asyncServeGRPCGatewayMux(httpServer *http.Server, onError func(error)) async.Future[*fluffycore_async.AsyncResponse] {
	return fluffycore_async.ExecuteWithPromiseAsync(func(promise async.Promise[*fluffycore_async.AsyncResponse]) {
		var err error
		log.Info().Msg("gRPC gateway HTTP server starting up")

		defer func() {
			promise.Success(&fluffycore_async.AsyncResponse{
				Message: "End Serve - http Server",
				Error:   err,
			})
		}()

		if err = httpServer.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Error().Err(err).Msg("gRPC gateway HTTP server exited with error; stopping the runtime")
			if onError != nil {
				onError(err)
			}
			return
		}
		err = nil // http.ErrServerClosed is expected during graceful shutdown
		log.Info().Msg("gRPC gateway HTTP server has shut down")
	})
}

// newGatewayHTTPServer builds the gRPC-Gateway HTTP server. It used to set no timeouts, so
// a client could hold a connection open indefinitely by trickling request headers.
// ReadTimeout/WriteTimeout stay unset on purpose: they would cut off streaming calls.
func newGatewayHTTPServer(addr string, handler http.Handler) *http.Server {
	return &http.Server{
		Addr:              addr,
		Handler:           handler,
		ReadHeaderTimeout: gatewayReadHeaderTimeout,
		IdleTimeout:       gatewayIdleTimeout,
	}
}

// shutdownHTTPServer gracefully shuts srv down, giving up after timeout or as soon as
// force is cancelled, in which case the remaining connections are closed. It used to call
// Shutdown with context.Background(), which waits forever for a stuck request.
func shutdownHTTPServer(force context.Context, srv *http.Server, timeout time.Duration) {
	ctx, cancel := context.WithTimeout(force, timeout)
	defer cancel()
	if err := srv.Shutdown(ctx); err != nil {
		log.Warn().Err(err).Msg("gRPC gateway HTTP server did not shut down gracefully; closing remaining connections")
		if cerr := srv.Close(); cerr != nil {
			log.Error().Err(cerr).Msg("Failed to close gRPC gateway HTTP server")
		}
	}
}

// gracefulStopGRPC runs srv.GracefulStop, falling back to srv.Stop after timeout or as soon
// as force is cancelled. GracefulStop alone waits for every in-flight RPC, so a single
// long-lived stream used to hang shutdown forever. It reports whether the graceful stop
// completed on its own.
func gracefulStopGRPC(force context.Context, srv *grpc.Server, timeout time.Duration) bool {
	if srv == nil {
		return true
	}
	done := make(chan struct{})
	go func() {
		srv.GracefulStop()
		close(done)
	}()
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case <-done:
		return true
	case <-timer.C:
		log.Warn().Dur("timeout", timeout).Msg("gRPC server did not stop gracefully in time; forcing stop")
	case <-force.Done():
		log.Warn().Msg("Forcing gRPC server stop")
	}
	// Stop closes every connection, which also unblocks the pending GracefulStop.
	srv.Stop()
	<-done
	return false
}
