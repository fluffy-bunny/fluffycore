package nats_micro_service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	di "github.com/fluffy-bunny/fluffy-dozm-di"
	contracts_endpoint "github.com/fluffy-bunny/fluffycore/contracts/endpoint"
	contracts_nats_micro_service "github.com/fluffy-bunny/fluffycore/contracts/nats_micro_service"
	nats_client "github.com/fluffy-bunny/fluffycore/nats/client"
	fluffycore_utils "github.com/fluffy-bunny/fluffycore/utils"
	status "github.com/gogo/status"
	jsonpath "github.com/mdaverde/jsonpath"
	nats "github.com/nats-io/nats.go"
	micro "github.com/nats-io/nats.go/micro"
	zerolog "github.com/rs/zerolog"
	grpc "google.golang.org/grpc"
	codes "google.golang.org/grpc/codes"
	metadata "google.golang.org/grpc/metadata"
	grpcstatus "google.golang.org/grpc/status"
	protojson "google.golang.org/protobuf/encoding/protojson"
	proto "google.golang.org/protobuf/proto"
	protoreflect "google.golang.org/protobuf/reflect/protoreflect"
)

type NATSMicroHandlerInfo struct {
	WildcardToken      string
	ParameterizedToken string
}
type NATSMicroConfig struct {
	NATSUrl         string `json:"natsUrl"`
	ClientID        string `json:"clientId"`
	ClientSecret    string `json:"clientSecret" redact:"true"`
	TimeoutDuration string `json:"timeoutDuration"`
}

// defaultHandlerTimeout bounds each bridged request when no timeout has been configured.
// HandleRequest used to call the gRPC handler with context.Background(), and NATS micro runs
// handlers inline per endpoint, so one hung call stalled that endpoint for good.
// A var so tests can shorten it.
var defaultHandlerTimeout = 30 * time.Second

// handlerTimeoutNanos holds the configured per-request timeout; 0 means defaultHandlerTimeout.
var handlerTimeoutNanos atomic.Int64

// SetHandlerTimeout sets the per-request timeout HandleRequest gives the gRPC call it bridges
// to. d <= 0 restores the default (30s). It is process-wide: generated handlers call
// HandleRequest without a config. NATSMicroServicesContainer.Register applies
// NATSMicroConfig.TimeoutDuration through it when that is set.
func SetHandlerTimeout(d time.Duration) {
	if d < 0 {
		d = 0
	}
	handlerTimeoutNanos.Store(int64(d))
}

func handlerTimeout() time.Duration {
	if d := time.Duration(handlerTimeoutNanos.Load()); d > 0 {
		return d
	}
	return defaultHandlerTimeout
}

// replaceTokenRegex finds ${token} parameters; compiled once rather than per request.
var replaceTokenRegex = regexp.MustCompile(`\$\{([^}]+)\}`)

func AddNatsMicroConfig(builder di.ContainerBuilder, config *NATSMicroConfig) {
	di.AddInstance[*NATSMicroConfig](builder, config)
}
func AddCommonNATSServices(builder di.ContainerBuilder) {
}

type NATSRequestHeaderContainer struct {
	Header map[string][]string `json:"header"`
}
type NATSClientOption struct {
	NC      *nats.Conn    `json:"-"`
	Timeout time.Duration `json:"timeout"`
}

// InjectParameterizedRoutesIntoProtoMessage injects route parameters into a proto message.
func InjectParameterizedRoutesIntoProtoMessage(route string, parameterizedRoute string, m protoreflect.ProtoMessage) (protoreflect.ProtoMessage, error) {
	pJson, err := protojson.Marshal(m)
	if err != nil {
		return nil, err
	}

	var payload interface{}

	err = json.Unmarshal([]byte(pJson), &payload)
	if err != nil {
		return nil, err
	}
	pathMap, err := ExtractRouteParams(route, parameterizedRoute)
	if err != nil {
		return nil, err
	}
	for k, v := range pathMap {
		value, err := jsonpath.Get(payload, k)
		if err != nil {
			return nil, err
		}
		switch value.(type) {
		case string:
			// as is, set the value
			jsonpath.Set(payload, k, v)
		case float64:
			// convert the string to a json int
			// v is a string, convert it to an int

			i64, err := strconv.ParseInt(v, 10, 64)
			if err != nil {
				return nil, err
			}

			jsonpath.Set(payload, k, i64)
		}
	}
	jj, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}

	// we now do a protojson.Unmarshal
	err = protojson.Unmarshal(jj, m)
	if err != nil {
		return nil, err
	}
	return m, nil
}

// Deprecated: Use InjectParameterizedRoutesIntoProtoMessage instead.
func InjectParamaterizedRoutesIntoProtoMessage(route string, parameterizedRoute string, m protoreflect.ProtoMessage) (protoreflect.ProtoMessage, error) {
	return InjectParameterizedRoutesIntoProtoMessage(route, parameterizedRoute, m)
}

// ExtractRouteParams extracts parameter values from a route by matching against a parameterized route pattern.
func ExtractRouteParams(route string, parameterizedRoute string) (map[string]string, error) {
	params := make(map[string]string)

	// Parse and extract tokens from the parameterized route
	tokens, err := parseTokens(parameterizedRoute)
	if err != nil {
		return nil, err
	}

	// Tokenize the route, but respect nested tokens
	routeTokens, err := tokenizeRouteWithNesting(route)
	if err != nil {
		return nil, err
	}

	// Validate equal number of tokens
	if len(routeTokens) != len(tokens) {
		return nil, status.Error(codes.InvalidArgument,
			fmt.Sprintf("token count mismatch: route has %d, parameterized route has %d",
				len(routeTokens), len(tokens)))
	}

	// Match tokens
	for i, token := range tokens {
		// If it's a static token, verify exact match
		if !isParameterToken(token) {
			if token != routeTokens[i] {
				return nil, status.Error(codes.InvalidArgument,
					fmt.Sprintf("route segment mismatch: expected %s, got %s", token, routeTokens[i]))
			}
			continue
		}

		// Extract parameter name (remove ${} )
		paramName := token[2 : len(token)-1]
		params[paramName] = routeTokens[i]
	}

	return params, nil
}

// parseTokens splits a parameterized route the same way the subject is split: on '.',
// keeping ${...} parameters intact. It used to match `\w+|\$\{[^}]+\}`, so a static token
// with a hyphen (e.g. a namespace "my-team") became two tokens and every request failed
// with "token count mismatch".
func parseTokens(expr string) ([]string, error) {
	return tokenizeRouteWithNesting(expr)
}

// Expected output:
// Route: a.${a_id}
// Tokens:
// "a"
// "${a_id}"
//
// Route: a.${blah}.b.${blah}
// Tokens:
// "a"
// "${blah}"
// "b"
// "${blah}"
//
// Route: org.${nestedMessage.orgId}.age.${nestedMessage.age}
// Tokens:
// "org"
// "${nestedMessage.orgId}"
// "age"
// "${nestedMessage.age}"

// tokenizeRouteWithNesting breaks down a route respecting nested structures
func tokenizeRouteWithNesting(route string) ([]string, error) {
	var tokens []string
	var currentToken strings.Builder
	var depth int

	for _, r := range route {
		switch {
		case r == '.' && depth == 0:
			// Normal segment separator at top level
			if currentToken.Len() > 0 {
				tokens = append(tokens, currentToken.String())
				currentToken.Reset()
			}
		case r == '{':
			depth++
			currentToken.WriteRune(r)
		case r == '}':
			depth--
			currentToken.WriteRune(r)
		default:
			currentToken.WriteRune(r)
		}
	}

	// Add last token
	if currentToken.Len() > 0 {
		tokens = append(tokens, currentToken.String())
	}

	return tokens, nil
}

// isParameterToken checks if a token is a parameter token
func isParameterToken(token string) bool {
	return strings.HasPrefix(token, "${") && strings.HasSuffix(token, "}")
}

// TokenToValue is assumed to be defined elsewhere in the codebase
// func TokenToValue(token string) interface{}

// ReplaceTokens replaces tokens in the input string using TokenToValue
func ReplaceTokens(parameterizedToken string, m protoreflect.ProtoMessage) (string, error) {
	// Find all tokens like ${token}
	matches := replaceTokenRegex.FindAllStringSubmatch(parameterizedToken, -1)

	// Create a copy of the input string to modify
	replacedString := parameterizedToken

	pJson, err := protojson.Marshal(m)
	if err != nil {
		return "", err
	}

	var payload interface{}

	err = json.Unmarshal([]byte(pJson), &payload)
	if err != nil {
		return "", err
	}
	// Replace each found token
	for _, match := range matches {
		if len(match) > 1 {
			fullToken := match[0] // The full token like ${orgId}
			tokenName := match[1] // The token name like orgId

			// Use TokenToValue to get the replacement value
			value, err := jsonpath.Get(payload, tokenName)
			if err != nil {
				return "", err
			}
			// Convert the value to string (you might need to adjust this based on actual implementation)
			var stringValue string
			switch v := value.(type) {
			case string:
				stringValue = v
			case int:
				stringValue = strconv.Itoa(v)
			case float64:
				stringValue = strconv.FormatFloat(v, 'f', -1, 64)
			default:
				stringValue = fmt.Sprintf("%v", v)
			}
			// The value becomes a subject token. It used to go in unchecked, so a field like
			// orgId="a.b" or "*" changed the subject -- and so which handler (and whose data)
			// the request reached.
			if err := validateSubjectToken(tokenName, stringValue); err != nil {
				return "", err
			}

			// Replace the token with its value
			replacedString = strings.ReplaceAll(replacedString, fullToken, stringValue)
		}
	}

	return replacedString, nil
}

// HandleNATSClientRequest sends a protobuf request over NATS and unmarshals the response.
func HandleNATSClientRequest[Req proto.Message, Resp proto.Message](
	ctx context.Context,
	client *nats_client.NATSClient,
	subject string,
	request Req,
	response Resp,
) (Resp, error) {

	// Marshal the request
	msg, err := proto.Marshal(request)
	if err != nil {
		return response, fmt.Errorf("failed to marshal request: %w", err)
	}

	subject, err = ReplaceTokens(subject, request)
	if err != nil {
		return response, err
	}

	natsResponse, err := client.RequestWithContext(ctx, subject, msg)
	if err != nil {
		return response, statusFromTransportError(err)
	}

	// The service's gRPC status comes back intact (it used to be flattened to Internal).
	if err := statusFromNATSResponse(natsResponse); err != nil {
		return response, err
	}

	// An empty body is a valid reply: a message whose fields are all defaults marshals to
	// zero bytes. It used to be rejected as "NATS response data is empty" (Internal).
	err = proto.Unmarshal(natsResponse.Data, response)
	if err != nil {
		return response, fmt.Errorf("failed to unmarshal response: %w", err)
	}
	return response, nil
}

// HandleRequest processes an incoming NATS micro request by unmarshaling it,
// injecting parameterized route values, invoking the service method, and responding.
func HandleRequest[Req, Resp any](
	req micro.Request,
	groupName string,
	nmHandlerInfo *NATSMicroHandlerInfo,
	unmarshaler func(*Req) error,
	protoRequestMessage func() (protoreflect.ProtoMessage, error),
	protoMessageToRequest func(protoreflect.ProtoMessage, *Req) error,
	serviceMethod func(context.Context, *Req) (*Resp, error),
) {
	// A panic here runs on the NATS subscription goroutine and takes the whole process down;
	// answer the caller instead, which would otherwise wait out its timeout.
	defer func() {
		if r := recover(); r != nil {
			zerolog.Ctx(context.Background()).Error().Interface("panic", r).Str("subject", req.Subject()).Msg("NATS handler panicked")
			respondError(req, grpcstatus.Error(codes.Internal, "internal error"))
		}
	}()
	ctx, cancel := context.WithTimeout(context.Background(), handlerTimeout())
	defer cancel()
	// propegate all req.Headers to the grpc metadata
	dd := ConvertToStringMap(req.Headers())
	md := metadata.New(dd)
	ctx = metadata.NewOutgoingContext(ctx, md)
	var innerRequest *Req = new(Req)
	if err := unmarshaler(innerRequest); err != nil {
		respondError(req, grpcstatus.Error(codes.InvalidArgument, err.Error()))
		return
	}

	subject := req.Subject()
	pm, err := protoRequestMessage()
	if err != nil {
		// This used to return without responding, leaving the caller to time out.
		respondError(req, grpcstatus.Error(codes.Internal, err.Error()))
		return
	}
	fixedParameterizedToken := nmHandlerInfo.ParameterizedToken
	if fluffycore_utils.IsNotEmptyOrNil(groupName) {
		fixedParameterizedToken = groupName + "." + fixedParameterizedToken
	}
	rr, err := InjectParameterizedRoutesIntoProtoMessage(
		subject,
		fixedParameterizedToken,
		pm)
	if err != nil {
		respondError(req, grpcstatus.Error(codes.InvalidArgument, err.Error()))
		return
	}
	err = protoMessageToRequest(rr, innerRequest)
	if err != nil {
		respondError(req, grpcstatus.Error(codes.InvalidArgument, err.Error()))
		return
	}

	resp, err := serviceMethod(ctx, innerRequest)
	if err != nil {
		// Keep the service's own status (NotFound, PermissionDenied, ...); it used to be "500".
		respondError(req, err)
		return
	}

	// Type assert resp to proto.Message
	respProto, ok := any(resp).(proto.Message)
	if !ok {
		respondError(req, grpcstatus.Error(codes.Internal, "response is not a proto.Message"))
		return
	}

	respBytes, err := proto.Marshal(respProto)
	if err != nil {
		respondError(req, grpcstatus.Error(codes.Internal, err.Error()))
		return
	}

	req.Respond(respBytes)
}

type NATSMicroServicesContainer struct {
	natsMicroServices []micro.Service
	nc                *nats.Conn
	rootContainer     di.Container
	mutex             sync.Mutex
	registered        bool
	// closed is set once the connection has been closed (by Shutdown, or by a failed
	// Register); a second Shutdown is then a no-op.
	closed bool
}

// shutdownDrainTimeout caps how long Shutdown waits for the connection to drain, so
// in-flight requests can still reply, before closing it outright. A var so tests can
// shorten it.
var shutdownDrainTimeout = 10 * time.Second

// drainAndClose drains nc (letting in-flight handlers reply), waiting at most
// shutdownDrainTimeout or until ctx is done, then closes it.
func drainAndClose(ctx context.Context, nc *nats.Conn) {
	if nc == nil || nc.IsClosed() {
		return
	}
	if err := nc.Drain(); err != nil {
		nc.Close()
		return
	}
	timer := time.NewTimer(shutdownDrainTimeout)
	defer timer.Stop()
	ticker := time.NewTicker(25 * time.Millisecond)
	defer ticker.Stop()
	for !nc.IsClosed() {
		select {
		case <-ctx.Done():
			nc.Close()
			return
		case <-timer.C:
			nc.Close()
			return
		case <-ticker.C:
		}
	}
}

// applyConfiguredHandlerTimeout reads NATSMicroConfig.TimeoutDuration, if registered, and
// applies it as the per-request bridge timeout.
func (s *NATSMicroServicesContainer) applyConfiguredHandlerTimeout(log zerolog.Logger) {
	if s.rootContainer == nil {
		return
	}
	cfg, err := di.TryGet[*NATSMicroConfig](s.rootContainer)
	if err != nil || cfg == nil || cfg.TimeoutDuration == "" {
		return
	}
	d, err := time.ParseDuration(cfg.TimeoutDuration)
	if err != nil || d <= 0 {
		log.Warn().Str("timeoutDuration", cfg.TimeoutDuration).Msg("invalid NATSMicroConfig.TimeoutDuration; using the default handler timeout")
		return
	}
	SetHandlerTimeout(d)
}

// NewNATSMicroServicesContainer creates a new container for managing NATS micro service registrations.
func NewNATSMicroServicesContainer(nc *nats.Conn, rootContainer di.Container) *NATSMicroServicesContainer {
	return &NATSMicroServicesContainer{
		nc:            nc,
		rootContainer: rootContainer,
	}
}

// IsAnyNatsHandler returns true if any NATS endpoint registrations exist in the DI container.
func IsAnyNatsHandler(rootContainer di.Container) bool {
	natsMicroServiceRegistrations := di.Get[[]contracts_endpoint.INATSEndpointRegistration](rootContainer)
	return len(natsMicroServiceRegistrations) > 0
}
func (s *NATSMicroServicesContainer) Register(ctx context.Context, conn *grpc.ClientConn) error {
	s.mutex.Lock()
	defer s.mutex.Unlock()
	if s.registered {
		return nil
	}
	if s.closed {
		return grpcstatus.Error(codes.FailedPrecondition, "NATS micro services container is shut down")
	}
	log := zerolog.Ctx(ctx).With().Logger()
	s.applyConfiguredHandlerTimeout(log)

	natsMicroServiceRegistrations := di.Get[[]contracts_endpoint.INATSEndpointRegistration](s.rootContainer)
	for _, reg := range natsMicroServiceRegistrations {
		natsMicroService, err := reg.RegisterFluffyCoreNATSHandler(ctx, s.nc, conn,
			&contracts_nats_micro_service.NATSMicroServiceRegisrationOption{})
		if err != nil {
			log.Error().Err(err).Msg("failed to AddService")
			// Services 1..N-1 used to stay live, and since registered stayed false Shutdown
			// did nothing and the connection was never closed.
			if stopErr := s.stopNATSMicroServices(ctx, s.natsMicroServices); stopErr != nil {
				log.Error().Err(stopErr).Msg("failed to stop NATS micro services after a registration failure")
			}
			s.natsMicroServices = nil
			if s.nc != nil {
				s.nc.Close()
			}
			s.closed = true
			return err
		}
		if natsMicroService == nil {
			log.Warn().Msg("AddService returned nil, most likely due to no NATS handlers")
			continue
		}
		s.natsMicroServices = append(s.natsMicroServices, natsMicroService)
	}
	s.registered = true
	return nil
}

func (s *NATSMicroServicesContainer) Shutdown(ctx context.Context) error {
	s.mutex.Lock()
	defer s.mutex.Unlock()
	if s.closed {
		return nil
	}
	s.closed = true
	log := zerolog.Ctx(ctx).With().Logger()
	var err error
	if s.registered {
		err = s.stopNATSMicroServices(ctx, s.natsMicroServices)
		if err != nil {
			log.Error().Err(err).Msg("failed to StopNATSMicroServices")
		}
	}
	// Stop drains the endpoints asynchronously; closing the connection straight away cut off
	// in-flight requests before they could reply. Drain it (bounded) first. The connection is
	// closed even when registration never completed.
	drainAndClose(ctx, s.nc)
	return err
}

func (s *NATSMicroServicesContainer) stopNATSMicroServices(ctx context.Context, ms []micro.Service) error {
	log := zerolog.Ctx(ctx).With().Logger()
	errs := []error{}
	for _, m := range ms {
		err := m.Stop()
		if err != nil {
			log.Error().Err(err).Msg("failed to Shutdown")
			errs = append(errs, err)
		}
	}
	if len(errs) > 0 {
		return errors.Join(errs...)
	}
	return nil
}

// ConvertToStringMap converts NATS micro headers to a flat string map, taking the first value per key.
func ConvertToStringMap(h micro.Headers) map[string]string {
	result := make(map[string]string)
	for key, values := range h {
		if len(values) > 0 {
			result[key] = values[0]
		}
	}
	return result
}

// SendNATSRequestInterceptor returns a gRPC unary client interceptor that routes
// gRPC calls over NATS using the provided method-to-subject mapping function.
func SendNATSRequestInterceptor(natsClient *nats_client.NATSClient,
	methodToSubject func(string) (string, bool)) grpc.UnaryClientInterceptor {
	return func(ctx context.Context, method string, req, reply any, cc *grpc.ClientConn, invoker grpc.UnaryInvoker, opts ...grpc.CallOption) error {

		subject, ok := methodToSubject(method)
		if !ok {
			return status.Error(codes.Internal, "methodToSubject failed")
		}
		// The outgoing grpc metadata in ctx reaches the service as NATS headers:
		// NATSClient.RequestWithContext does that (plus any token source / ctx modifiers).
		// typecast req to a protomessage
		reqProto, ok := req.(protoreflect.ProtoMessage)
		if !ok {
			return status.Error(codes.Internal, "req is not a protoreflect.ProtoMessage")
		}
		// typecast reply to a protomessage
		replyProto, ok := reply.(protoreflect.ProtoMessage)
		if !ok {
			return status.Error(codes.Internal, "reply is not a protoreflect.ProtoMessage")
		}
		// "go.mapped.dev.proto.cloud.api.business.nats.NATSClientService.ListNATSClient"
		// "go.mapped.dev.proto.mapped.cloud.api.business.nats.NATSClientService.ListNATSClient"

		_, err := HandleNATSClientRequest(ctx, natsClient, subject, reqProto, replyProto)

		return err
	}
}
