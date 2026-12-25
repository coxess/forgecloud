package domains

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"golang.org/x/net/idna"

	"github.com/coxess/forgecloud/internal/server/apperr"
	"github.com/coxess/forgecloud/internal/server/audit"
	"github.com/coxess/forgecloud/internal/server/authz"
	"github.com/coxess/forgecloud/internal/server/projects"
)

const (
	// certificateWait is how long a certificate may take before it is an error.
	certificateWait = 15 * time.Minute
	minRecheck      = time.Minute
	maxRecheck      = time.Hour
	lookupTimeout   = 5 * time.Second
	maxPending      = 10000
	maxDetail       = 1000
)

// Resolver looks up addresses. *net.Resolver implements it.
type Resolver interface {
	LookupNetIP(ctx context.Context, network, host string) ([]netip.Addr, error)
}

// Access decides what a user may do in a project.
type Access interface {
	Authorize(ctx context.Context, p authz.Principal, action authz.Action, projectID uuid.UUID) (projects.Project, error)
}

// Config holds the installation facts the module needs.
type Config struct {
	// Reserved is the host name of the Control Plane.
	Reserved string
	// RoutesChanged, if set, is called after the routes of a server changed.
	RoutesChanged func(serverID uuid.UUID)
}

// Service implements the domain API, the DNS checks and the route snapshot.
type Service struct {
	store    Store
	access   Access
	resolver Resolver
	audit    *audit.Recorder
	now      func() time.Time
	config   Config
}

// NewService returns a Service.
func NewService(store Store, access Access, resolver Resolver, recorder *audit.Recorder, now func() time.Time, config Config) *Service {
	return &Service{store: store, access: access, resolver: resolver, audit: recorder, now: now, config: config}
}

var errDomainNotFound = apperr.New(apperr.NotFound, "Domain not found.")

func (s *Service) authorize(ctx context.Context, p authz.Principal, action authz.Action, projectID uuid.UUID, hidden error) error {
	_, err := s.access.Authorize(ctx, p, action, projectID)
	if apperr.Is(err, apperr.NotFound) {
		return hidden
	}
	return err
}

func (s *Service) application(ctx context.Context, p authz.Principal, action authz.Action, id uuid.UUID) (Target, error) {
	hidden := apperr.New(apperr.NotFound, "Application not found.")
	target, err := s.store.DomainTarget(ctx, id)
	if errors.Is(err, ErrNotFound) {
		return Target{}, hidden
	}
	if err != nil {
		return Target{}, fmt.Errorf("read application: %w", err)
	}
	return target, s.authorize(ctx, p, action, target.ProjectID, hidden)
}

func (s *Service) domain(ctx context.Context, p authz.Principal, action authz.Action, id uuid.UUID) (Domain, error) {
	d, err := s.store.GetDomain(ctx, id)
	if err != nil {
		return Domain{}, storeError("read domain", err)
	}
	return d, s.authorize(ctx, p, action, d.ProjectID, errDomainNotFound)
}

// List returns the domains of an application.
func (s *Service) List(ctx context.Context, p authz.Principal, applicationID uuid.UUID) ([]Domain, error) {
	if _, err := s.application(ctx, p, authz.ProjectRead, applicationID); err != nil {
		return nil, err
	}
	list, err := s.store.ListDomains(ctx, applicationID)
	if err != nil {
		return nil, fmt.Errorf("list domains: %w", err)
	}
	return list, nil
}

// Create adds a host name. It stays pending until its records are right.
func (s *Service) Create(ctx context.Context, p authz.Principal, applicationID uuid.UUID, hostname string) (Domain, error) {
	target, err := s.application(ctx, p, authz.ResourceWrite, applicationID)
	if err != nil {
		return Domain{}, err
	}
	name, ok := normalise(hostname)
	if !ok {
		return Domain{}, apperr.InvalidField("hostname", "invalid_hostname", "Enter a host name such as app.example.com, without wildcards.")
	}
	if reserved, _ := normalise(s.config.Reserved); name == reserved {
		return Domain{}, apperr.InvalidField("hostname", "reserved", "This host name belongs to ForgeCloud.")
	}
	d := Domain{ID: uuid.Must(uuid.NewV7()), ApplicationID: applicationID, Hostname: name, Status: PendingDNS, CreatedAt: s.now(), Target: target}
	event := s.event(ctx, p, "domain.create", d).With("hostname", name)
	if err := s.store.CreateDomain(ctx, d, event); err != nil {
		return Domain{}, storeError("create domain", err)
	}
	s.audit.Committed(ctx, event)
	return d, nil
}

// normalise returns the lower-case ASCII form of a host name.
func normalise(hostname string) (string, bool) {
	name, err := idna.Lookup.ToASCII(strings.TrimSuffix(strings.TrimSpace(hostname), "."))
	if err != nil {
		return "", false
	}
	name = strings.ToLower(name)
	return name, projects.IsDNSName(name)
}

// Delete removes a domain and its route.
func (s *Service) Delete(ctx context.Context, p authz.Principal, id uuid.UUID) error {
	d, err := s.domain(ctx, p, authz.ResourceWrite, id)
	if err != nil {
		return err
	}
	event := s.event(ctx, p, "domain.delete", d).With("hostname", d.Hostname)
	if err := s.store.DeleteDomain(ctx, id, event); err != nil {
		return storeError("delete domain", err)
	}
	s.audit.Committed(ctx, event)
	if d.Status != PendingDNS {
		s.routesChanged(d.ServerID)
	}
	return nil
}

// Check looks at the DNS records now.
func (s *Service) Check(ctx context.Context, p authz.Principal, id uuid.UUID) (Domain, error) {
	d, err := s.domain(ctx, p, authz.ResourceWrite, id)
	if err != nil {
		return Domain{}, err
	}
	return s.check(ctx, d)
}

// CheckPending rechecks the domains waiting for DNS that are due. The interval
// grows with the age of the domain, from a minute to an hour.
func (s *Service) CheckPending(ctx context.Context) error {
	pending, err := s.store.PendingDomains(ctx, maxPending)
	if err != nil {
		return fmt.Errorf("list pending domains: %w", err)
	}
	var failed []error
	for _, d := range pending {
		if d.CheckedAt != nil && s.now().Sub(*d.CheckedAt) < min(max(d.CheckedAt.Sub(d.CreatedAt), minRecheck), maxRecheck) {
			continue
		}
		if _, err := s.check(ctx, d); err != nil && !apperr.Is(err, apperr.NotFound) {
			failed = append(failed, err)
		}
		if ctx.Err() != nil {
			break
		}
	}
	return errors.Join(failed...)
}

// check resolves outside of any transaction and then applies the result to the
// current state. Active domains are judged by the agent's certificate check.
func (s *Service) check(ctx context.Context, d Domain) (Domain, error) {
	problem := s.dnsProblem(ctx, d)
	if err := ctx.Err(); err != nil {
		return Domain{}, err
	}
	entered := false
	updated, err := s.store.UpdateDomain(ctx, d.ID, func(d *Domain) {
		entered = false
		now := s.now()
		switch {
		case d.Status == Active:
		case problem != "":
			d.LastError = &problem
			if d.Status != Provisioning {
				d.CheckedAt = &now
			}
		case d.Status == Provisioning:
			d.LastError = nil
		default:
			entered = d.Status == PendingDNS
			d.Status, d.LastError, d.CheckedAt = Provisioning, nil, &now
		}
	})
	if err != nil {
		return Domain{}, storeError("save domain check", err)
	}
	if entered {
		s.routesChanged(updated.ServerID)
	}
	return updated, nil
}

// dnsProblem says why the records do not point to the server, or "".
func (s *Service) dnsProblem(ctx context.Context, d Domain) string {
	ctx, cancel := context.WithTimeout(ctx, lookupTimeout)
	defer cancel()
	addresses, err := s.resolver.LookupNetIP(ctx, "ip", d.Hostname)
	var dns *net.DNSError
	switch {
	case errors.As(err, &dns) && dns.IsNotFound, err == nil && len(addresses) == 0:
		return "No A or AAAA records were found."
	case err != nil:
		return "The DNS lookup failed. It will be tried again."
	}
	var unexpected []string
	for _, a := range addresses {
		if a = a.Unmap(); a != d.PublicIPv4 && a != d.PublicIPv6 {
			unexpected = append(unexpected, a.String())
		}
	}
	if len(unexpected) == 0 {
		return ""
	}
	slices.Sort(unexpected)
	return "These addresses do not belong to the server: " + strings.Join(slices.Compact(unexpected), ", ") + "."
}

// Routes is the route snapshot of a server: every domain whose DNS was right.
func (s *Service) Routes(ctx context.Context, serverID uuid.UUID) ([]Route, error) {
	list, err := s.store.ServerDomains(ctx, serverID)
	if err != nil {
		return nil, fmt.Errorf("list routes: %w", err)
	}
	routes := []Route{}
	for _, d := range list {
		if d.Status != PendingDNS {
			routes = append(routes, Route{Hostname: d.Hostname, ApplicationID: d.ApplicationID})
		}
	}
	return routes, nil
}

// ReportCertificate records what the agent of a server saw when it connected to
// a host name. ok means a trusted, unexpired certificate was served.
func (s *Service) ReportCertificate(ctx context.Context, serverID uuid.UUID, hostname string, ok bool, detail string) error {
	list, err := s.store.ServerDomains(ctx, serverID)
	if err != nil {
		return fmt.Errorf("list domains: %w", err)
	}
	i := slices.IndexFunc(list, func(d Domain) bool { return d.Hostname == hostname })
	if i < 0 {
		return nil // Removed since the agent looked.
	}
	message := "No valid certificate is served."
	if detail != "" {
		message = strings.ToValidUTF8(detail[:min(len(detail), maxDetail)], "")
	}
	_, err = s.store.UpdateDomain(ctx, list[i].ID, func(d *Domain) {
		now := s.now()
		switch {
		case d.Status == PendingDNS:
		case ok:
			d.Status, d.LastError, d.CheckedAt = Active, nil, &now
		case d.Status == Active, d.Status == Provisioning && d.CheckedAt != nil && now.Sub(*d.CheckedAt) >= certificateWait:
			d.Status, d.LastError, d.CheckedAt = Error, &message, &now
		}
	})
	if errors.Is(err, ErrNotFound) {
		return nil
	}
	return err
}

func (s *Service) routesChanged(serverID uuid.UUID) {
	if s.config.RoutesChanged != nil {
		s.config.RoutesChanged(serverID)
	}
}

func (s *Service) event(ctx context.Context, p authz.Principal, action string, d Domain) audit.Event {
	e := audit.New(ctx, s.now(), action, "domain").ByUser(p.UserID).On(d.ID)
	e.ProjectID = uuid.NullUUID{UUID: d.ProjectID, Valid: true}
	return e
}

func storeError(operation string, err error) error {
	switch {
	case errors.Is(err, ErrNotFound):
		return errDomainNotFound
	case errors.Is(err, ErrNameTaken):
		return apperr.New(apperr.AlreadyExists, "This host name is already in use.")
	default:
		return fmt.Errorf("%s: %w", operation, err)
	}
}
