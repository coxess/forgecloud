package httpapi

import (
	"context"
	"net/http"
	"strings"

	"github.com/coxess/forgecloud/internal/gen/apiv1"
	"github.com/coxess/forgecloud/internal/server/apperr"
	"github.com/coxess/forgecloud/internal/server/authz"
	"github.com/coxess/forgecloud/internal/server/identity"
	"github.com/coxess/forgecloud/internal/server/ratelimit"
	"github.com/coxess/forgecloud/internal/shared/secret"
)

// sessionCookie has the __Host- prefix, so browsers only accept it with Secure,
// Path=/ and no Domain.
const sessionCookie = "__Host-fc_session"

type sessionKey struct{}

// sessionFrom returns the session that authenticate stored.
func sessionFrom(ctx context.Context) identity.Session {
	session, _ := ctx.Value(sessionKey{}).(identity.Session)
	return session
}

func principal(ctx context.Context) authz.Principal { return sessionFrom(ctx).Principal() }

// authenticate requires a session for every operation that is not public and
// applies the rate limits.
func (a *api) authenticate(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		state := stateFrom(ctx)
		if a.public[r.Method+" "+r.URL.Path] {
			if err := a.limitAnonymous(r, state); err != nil {
				a.writeError(w, r, err)
				return
			}
			next.ServeHTTP(w, r)
			return
		}
		session, err := a.identity.Authenticate(ctx, sessionToken(r))
		if err != nil {
			a.writeError(w, r, err)
			return
		}
		state.actor = session.User.ID.String()
		limiter := a.changes
		if r.Method == http.MethodGet || r.Method == http.MethodHead {
			limiter = a.reads
		}
		if ok, wait := limiter.Allow(state.actor); !ok {
			a.writeError(w, r, rateLimited{wait})
			return
		}
		next.ServeHTTP(w, r.WithContext(context.WithValue(ctx, sessionKey{}, session)))
	})
}

// limitAnonymous limits public operations by client address. Logins are also
// slowed per email address, which needs the body.
func (a *api) limitAnonymous(r *http.Request, state *requestState) error {
	limiter := a.loginsByIP
	if strings.HasSuffix(r.URL.Path, "/auth/bootstrap") {
		limiter = a.bootstraps
	}
	if ok, wait := limiter.Allow(ratelimit.IPKey(state.ip)); !ok {
		return rateLimited{wait}
	}
	return nil
}

func sessionToken(r *http.Request) secret.String {
	cookie, err := r.Cookie(sessionCookie)
	if err != nil {
		return secret.String{}
	}
	return secret.New(cookie.Value)
}

func cookie(value string, maxAge int) *http.Cookie {
	return &http.Cookie{
		Name:     sessionCookie,
		Value:    value,
		Path:     "/",
		Secure:   true,
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		MaxAge:   maxAge,
	}
}

// signedInResponse sends the session cookie with the user.
type signedInResponse struct {
	status int
	result identity.SignedIn
}

func (s signedInResponse) write(w http.ResponseWriter) error {
	http.SetCookie(w, cookie(s.result.Token.Expose(), 0))
	writeJSON(w, s.status, apiv1.SessionResponse{User: userDTO(s.result.User)})
	return nil
}

func (s signedInResponse) VisitBootstrapResponse(w http.ResponseWriter) error { return s.write(w) }
func (s signedInResponse) VisitLoginResponse(w http.ResponseWriter) error     { return s.write(w) }

type signedOutResponse struct{}

func (signedOutResponse) VisitLogoutResponse(w http.ResponseWriter) error {
	http.SetCookie(w, cookie("", -1))
	w.WriteHeader(http.StatusNoContent)
	return nil
}

func userDTO(u identity.User) apiv1.User {
	return apiv1.User{Id: u.ID, Email: u.Email, DisplayName: u.DisplayName, InstanceRole: apiv1.InstanceRole(u.InstanceRole)}
}

// client describes the caller of a sign in. The request is the one behind ctx.
func client(ctx context.Context) identity.Client {
	state := stateFrom(ctx)
	return identity.Client{IP: state.ip, UserAgent: state.userAgent}
}

// Bootstrap implements apiv1.StrictServerInterface.
func (h *handlers) Bootstrap(ctx context.Context, req apiv1.BootstrapRequestObject) (apiv1.BootstrapResponseObject, error) {
	if req.Body == nil {
		return nil, apperr.New(apperr.MalformedRequest, "A request body is required.")
	}
	result, err := h.api.identity.Bootstrap(ctx, identity.BootstrapInput{
		Token:       secret.New(req.Body.Token),
		Email:       req.Body.Email,
		DisplayName: req.Body.DisplayName,
		Password:    secret.New(req.Body.Password),
		Client:      client(ctx),
	})
	if err != nil {
		return nil, err
	}
	return signedInResponse{status: http.StatusCreated, result: result}, nil
}

// Login implements apiv1.StrictServerInterface.
func (h *handlers) Login(ctx context.Context, req apiv1.LoginRequestObject) (apiv1.LoginResponseObject, error) {
	if req.Body == nil {
		return nil, apperr.New(apperr.MalformedRequest, "A request body is required.")
	}
	a := h.api
	wait, ok := a.loginsByEmail.Delay(strings.ToLower(strings.TrimSpace(req.Body.Email)), maxLoginDelay)
	if !ok {
		return nil, rateLimited{wait}
	}
	if wait > 0 {
		if err := a.sleep(ctx, wait); err != nil {
			return nil, err
		}
	}
	result, err := a.identity.Login(ctx, identity.LoginInput{
		Email:    req.Body.Email,
		Password: secret.New(req.Body.Password),
		Previous: stateFrom(ctx).previous,
		Client:   client(ctx),
	})
	if err != nil {
		return nil, err
	}
	return signedInResponse{status: http.StatusOK, result: result}, nil
}

// Logout implements apiv1.StrictServerInterface.
func (h *handlers) Logout(ctx context.Context, _ apiv1.LogoutRequestObject) (apiv1.LogoutResponseObject, error) {
	if err := h.api.identity.Logout(ctx, sessionFrom(ctx)); err != nil {
		return nil, err
	}
	return signedOutResponse{}, nil
}

// GetMe implements apiv1.StrictServerInterface.
func (h *handlers) GetMe(ctx context.Context, _ apiv1.GetMeRequestObject) (apiv1.GetMeResponseObject, error) {
	return apiv1.GetMe200JSONResponse{User: userDTO(sessionFrom(ctx).User)}, nil
}
