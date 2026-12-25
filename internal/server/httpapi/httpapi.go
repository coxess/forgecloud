// Package httpapi serves the HTTP API of api/openapi.yaml, the health checks
// and the agent installer. Conventions are in docs/04-api/api-overview.md. It
// calls services only and never touches the database.
package httpapi

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"runtime/debug"
	"slices"
	"strings"
	"time"

	"github.com/getkin/kin-openapi/openapi3"
	"github.com/getkin/kin-openapi/openapi3filter"
	"github.com/google/uuid"
	nethttpmiddleware "github.com/oapi-codegen/nethttp-middleware"

	"github.com/coxess/forgecloud/internal/gen/apiv1"
	"github.com/coxess/forgecloud/internal/server/apperr"
	"github.com/coxess/forgecloud/internal/server/applications"
	"github.com/coxess/forgecloud/internal/server/audit"
	"github.com/coxess/forgecloud/internal/server/deployments"
	"github.com/coxess/forgecloud/internal/server/domains"
	"github.com/coxess/forgecloud/internal/server/identity"
	"github.com/coxess/forgecloud/internal/server/projects"
	"github.com/coxess/forgecloud/internal/server/ratelimit"
	"github.com/coxess/forgecloud/internal/server/servers"
	"github.com/coxess/forgecloud/internal/shared/secret"
)

const (
	basePath = "/api/v1"
	// maxBody bounds request bodies.
	maxBody = 1 << 20
	// readyTimeout bounds the readiness check.
	readyTimeout = 3 * time.Second
)

// Rate limits of docs/04-api/api-overview.md.
const (
	loginsPerMinutePerIP    = 10
	loginsPerMinutePerEmail = 5
	bootstrapsPerHourPerIP  = 10
	changesPerMinute        = 60
	readsPerMinute          = 600
	// maxLoginDelay is the longest a login is held back before it is refused.
	maxLoginDelay = 30 * time.Second
)

// Options are the dependencies of the handler.
type Options struct {
	Identity *identity.Service
	Servers  *servers.Service

	Projects     *projects.Service
	Applications *applications.Service
	Domains      *domains.Service
	// ActiveDeployment, if set, describes the deployment an application runs.
	ActiveDeployment func(context.Context, uuid.UUID) (*apiv1.Deployment, error)
	// Deployments serves deployments and their logs. Nil answers them with 503.
	Deployments *deployments.Service
	// Live enables the WebSocket. It needs Deployments and PublicURL.
	Live *Live
	// Ready reports whether the database is reachable and migrated. Nil means
	// always ready.
	Ready func(context.Context) error
	// PublicURL is the dashboard URL, whose origin may make changes.
	PublicURL *url.URL
	// TrustedProxies are the peers whose X-Forwarded-For header is believed,
	// which is the bundled Caddy.
	TrustedProxies []netip.Prefix
	// InstallDir holds the agent installer and binaries. Empty disables
	// /install/.
	InstallDir string
	// Observe, if set, receives the duration of every request. The route is the
	// operation ID or a fixed name, so it never holds an identifier.
	Observe func(method, route string, status int, duration time.Duration)
	Log     *slog.Logger
	Now     func() time.Time
}

type api struct {
	deployments      *deployments.Service
	projects         *projects.Service
	applications     *applications.Service
	domains          *domains.Service
	activeDeployment func(context.Context, uuid.UUID) (*apiv1.Deployment, error)

	identity   *identity.Service
	servers    *servers.Service
	ready      func(context.Context) error
	proxies    []netip.Prefix
	installDir string
	measure    func(method, route string, status int, duration time.Duration)
	log        *slog.Logger
	// public lists "METHOD path" of operations that need no session.
	public map[string]bool

	loginsByIP    *ratelimit.Limiter
	loginsByEmail *ratelimit.Limiter
	bootstraps    *ratelimit.Limiter
	changes       *ratelimit.Limiter
	reads         *ratelimit.Limiter
	// sleep holds back a throttled login.
	sleep func(context.Context, time.Duration) error

	handler http.Handler
}

// New returns the handler of the API listener.
func New(o Options) (http.Handler, error) {
	a, err := newAPI(o)
	if err != nil {
		return nil, err
	}
	return a.handler, nil
}

func newAPI(o Options) (*api, error) {
	if o.Identity == nil || o.Servers == nil || o.Log == nil || o.Now == nil {
		return nil, errors.New("httpapi: identity, servers, log and clock are required")
	}
	spec, err := apiv1.GetSpec()
	if err != nil {
		return nil, fmt.Errorf("load OpenAPI document: %w", err)
	}
	if o.Projects == nil || o.Applications == nil || o.Domains == nil {
		return nil, errors.New("httpapi: projects, applications and domains are required")
	}
	a := &api{
		projects:         o.Projects,
		applications:     o.Applications,
		domains:          o.Domains,
		activeDeployment: o.ActiveDeployment,

		identity:      o.Identity,
		servers:       o.Servers,
		ready:         o.Ready,
		proxies:       o.TrustedProxies,
		installDir:    o.InstallDir,
		log:           o.Log,
		public:        publicOperations(spec),
		loginsByIP:    ratelimit.New(loginsPerMinutePerIP, time.Minute, o.Now),
		loginsByEmail: ratelimit.New(loginsPerMinutePerEmail, time.Minute, o.Now),
		bootstraps:    ratelimit.New(bootstrapsPerHourPerIP, time.Hour, o.Now),
		changes:       ratelimit.New(changesPerMinute, time.Minute, o.Now),
		reads:         ratelimit.New(readsPerMinute, time.Minute, o.Now),
		sleep:         sleep,
		measure:       o.Observe,
	}

	if o.Deployments != nil {
		a.deployments = o.Deployments
		a.activeDeployment = func(ctx context.Context, id uuid.UUID) (*apiv1.Deployment, error) {
			v, err := o.Deployments.Active(ctx, id)
			if err != nil {
				return nil, err
			}
			d := deploymentDTO(v)
			return &d, nil
		}
	}

	// Requests are validated against the document after authentication, so
	// that anonymous callers learn nothing from validation errors.
	validate := nethttpmiddleware.OapiRequestValidatorWithOptions(spec, &nethttpmiddleware.Options{
		SilenceServersWarning: true,
		Options: openapi3filter.Options{
			AuthenticationFunc: openapi3filter.NoopAuthenticationFunc,
			MultiError:         true,
		},
		ErrorHandlerWithOpts: a.validationFailed,
	})
	generated := apiv1.HandlerWithOptions(
		apiv1.NewStrictHandlerWithOptions(&handlers{a}, []apiv1.StrictMiddlewareFunc{a.label}, apiv1.StrictHTTPServerOptions{
			RequestErrorHandlerFunc: func(w http.ResponseWriter, r *http.Request, _ error) {
				a.writeProblem(w, r, apperr.MalformedRequest, "The request body cannot be read.", nil)
			},
			ResponseErrorHandlerFunc: a.writeError,
		}),
		apiv1.StdHTTPServerOptions{BaseURL: basePath, ErrorHandlerFunc: a.badParameter},
	)

	csrf := http.NewCrossOriginProtection()
	if o.PublicURL != nil {
		if err := csrf.AddTrustedOrigin(origin(o.PublicURL)); err != nil {
			return nil, fmt.Errorf("trust the public URL: %w", err)
		}
	}
	csrf.SetDenyHandler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		a.writeProblem(w, r, apperr.CrossOriginRequest, "Cross-origin requests are not allowed.", nil)
	}))

	mux := http.NewServeMux()
	mux.Handle(basePath+"/", csrf.Handler(a.limitBody(a.authenticate(validate(keepPatchFields(generated))))))
	if o.Live != nil && o.Deployments != nil && o.PublicURL != nil {
		socket := a.socketHandler(*o.Live, origin(o.PublicURL))
		mux.HandleFunc("GET "+basePath+"/ws", func(w http.ResponseWriter, r *http.Request) {
			stateFrom(r.Context()).route = "websocket"
			socket.ServeHTTP(w, r)
		})
	}
	mux.HandleFunc("GET /healthz", a.health)
	mux.HandleFunc("GET /readyz", a.readiness)
	mux.HandleFunc("GET /install/{file}", a.install)
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		a.writeProblem(w, r, apperr.NotFound, "Not found.", nil)
	})
	a.handler = a.observe(a.secure(a.recover(mux)))
	return a, nil
}

// publicOperations reads which operations override the session requirement.
func publicOperations(spec *openapi3.T) map[string]bool {
	public := map[string]bool{}
	for path, item := range spec.Paths.Map() {
		for method, op := range item.Operations() {
			if op.Security != nil && len(*op.Security) == 0 {
				public[method+" "+basePath+path] = true
			}
		}
	}
	return public
}

// origin is the form browsers send, without a default port.
func origin(u *url.URL) string {
	host := u.Host
	if port := u.Port(); (u.Scheme == "https" && port == "443") || (u.Scheme == "http" && port == "80") {
		host = strings.TrimSuffix(host, ":"+port)
	}
	return u.Scheme + "://" + host
}

type requestKey struct{}

// requestState is shared by the middleware of one request.
type requestState struct {
	id        string
	ip        netip.Addr
	userAgent string
	// previous is the session token the browser already holds.
	previous secret.String
	route    string
	actor    string
}

func stateFrom(ctx context.Context) *requestState {
	if state, ok := ctx.Value(requestKey{}).(*requestState); ok {
		return state
	}
	return &requestState{}
}

// observe assigns the request ID and client address, then logs and measures
// the request.
func (a *api) observe(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		state := &requestState{
			id: "req_" + strings.ToLower(rand.Text()[:12]), ip: a.clientIP(r), route: "other",
			userAgent: r.UserAgent(), previous: sessionToken(r),
		}
		ctx := context.WithValue(r.Context(), requestKey{}, state)
		ctx = audit.WithRequest(ctx, audit.RequestInfo{ID: state.id, IP: state.ip})
		w.Header().Set("X-Request-ID", state.id)
		recorder := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
		next.ServeHTTP(recorder, r.WithContext(ctx))

		elapsed := time.Since(start)
		if a.measure != nil {
			a.measure(methodLabel(r.Method), state.route, recorder.status, elapsed)
		}
		// Health checks arrive every few seconds.
		level := slog.LevelInfo
		if state.route == "healthz" || state.route == "readyz" {
			level = slog.LevelDebug
		}
		attrs := []slog.Attr{
			slog.String("request_id", state.id), slog.String("method", r.Method), slog.String("route", state.route),
			slog.Int("status", recorder.status), slog.Duration("duration", elapsed), slog.String("ip", state.ip.String()),
		}
		if state.actor != "" {
			attrs = append(attrs, slog.String("actor_id", state.actor))
		}
		a.log.LogAttrs(ctx, level, "request", attrs...)
	})
}

type statusRecorder struct {
	http.ResponseWriter
	status  int
	written bool
}

func (w *statusRecorder) WriteHeader(status int) {
	if !w.written {
		w.status, w.written = status, true
	}
	w.ResponseWriter.WriteHeader(status)
}

func (w *statusRecorder) Write(b []byte) (int, error) {
	w.written = true
	return w.ResponseWriter.Write(b)
}

// Unwrap lets http.ResponseController reach the connection.
func (w *statusRecorder) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// ReadFrom keeps the efficient file transfer of the connection.
func (w *statusRecorder) ReadFrom(r io.Reader) (int64, error) {
	w.written = true
	return io.Copy(w.ResponseWriter, r)
}

func methodLabel(method string) string {
	switch method {
	case http.MethodGet, http.MethodHead, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete, http.MethodOptions:
		return method
	default:
		return "other"
	}
}

// secure sets the security headers of docs/05-security/security-architecture.md.
// Caddy adds HSTS.
func (a *api) secure(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", "default-src 'none'; frame-ancestors 'none'")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("Cache-Control", "no-store")
		next.ServeHTTP(w, r)
	})
}

func (a *api) recover(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			v := recover()
			if v == nil {
				return
			}
			if v == http.ErrAbortHandler {
				panic(v)
			}
			a.log.ErrorContext(r.Context(), "panic in request", slog.String("request_id", stateFrom(r.Context()).id),
				slog.Any("panic", v), slog.String("stack", string(debug.Stack())))
			a.writeProblem(w, r, apperr.Internal, "", nil)
		}()
		next.ServeHTTP(w, r)
	})
}

func (a *api) limitBody(next http.Handler) http.Handler {
	limited := http.MaxBytesHandler(next, maxBody)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.ContentLength > maxBody {
			a.writeProblem(w, r, apperr.MalformedRequest, "The request body is larger than 1 MiB.", nil)
			return
		}
		limited.ServeHTTP(w, r)
	})
}

// label records the operation of a request, for logs and metrics.
func (a *api) label(next apiv1.StrictHandlerFunc, operationID string) apiv1.StrictHandlerFunc {
	return func(ctx context.Context, w http.ResponseWriter, r *http.Request, request any) (any, error) {
		stateFrom(ctx).route = operationID
		return next(ctx, w, r, request)
	}
}

type patchKey struct{}

// keepPatchFields keeps the validated body of a PATCH, since the generated
// types cannot tell an absent field from null.
func keepPatchFields(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if body, ok := r.Body.(interface{ ValidatedValue() any }); ok && r.Method == http.MethodPatch {
			if fields, ok := body.ValidatedValue().(map[string]any); ok {
				r = r.WithContext(context.WithValue(r.Context(), patchKey{}, fields))
			}
		}
		next.ServeHTTP(w, r)
	})
}

// clientIP is the peer, unless the peer is a trusted proxy. Then it is the
// last X-Forwarded-For entry that is not one.
func (a *api) clientIP(r *http.Request) netip.Addr {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	peer, err := netip.ParseAddr(host)
	if err != nil {
		return netip.Addr{}
	}
	peer = peer.Unmap().WithZone("")
	if !a.trusted(peer) {
		return peer
	}
	forwarded := strings.Split(strings.Join(r.Header.Values("X-Forwarded-For"), ","), ",")
	for _, entry := range slices.Backward(forwarded) {
		addr, err := netip.ParseAddr(strings.TrimSpace(entry))
		if err != nil {
			break
		}
		peer = addr.Unmap().WithZone("")
		if !a.trusted(peer) {
			break
		}
	}
	return peer
}

func (a *api) trusted(addr netip.Addr) bool {
	return slices.ContainsFunc(a.proxies, func(p netip.Prefix) bool { return p.Contains(addr) })
}

func (a *api) health(w http.ResponseWriter, r *http.Request) {
	stateFrom(r.Context()).route = "healthz"
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

func (a *api) readiness(w http.ResponseWriter, r *http.Request) {
	stateFrom(r.Context()).route = "readyz"
	if a.ready != nil {
		ctx, cancel := context.WithTimeout(r.Context(), readyTimeout)
		defer cancel()
		if err := a.ready(ctx); err != nil {
			a.log.WarnContext(ctx, "not ready", slog.Any("error", err))
			a.writeProblem(w, r, apperr.ServiceUnavailable, "The server is not ready.", nil)
			return
		}
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "ready"})
}

func writeJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

func sleep(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-timer.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
