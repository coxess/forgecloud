package servers

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/netip"
	"net/url"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/google/uuid"
	"golang.org/x/mod/semver"

	"github.com/coxess/forgecloud/internal/server/apperr"
	"github.com/coxess/forgecloud/internal/server/audit"
	"github.com/coxess/forgecloud/internal/server/authz"
	"github.com/coxess/forgecloud/internal/server/ca"
	"github.com/coxess/forgecloud/internal/server/secrets"
	"github.com/coxess/forgecloud/internal/server/telemetry"
	"github.com/coxess/forgecloud/internal/shared/secret"
)

// Connections closes the stream of a connected agent.
type Connections interface {
	Disconnect(serverID uuid.UUID, reason error)
}

// Config holds the installation facts the module needs.
type Config struct {
	// PublicURL is the dashboard URL, used to download the installer.
	PublicURL *url.URL
	// AgentPort is the port of the agent listener.
	AgentPort string
	// Version is the Control Plane version, used to flag outdated agents.
	Version string
}

// Service implements the server API and the agent facing operations.
type Service struct {
	store       Store
	authority   *ca.Authority
	metrics     *telemetry.Service
	audit       *audit.Recorder
	connections Connections
	log         *slog.Logger
	now         func() time.Time
	config      Config
}

// NewService returns a Service.
func NewService(store Store, authority *ca.Authority, metrics *telemetry.Service, recorder *audit.Recorder, connections Connections, log *slog.Logger, now func() time.Time, config Config) *Service {
	return &Service{store: store, authority: authority, metrics: metrics, audit: recorder, connections: connections, log: log, now: now, config: config}
}

// View is a server as the API shows it.
type View struct {
	Server
	Metrics       *telemetry.Sample
	AgentOutdated bool
	RoutesInSync  bool
}

// Install is what an administrator needs to enrol a server. Token is shown
// once.
type Install struct {
	Command   string
	Token     secret.String
	ExpiresAt time.Time
}

// NewServer registers a server.
type NewServer struct {
	Name       string
	PublicIPv4 *string
	PublicIPv6 *string
}

// Optional tells an absent field from one set to null.
type Optional struct {
	Set   bool
	Value *string
}

// Patch changes only the fields that are set.
type Patch struct {
	Name       *string
	PublicIPv4 Optional
	PublicIPv6 Optional
}

// Counts are servers by state.
type Counts struct {
	Total, Online, Offline, Pending, Revoked int
}

var errServerNotFound = apperr.New(apperr.NotFound, "Server not found.")

// List returns a page of the servers the user may see, newest first. more is
// true when older servers exist.
func (s *Service) List(ctx context.Context, p authz.Principal, limit int, before uuid.UUID) (views []View, more bool, err error) {
	if err := s.authorize(ctx, p, authz.SignedIn, uuid.Nil); err != nil {
		return nil, false, err
	}
	filter := ListFilter{Before: before, Limit: limit + 1}
	if !p.IsAdmin() {
		filter.Member = p.UserID
	}
	servers, err := s.store.List(ctx, filter)
	if err != nil {
		return nil, false, fmt.Errorf("list servers: %w", err)
	}
	if len(servers) > limit {
		servers, more = servers[:limit], true
	}
	views = make([]View, len(servers))
	for i, server := range servers {
		if views[i], err = s.view(ctx, server); err != nil {
			return nil, false, err
		}
	}
	return views, more, nil
}

// Get returns one server.
func (s *Service) Get(ctx context.Context, p authz.Principal, id uuid.UUID) (View, error) {
	if err := s.authorize(ctx, p, authz.ServerRead, id); err != nil {
		return View{}, err
	}
	server, err := s.get(ctx, id)
	if err != nil {
		return View{}, err
	}
	return s.view(ctx, server)
}

// Create registers a server and returns its install command.
func (s *Service) Create(ctx context.Context, p authz.Principal, in NewServer) (View, Install, error) {
	if err := s.authorize(ctx, p, authz.ServerManage, uuid.Nil); err != nil {
		return View{}, Install{}, err
	}
	now := s.now()
	server := Server{ID: uuid.Must(uuid.NewV7()), Status: Pending, CreatedBy: p.UserID, CreatedAt: now}
	var fields []apperr.FieldError
	server.Name, fields = parseName(in.Name, fields)
	server.PublicIPv4, fields = parseAddress("public_ipv4", in.PublicIPv4, true, fields)
	server.PublicIPv6, fields = parseAddress("public_ipv6", in.PublicIPv6, false, fields)
	if len(fields) == 0 && !server.PublicIPv4.IsValid() && !server.PublicIPv6.IsValid() {
		fields = append(fields, noAddress)
	}
	if len(fields) > 0 {
		return View{}, Install{}, apperr.Invalid(fields...)
	}

	token, install := s.newInstall(server.ID, p.UserID, now)
	event := audit.New(ctx, now, "server.register", "server").ByUser(p.UserID).On(server.ID).With("name", server.Name)
	created, err := s.store.Create(ctx, server, token, event)
	if err != nil {
		return View{}, Install{}, s.storeError("register server", err)
	}
	s.audit.Committed(ctx, event)
	view, err := s.view(ctx, created)
	if err != nil {
		return View{}, Install{}, err
	}
	return view, install, nil
}

// Update changes the name or public addresses.
func (s *Service) Update(ctx context.Context, p authz.Principal, id uuid.UUID, patch Patch) (View, error) {
	if err := s.authorize(ctx, p, authz.ServerManage, id); err != nil {
		return View{}, err
	}
	var event audit.Event
	updated, err := s.store.Update(ctx, id, func(server *Server) (audit.Event, error) {
		var fields []apperr.FieldError
		var changed []string
		if patch.Name != nil {
			server.Name, fields = parseName(*patch.Name, fields)
			changed = append(changed, "name")
		}
		if patch.PublicIPv4.Set {
			server.PublicIPv4, fields = parseAddress("public_ipv4", patch.PublicIPv4.Value, true, fields)
			changed = append(changed, "public_ipv4")
		}
		if patch.PublicIPv6.Set {
			server.PublicIPv6, fields = parseAddress("public_ipv6", patch.PublicIPv6.Value, false, fields)
			changed = append(changed, "public_ipv6")
		}
		if len(fields) == 0 && !server.PublicIPv4.IsValid() && !server.PublicIPv6.IsValid() {
			fields = append(fields, noAddress)
		}
		if len(fields) > 0 {
			return audit.Event{}, apperr.Invalid(fields...)
		}
		event = audit.New(ctx, s.now(), "server.update", "server").ByUser(p.UserID).On(id).With("fields", changed)
		return event, nil
	})
	if err != nil {
		return View{}, s.storeError("update server", err)
	}
	s.audit.Committed(ctx, event)
	return s.view(ctx, updated)
}

// Delete removes a server that has no applications and rejects its agent.
func (s *Service) Delete(ctx context.Context, p authz.Principal, id uuid.UUID) error {
	if err := s.authorize(ctx, p, authz.ServerManage, id); err != nil {
		return err
	}
	now := s.now()
	event := audit.New(ctx, now, "server.delete", "server").ByUser(p.UserID).On(id)
	if err := s.store.Delete(ctx, id, now, event); err != nil {
		return s.storeError("delete server", err)
	}
	s.audit.Committed(ctx, event)
	s.connections.Disconnect(id, ErrRevoked)
	s.metrics.Forget(id)
	return nil
}

// CreateEnrollment issues a new install command and invalidates unused ones.
// It is also how a revoked or expired agent is enrolled again.
func (s *Service) CreateEnrollment(ctx context.Context, p authz.Principal, id uuid.UUID) (Install, error) {
	if err := s.authorize(ctx, p, authz.ServerManage, id); err != nil {
		return Install{}, err
	}
	now := s.now()
	token, install := s.newInstall(id, p.UserID, now)
	event := audit.New(ctx, now, "server.enrollment_token.create", "server").ByUser(p.UserID).On(id)
	if err := s.store.ReplaceEnrollmentToken(ctx, token, event); err != nil {
		return Install{}, s.storeError("create enrolment token", err)
	}
	s.audit.Committed(ctx, event)
	return install, nil
}

// Revoke rejects the agent identity at once. It cannot stop containers on a
// host that is no longer trusted.
func (s *Service) Revoke(ctx context.Context, p authz.Principal, id uuid.UUID) (View, error) {
	if err := s.authorize(ctx, p, authz.ServerManage, id); err != nil {
		return View{}, err
	}
	now := s.now()
	event := audit.New(ctx, now, "server.revoke", "server").ByUser(p.UserID).On(id)
	server, err := s.store.Revoke(ctx, id, now, event)
	if err != nil {
		return View{}, s.storeError("revoke server", err)
	}
	s.audit.Committed(ctx, event)
	s.connections.Disconnect(id, ErrRevoked)
	return s.view(ctx, server)
}

const (
	defaultMetricWindow = time.Hour
	// maxMetricBuckets is seven days at the finest step.
	maxMetricBuckets = int(telemetry.Retention/telemetry.Resolution) + 1
)

// Metrics returns samples between from and to, averaged per step, oldest first.
// Nil bounds default to the last hour.
func (s *Service) Metrics(ctx context.Context, p authz.Principal, id uuid.UUID, from, to *time.Time, step time.Duration) ([]telemetry.Sample, error) {
	if err := s.authorize(ctx, p, authz.ServerRead, id); err != nil {
		return nil, err
	}
	if _, err := s.get(ctx, id); err != nil {
		return nil, err
	}
	end := s.now()
	if to != nil {
		end = *to
	}
	start := end.Add(-defaultMetricWindow)
	if from != nil {
		start = *from
	}
	if step <= 0 {
		step = telemetry.Resolution
	}
	if !start.Before(end) {
		return nil, apperr.InvalidField("from", "invalid_range", "from must be before to.")
	}
	if end.Sub(start)/step >= time.Duration(maxMetricBuckets) {
		return nil, apperr.InvalidField("step", "too_many_points", "Use a larger step or a shorter range.")
	}
	return s.metrics.Series(ctx, id, start, end, step)
}

// Overview counts the servers the user may see.
func (s *Service) Overview(ctx context.Context, p authz.Principal) (Counts, error) {
	if err := s.authorize(ctx, p, authz.SignedIn, uuid.Nil); err != nil {
		return Counts{}, err
	}
	member := p.UserID
	if p.IsAdmin() {
		member = uuid.Nil
	}
	byStatus, err := s.store.CountByStatus(ctx, member)
	if err != nil {
		return Counts{}, fmt.Errorf("count servers: %w", err)
	}
	c := Counts{Online: byStatus[Online], Offline: byStatus[Offline], Pending: byStatus[Pending], Revoked: byStatus[Revoked]}
	c.Total = c.Online + c.Offline + c.Pending + c.Revoked
	return c, nil
}

// authorize applies the role matrix and audits refusals. id is nil for actions
// that do not target one server.
func (s *Service) authorize(ctx context.Context, p authz.Principal, action authz.Action, id uuid.UUID) error {
	resource := authz.Instance()
	if id != uuid.Nil {
		granted := false
		if !p.IsAdmin() {
			var err error
			if granted, err = s.store.Granted(ctx, id, p.UserID); err != nil {
				return fmt.Errorf("check server grant: %w", err)
			}
		}
		resource = authz.Server(granted)
	}
	denied := authz.Authorize(p, action, resource)
	if denied == nil {
		return nil
	}
	event := audit.New(ctx, s.now(), string(action), "server").ByUser(p.UserID).On(id).As(audit.Denied)
	if err := s.audit.Record(ctx, event); err != nil {
		return err
	}
	return denied
}

func (s *Service) get(ctx context.Context, id uuid.UUID) (Server, error) {
	server, err := s.store.Get(ctx, id)
	if err != nil {
		return Server{}, s.storeError("read server", err)
	}
	return server, nil
}

func (s *Service) storeError(operation string, err error) error {
	switch {
	case errors.Is(err, ErrNotFound):
		return errServerNotFound
	case errors.Is(err, ErrNameTaken):
		return apperr.New(apperr.AlreadyExists, "A server with this name already exists.")
	case errors.Is(err, ErrInUse):
		return apperr.New(apperr.ResourceInUse, "The server still has applications.")
	default:
		return fmt.Errorf("%s: %w", operation, err)
	}
}

func (s *Service) view(ctx context.Context, server Server) (View, error) {
	sample, err := s.metrics.Latest(ctx, server.ID)
	if err != nil {
		return View{}, err
	}
	return View{
		Server:        server,
		Metrics:       sample,
		AgentOutdated: outdated(server.AgentVersion, s.config.Version),
		RoutesInSync:  server.RoutesError == "" && server.RoutesAppliedGeneration == server.RoutesGeneration,
	}, nil
}

func (s *Service) newInstall(serverID, userID uuid.UUID, now time.Time) (EnrollmentToken, Install) {
	token := secrets.NewToken(secrets.EnrollmentTokenPrefix)
	expires := now.Add(EnrollmentTokenLifetime)
	stored := EnrollmentToken{
		ID:        uuid.Must(uuid.NewV7()),
		ServerID:  serverID,
		Hash:      secrets.HashToken(token.Expose()),
		ExpiresAt: expires,
		CreatedBy: userID,
	}
	return stored, Install{Command: s.installCommand(), Token: token, ExpiresAt: expires}
}

// installCommand does not contain the token. The installer asks for it, so that
// it stays out of shell history and the process list.
func (s *Service) installCommand() string {
	base := strings.TrimSuffix(s.config.PublicURL.String(), "/")
	address := net.JoinHostPort(s.config.PublicURL.Hostname(), s.config.AgentPort)
	if strings.Contains(address, "[") {
		address = "'" + address + "'"
	}
	command := fmt.Sprintf("curl -fsSL %s/install/agent.sh -o agent.sh && sudo sh agent.sh --server %s --ca-pin %s",
		base, address, s.authority.Pin())
	// The installer assumes port 443 for its downloads.
	if port := s.config.PublicURL.Port(); port != "" && port != "443" && s.config.PublicURL.Scheme == "https" {
		download := base + "/install"
		if strings.Contains(download, "[") {
			download = "'" + download + "'"
		}
		command += " --download-url " + download
	}
	return command
}

var noAddress = apperr.FieldError{Field: "public_ipv4", Code: "required", Message: "Give at least one public address."}

func parseName(name string, fields []apperr.FieldError) (string, []apperr.FieldError) {
	name = strings.TrimSpace(name)
	n := utf8.RuneCountInString(name)
	if n < 1 || n > 63 || !utf8.ValidString(name) || strings.IndexFunc(name, unicode.IsControl) >= 0 {
		fields = append(fields, apperr.FieldError{Field: "name", Code: "invalid_name", Message: "Use 1 to 63 characters."})
	}
	return name, fields
}

// parseAddress accepts a unicast address of the wanted family, or nothing.
func parseAddress(field string, value *string, v4 bool, fields []apperr.FieldError) (netip.Addr, []apperr.FieldError) {
	if value == nil || *value == "" {
		return netip.Addr{}, fields
	}
	addr, err := netip.ParseAddr(*value)
	ok := err == nil && addr.Zone() == "" && addr.Is4() == v4 && !addr.Is4In6() &&
		!addr.IsUnspecified() && !addr.IsMulticast() && addr != netip.AddrFrom4([4]byte{255, 255, 255, 255})
	if !ok {
		family := "IPv6"
		if v4 {
			family = "IPv4"
		}
		return netip.Addr{}, append(fields, apperr.FieldError{Field: field, Code: "invalid_address", Message: "Enter a " + family + " address."})
	}
	return addr, fields
}

// outdated reports whether an agent is older than the Control Plane. Versions
// that are not semantic versions are compared for equality.
func outdated(agent, server string) bool {
	if agent == "" {
		return false
	}
	a := "v" + strings.TrimPrefix(agent, "v")
	b := "v" + strings.TrimPrefix(server, "v")
	if !semver.IsValid(a) || !semver.IsValid(b) {
		return agent != server
	}
	return semver.Compare(a, b) < 0
}
