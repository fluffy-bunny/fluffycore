package cookie_session_store

import (
	"net/http"

	di "github.com/fluffy-bunny/fluffy-dozm-di"
	contracts_sessions "github.com/fluffy-bunny/fluffycore/echo/contracts/sessions"
	storeopts "github.com/fluffy-bunny/fluffycore/echo/internal/storeopts"
	fluffycore_utils "github.com/fluffy-bunny/fluffycore/utils"
	status "github.com/gogo/status"
	gorilla_sessions "github.com/gorilla/sessions"
	codes "google.golang.org/grpc/codes"
)

type (
	service struct {
		store    *gorilla_sessions.CookieStore
		config   *contracts_sessions.SessionConfig
		sessions map[string]contracts_sessions.ISession
	}
)

var stemService = (*service)(nil)

func init() {
	var _ contracts_sessions.ICookieSessionStore = (*service)(nil)
}
func validateSessionConfig(config *contracts_sessions.SessionConfig) error {
	if config == nil {
		return status.Error(codes.InvalidArgument, "config is required")
	}

	if fluffycore_utils.IsEmptyOrNil(config.EncryptionKey) {
		return status.Error(codes.InvalidArgument, "config.EncryptionKey is required")
	}
	if fluffycore_utils.IsEmptyOrNil(config.AuthenticationKey) {
		return status.Error(codes.InvalidArgument, "config.AuthenticationKey is required")
	}
	if fluffycore_utils.IsEmptyOrNil(config.Domain) {
		return status.Error(codes.InvalidArgument, "config.Domain is required")
	}

	return nil
}
func (s *service) Ctor(
	config *contracts_sessions.SessionConfig,
) (*service, error) {

	err := validateSessionConfig(config)
	if err != nil {
		return nil, err
	}
	var store *gorilla_sessions.CookieStore
	if config.Insecure {
		store = gorilla_sessions.NewCookieStore(
			[]byte(config.AuthenticationKey),
		)
	} else {
		store = gorilla_sessions.NewCookieStore(
			[]byte(config.AuthenticationKey),
			[]byte(config.EncryptionKey),
		)
	}

	storeopts.Apply(store.Options, store.Codecs, config)
	return &service{
		config:   config,
		store:    store,
		sessions: make(map[string]contracts_sessions.ISession),
	}, nil
}

func AddSingletonCookieSessionStore(b di.ContainerBuilder) {
	di.AddSingleton[contracts_sessions.ICookieSessionStore](b,
		stemService.Ctor,
	)
}

func (s *service) New(r *http.Request, name string) (*gorilla_sessions.Session, error) {
	session, err := s.store.New(r, name)
	if session != nil {
		// will be new if the old one is expired.  We still get an error in that case.
		return session, nil
	}
	return nil, err

}
func (s *service) Get(r *http.Request, name string) (*gorilla_sessions.Session, error) {
	// Return the session together with the error (the gorilla convention): for a cookie the
	// store cannot decode (rotated key, expired, tampered) it still returns a fresh session,
	// and the session wrapper recovers with it. Dropping it here made that recovery dead code.
	return s.store.Get(r, name)
}
func (s *service) Save(r *http.Request, w http.ResponseWriter, gs *gorilla_sessions.Session) error {
	return s.store.Save(r, w, gs)
}
func (s *service) MaxAge(age int) {
	storeopts.SetMaxAge(s.store.Options, s.store.Codecs, age)
}
