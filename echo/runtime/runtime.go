package runtime

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"reflect"
	"runtime/debug"
	"strconv"
	"strings"
	"syscall"

	di "github.com/fluffy-bunny/fluffy-dozm-di"
	fluffycore_async "github.com/fluffy-bunny/fluffycore/async"
	fluffycore_contracts_runtime "github.com/fluffy-bunny/fluffycore/contracts/runtime"
	contracts_container "github.com/fluffy-bunny/fluffycore/echo/contracts/container"
	contracts_handler "github.com/fluffy-bunny/fluffycore/echo/contracts/handler"
	echo_contracts_startup "github.com/fluffy-bunny/fluffycore/echo/contracts/startup"
	middleware_container "github.com/fluffy-bunny/fluffycore/echo/middleware/container"
	middleware_logger "github.com/fluffy-bunny/fluffycore/echo/middleware/logger"
	services_contextaccessor "github.com/fluffy-bunny/fluffycore/echo/services/contextaccessor"
	services_cookies_insecure "github.com/fluffy-bunny/fluffycore/echo/services/cookies/insecure"
	services_handler "github.com/fluffy-bunny/fluffycore/echo/services/handler"
	core_echo_templates "github.com/fluffy-bunny/fluffycore/echo/templates"
	"github.com/fluffy-bunny/fluffycore/nats/nats_micro_service"
	fluffycore_runtime "github.com/fluffy-bunny/fluffycore/runtime"
	fluffycore_services_common "github.com/fluffy-bunny/fluffycore/services/common"
	fluffycore_utils "github.com/fluffy-bunny/fluffycore/utils"
	uuid "github.com/google/uuid"
	table "github.com/jedib0t/go-pretty/v6/table"
	echo "github.com/labstack/echo/v5"
	async "github.com/reugn/async"
	zerolog "github.com/rs/zerolog"
	log "github.com/rs/zerolog/log"
	pkgerrors "github.com/rs/zerolog/pkgerrors"
)

type (
	// Runtime ...
	Runtime struct {
		Startup       echo_contracts_startup.IStartup
		Container     di.Container
		echo          *echo.Echo
		instanceID    string
		configOptions *fluffycore_contracts_runtime.ConfigOptions
		waitChannel   chan os.Signal
		cancel        context.CancelFunc
		prettyLog     bool
	}
)

// New creates a new runtime
func New(startup echo_contracts_startup.IStartup) *Runtime {
	return &Runtime{
		Startup:     startup,
		instanceID:  uuid.New().String(),
		waitChannel: make(chan os.Signal, 1),
	}
}

// Stop ...
// Stop never blocks: if a stop is already pending (or the runtime already shut down and
// nobody is waiting) the extra request is dropped.
func (s *Runtime) Stop() {
	select {
	case s.waitChannel <- os.Interrupt:
	default:
	}
}

// notifySignals routes the shutdown signals to waitChannel.
func (s *Runtime) notifySignals() {
	signal.Notify(
		s.waitChannel,
		os.Interrupt,
		syscall.SIGINT,
		syscall.SIGQUIT,
		syscall.SIGTERM,
	)
}

// Wait for someone to call stop
func (s *Runtime) Wait() {
	s.notifySignals()
	<-s.waitChannel
}

// GetContainer returns the container
func (s *Runtime) GetContainer() di.Container {
	return s.Container
}
func (s *Runtime) phase1() error {
	s.configOptions = s.Startup.GetConfigOptions()
	err := fluffycore_runtime.LoadConfig(s.configOptions)
	if err != nil {
		return err
	}
	prettyLog := false
	prettyLogValue := os.Getenv("PRETTY_LOG")

	if len(prettyLogValue) != 0 {
		b, err := strconv.ParseBool(prettyLogValue)
		if err == nil {
			prettyLog = b
		}
	}
	s.prettyLog = prettyLog
	if prettyLog {
		log.Logger = log.Output(zerolog.ConsoleWriter{Out: os.Stderr})
	}

	zerolog.TimeFieldFormat = zerolog.TimeFormatUnix
	zerolog.ErrorStackMarshaler = pkgerrors.MarshalStack
	logLevel := os.Getenv("LOG_LEVEL")
	if len(logLevel) == 0 {
		logLevel = "info"
	}
	level, err := zerolog.ParseLevel(strings.ToLower(logLevel))
	if err != nil {
		log.Warn().Str("LOG_LEVEL", logLevel).Msg("Unknown log level, defaulting to info")
		level = zerolog.InfoLevel
	}
	zerolog.SetGlobalLevel(level)
	log.Info().Msgf("Starting %s", log.Logger.GetLevel().String())
	return nil
}

func (s *Runtime) phase2() error {
	builder := di.Builder()
	builder.ConfigureOptions(func(o *di.Options) {
		o.ValidateScopes = true
		o.ValidateOnBuild = true
	})
	err := s.addDefaultServices(builder)
	if err != nil {
		log.Error().Err(err).Msg("Failed to add default services")
		return err
	}
	containerAccessor := func() di.Container {
		return s.Container
	}
	di.AddSingleton[contracts_container.ContainerAccessor](builder,
		func() contracts_container.ContainerAccessor {
			return containerAccessor
		})

	err = s.Startup.ConfigureServices(builder)
	if err != nil {
		log.Error().Err(err).Msg("Failed to configure services")
		return err
	}
	for _, hooks := range s.Startup.GetHooks() {
		if hooks.PrebuildHook != nil {
			err = hooks.PrebuildHook(builder)
			if err != nil {
				log.Error().Err(err).Msg("Failed to prebuild hook")
				return err
			}
		}
	}
	s.Container = builder.Build()

	for _, hooks := range s.Startup.GetHooks() {
		if hooks.PostBuildHook != nil {
			err = hooks.PostBuildHook(s.Container)
			if err != nil {
				log.Error().Err(err).Msg("Failed to postbuild hook")
				return err
			}
		}
	}

	s.Startup.SetContainer(s.Container)
	return nil
}
func (s *Runtime) phase3() error {
	s.echo = echo.New()
	//Set Renderer
	renderer, err := core_echo_templates.GetTemplateRender("./static/templates")
	if err != nil {
		return fmt.Errorf("failed to initialize template renderer: %w", err)
	}
	s.echo.Renderer = renderer

	// MIDDLEWARE
	//-------------------------------------------------------
	// Recovery middleware first so it catches panics from all subsequent middleware and handlers.
	s.echo.Use(recoverMiddleware)

	s.echo.Use(middleware_logger.EnsureContextLogger(s.Container))

	s.echo.Use(middleware_logger.EnsureContextLoggerOTEL(s.Container))

	s.echo.Use(middleware_container.EnsureScopedContainer(s.Container))

	app := s.echo.Group("")

	// we have all our required upfront middleware running
	// now we can add the optional startup ones.
	// A failed Configure (e.g. while installing auth middleware) must not start the server.
	if err := s.Startup.Configure(s.echo, s.Container); err != nil {
		return fmt.Errorf("startup Configure failed: %w", err)
	}
	if err := s.Startup.RegisterStaticRoutes(s.echo); err != nil {
		return fmt.Errorf("startup RegisterStaticRoutes failed: %w", err)
	}

	// register our handlers
	handlerFactory := di.Get[contracts_handler.IHandlerFactory](s.Container)
	handlerFactory.RegisterHandlers(app)
	scopeFactory := di.Get[di.ScopeFactory](s.Container)
	scope := scopeFactory.CreateScope()
	defer scope.Dispose()
	scopedContainer := scope.Container()
	descriptors := scopedContainer.GetDescriptors()

	// With PRETTY_LOG (local development) the handlers are a readable table on stdout. Otherwise
	// they are one JSON line, not a table that log collectors split into a plain-text entry per row.
	t := table.NewWriter()
	t.SetTitle("Handler Definitions")
	t.SetOutputMirror(os.Stdout)
	t.AppendHeader(table.Row{"Verbs", "Path"})
	handlers := zerolog.Arr()
	for _, descriptor := range descriptors {
		found := false
		for _, serviceType := range descriptor.ImplementedInterfaceTypes {
			if serviceType == reflect.TypeOf((*contracts_handler.IHandler)(nil)).Elem() {
				found = true
				break
			}
		}
		if !found {
			continue
		}
		metaData := descriptor.Metadata
		httpVerbs, _ := metaData["httpVerbs"].([]contracts_handler.HTTPVERB)
		verbBldr := strings.Builder{}

		for idx, verb := range httpVerbs {
			verbBldr.WriteString(verb.String())
			if idx < len(httpVerbs)-1 {
				verbBldr.WriteString(",")
			}
		}
		path, _ := metaData["path"].(string)

		t.AppendRow([]interface{}{verbBldr.String(), string(path)})
		handlers.Dict(zerolog.Dict().
			Str("verbs", verbBldr.String()).
			Str("path", path))
	}
	if s.prettyLog {
		t.Render()
	} else {
		log.Info().Array("handlers", handlers).Msg("Handler definitions")
	}
	return nil
}

// recoverMiddleware turns a panic into a 500, logging the value and stack through the
// request's logger. http.ErrAbortHandler is re-panicked: net/http uses it to abort a
// response silently and expects to see it.
func recoverMiddleware(next echo.HandlerFunc) echo.HandlerFunc {
	return func(c *echo.Context) (err error) {
		defer func() {
			r := recover()
			if r == nil {
				return
			}
			if e, ok := r.(error); ok && errors.Is(e, http.ErrAbortHandler) {
				panic(r)
			}
			logger := zerolog.Ctx(c.Request().Context())
			if logger.GetLevel() == zerolog.Disabled {
				logger = &log.Logger
			}
			logger.Error().
				Str("panic", fmt.Sprint(r)).
				Str("stack", string(debug.Stack())).
				Str("method", c.Request().Method).
				Str("route", c.Path()).
				Msg("recovered from panic in handler")
			err = echo.ErrInternalServerError
		}()
		return next(c)
	}
}

func (s *Runtime) finalPhase() error {
	// Finally start the server
	//----------------------------------------------------------------------------------
	startupOptions := s.Startup.GetOptions()
	if startupOptions == nil {
		err := errors.New("startup options are nil")
		log.Error().Err(err).Msg("Failed to start server")
		return err
	}
	bindAddr := ""
	if fluffycore_utils.BoolEnv("DEV_BIND_LOCALHOST", false) {
		bindAddr = "127.0.0.1"
	}
	address := fmt.Sprintf("%s:%v", bindAddr, startupOptions.Port)

	for _, hooks := range s.Startup.GetHooks() {
		if hooks.PreStartHook != nil {
			err := hooks.PreStartHook(s.echo)
			if err != nil {
				log.Error().Err(err).Msg("Failed to prestart hook")
				return err
			}
		}
	}
	// The serve context is created here, before the serve goroutine starts, so s.cancel is
	// written and read on this goroutine only, and a Stop() that lands before the server is
	// up still cancels it.
	ctx, cancel := context.WithCancel(context.Background())
	s.cancel = cancel
	defer cancel()
	serveDone := make(chan struct{})
	future := fluffycore_async.ExecuteWithPromiseAsync(func(promise async.Promise[*fluffycore_async.AsyncResponse]) {
		var err error
		defer func() {
			close(serveDone)
			promise.Success(&fluffycore_async.AsyncResponse{
				Message: "End Serve - echo Server",
				Error:   err,
			})
		}()
		log.Info().Msg("server starting up")
		sc := echo.StartConfig{Address: address}
		err = sc.Start(ctx, s.echo)
		if err != nil {
			log.Error().Err(err).Msg("failed to start server")
		}
	})
	// wait for an interupt to come in, or for the server to stop on its own (e.g. the
	// port is in use): then Run returns its error instead of blocking forever.
	s.notifySignals()
	stopRequested := false
	select {
	case <-s.waitChannel:
		stopRequested = true
	case <-serveDone:
	}

	if stopRequested {
		for _, hooks := range s.Startup.GetHooks() {
			if hooks.PreShutdownHook != nil {
				err := hooks.PreShutdownHook(s.echo)
				if err != nil {
					log.Error().Err(err).Msg("Failed to pre shutdown hook")
				}
			}
		}
	}

	s.cancel()

	response, err := future.Join()
	if err != nil {
		log.Error().Err(err).Msg("Failed to join future")
		return err
	}
	asyncResponse := response
	err = asyncResponse.Error
	if stopRequested && errors.Is(err, context.Canceled) {
		// Stopped before the listener was up: a requested shutdown, not a failure.
		err = nil
	}
	// A failed Start is already logged at error where it happens.
	log.Info().Msg(asyncResponse.Message)
	return err
}

// Run ...
func (s *Runtime) Run() error {
	// Phase 1
	// Load config
	// Setup Logger
	err := s.phase1()
	if err != nil {
		log.Error().Err(err).Msg("phase1")
		return err
	}
	// Phase 2
	// Setup our DI Container
	// Configure services
	err = s.phase2()
	if err != nil {
		log.Error().Err(err).Msg("phase2")
		return err
	}

	// Phase 3
	// Setup Echo
	// Configure middlewares
	err = s.phase3()
	if err != nil {
		log.Error().Err(err).Msg("phase3")
		return err
	}

	// Final Phase
	// Start server and wait
	err = s.finalPhase()
	if err != nil {
		log.Error().Err(err).Msg("finalPhase")
	}

	return err
}

func (s *Runtime) addDefaultServices(builder di.ContainerBuilder) error {
	fluffycore_services_common.AddCommonServices(builder)
	services_contextaccessor.AddScopedIEchoContextAccessor(builder)
	services_handler.AddSingletonIHandlerFactory(builder)
	services_cookies_insecure.AddCookies(builder)
	nats_micro_service.AddCommonNATSServices(builder)
	return nil
}
