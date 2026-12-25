package servertest

import (
	"cmp"
	"context"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/coxess/forgecloud/internal/server/applications"
	"github.com/coxess/forgecloud/internal/server/audit"
	"github.com/coxess/forgecloud/internal/server/authz"
	"github.com/coxess/forgecloud/internal/server/domains"
	"github.com/coxess/forgecloud/internal/server/projects"
)

// Apps is an in-memory store of projects, applications and domains. Server
// facts come from a Servers store.
type Apps struct {
	mu       sync.Mutex
	audit    *AuditLog
	servers  *Servers
	projects map[uuid.UUID]projects.Project
	members  map[[2]uuid.UUID]authz.ProjectRole // project, user
	grants   map[[2]uuid.UUID]bool              // project, server
	creds    map[uuid.UUID]projects.Credential
	apps     map[uuid.UUID]applications.Application
	env      map[uuid.UUID]map[string]applications.EnvVar
	domains  map[uuid.UUID]domains.Domain
	busy     map[uuid.UUID]bool
}

var (
	_ projects.Store     = (*Apps)(nil)
	_ applications.Store = (*Apps)(nil)
	_ domains.Store      = (*Apps)(nil)
)

// NewApps returns an empty store writing audit events to log.
func NewApps(log *AuditLog, servers *Servers) *Apps {
	return &Apps{
		audit: log, servers: servers,
		projects: map[uuid.UUID]projects.Project{}, members: map[[2]uuid.UUID]authz.ProjectRole{},
		grants: map[[2]uuid.UUID]bool{}, creds: map[uuid.UUID]projects.Credential{},
		apps: map[uuid.UUID]applications.Application{}, env: map[uuid.UUID]map[string]applications.EnvVar{},
		domains: map[uuid.UUID]domains.Domain{}, busy: map[uuid.UUID]bool{},
	}
}

// SetRole makes a user a member of a project.
func (s *Apps) SetRole(projectID, userID uuid.UUID, role authz.ProjectRole) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.members[[2]uuid.UUID{projectID, userID}] = role
}

// SetDeploying marks an application as being deployed.
func (s *Apps) SetDeploying(applicationID uuid.UUID, busy bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.busy[applicationID] = busy
}

func (s *Apps) record(event audit.Event) {
	_ = s.audit.Insert(context.Background(), event)
}

func (s *Apps) server(id uuid.UUID) (*serverRecord, bool) {
	s.servers.mu.Lock()
	defer s.servers.mu.Unlock()
	r, ok := s.servers.all[id]
	if !ok || r.deleted {
		return nil, false
	}
	c := *r
	return &c, true
}

// ListProjects implements projects.Store.
func (s *Apps) ListProjects(_ context.Context, f projects.ListFilter) ([]projects.Project, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var list []projects.Project
	for _, p := range s.projects {
		p.Role = s.members[[2]uuid.UUID{p.ID, f.UserID}]
		if (f.All || p.Role != authz.NotMember) && (f.Before == uuid.Nil || p.ID.String() < f.Before.String()) {
			list = append(list, p)
		}
	}
	slices.SortFunc(list, func(a, b projects.Project) int { return strings.Compare(b.ID.String(), a.ID.String()) })
	return list[:min(len(list), f.Limit)], nil
}

// GetProject implements projects.Store.
func (s *Apps) GetProject(_ context.Context, id, userID uuid.UUID) (projects.Project, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	p, ok := s.projects[id]
	if !ok {
		return p, projects.ErrNotFound
	}
	p.Role = s.members[[2]uuid.UUID{id, userID}]
	return p, nil
}

// CreateProject implements projects.Store.
func (s *Apps) CreateProject(_ context.Context, p projects.Project, event audit.Event) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, other := range s.projects {
		if other.Slug == p.Slug {
			return projects.ErrNameTaken
		}
	}
	s.projects[p.ID] = p
	s.members[[2]uuid.UUID{p.ID, p.CreatedBy}] = authz.Owner
	s.record(event)
	return nil
}

// ListProjectServers implements projects.Store.
func (s *Apps) ListProjectServers(_ context.Context, projectID uuid.UUID) ([]projects.ProjectServer, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var list []projects.ProjectServer
	for key := range s.grants {
		if r, ok := s.server(key[1]); ok && key[0] == projectID {
			list = append(list, projects.ProjectServer{ID: r.ID, Name: r.Name, Status: string(r.Status), PublicIPv4: r.PublicIPv4, PublicIPv6: r.PublicIPv6})
		}
	}
	slices.SortFunc(list, func(a, b projects.ProjectServer) int { return strings.Compare(a.Name, b.Name) })
	return list, nil
}

// GrantServer implements projects.Store.
func (s *Apps) GrantServer(_ context.Context, projectID, serverID, _ uuid.UUID, event audit.Event) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.server(serverID); !ok {
		return projects.ErrNotFound
	}
	s.grants[[2]uuid.UUID{projectID, serverID}] = true
	s.record(event)
	return nil
}

// WithdrawServer implements projects.Store.
func (s *Apps) WithdrawServer(_ context.Context, projectID, serverID uuid.UUID, _ time.Time, event audit.Event) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	key := [2]uuid.UUID{projectID, serverID}
	if !s.grants[key] {
		return projects.ErrNotFound
	}
	for _, a := range s.apps {
		if a.ProjectID == projectID && a.ServerID == serverID {
			return projects.ErrInUse
		}
	}
	delete(s.grants, key)
	s.record(event)
	return nil
}

// ListCredentials implements projects.Store.
func (s *Apps) ListCredentials(_ context.Context, projectID uuid.UUID) ([]projects.Credential, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var list []projects.Credential
	for _, c := range s.creds {
		if c.ProjectID == projectID {
			c.TokenEnc = nil
			list = append(list, c)
		}
	}
	slices.SortFunc(list, func(a, b projects.Credential) int { return strings.Compare(a.Name, b.Name) })
	return list, nil
}

// CreateCredential implements projects.Store.
func (s *Apps) CreateCredential(_ context.Context, c projects.Credential, event audit.Event) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, other := range s.creds {
		if other.ProjectID == c.ProjectID && other.Name == c.Name {
			return projects.ErrNameTaken
		}
	}
	s.creds[c.ID] = c
	s.record(event)
	return nil
}

// DeleteCredential implements projects.Store.
func (s *Apps) DeleteCredential(_ context.Context, projectID, id uuid.UUID, event audit.Event) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if c, ok := s.creds[id]; !ok || c.ProjectID != projectID {
		return projects.ErrNotFound
	}
	for _, a := range s.apps {
		if a.GitCredentialID == id {
			return projects.ErrInUse
		}
	}
	delete(s.creds, id)
	s.record(event)
	return nil
}

func (s *Apps) read(a applications.Application) applications.Application {
	if r, ok := s.server(a.ServerID); ok {
		a.ServerStatus = string(r.Status)
	}
	return a
}

// ListApplications implements applications.Store.
func (s *Apps) ListApplications(_ context.Context, projectID, before uuid.UUID, limit int) ([]applications.Application, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var list []applications.Application
	for _, a := range s.apps {
		if a.ProjectID == projectID && (before == uuid.Nil || a.ID.String() < before.String()) {
			list = append(list, s.read(a))
		}
	}
	slices.SortFunc(list, func(a, b applications.Application) int { return strings.Compare(b.ID.String(), a.ID.String()) })
	return list[:min(len(list), limit)], nil
}

// GetApplication implements applications.Store.
func (s *Apps) GetApplication(_ context.Context, id uuid.UUID) (applications.Application, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	a, ok := s.apps[id]
	if !ok {
		return a, applications.ErrNotFound
	}
	return s.read(a), nil
}

func (s *Apps) checkCredential(a applications.Application, host string) error {
	if c, ok := s.creds[a.GitCredentialID]; a.GitCredentialID != uuid.Nil && (!ok || c.ProjectID != a.ProjectID || c.Host != host) {
		return applications.ErrCredential
	}
	return nil
}

// CreateApplication implements applications.Store.
func (s *Apps) CreateApplication(_ context.Context, a applications.Application, host string, event audit.Event) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.grants[[2]uuid.UUID{a.ProjectID, a.ServerID}] {
		return applications.ErrNotGranted
	}
	if err := s.checkCredential(a, host); err != nil {
		return err
	}
	for _, other := range s.apps {
		if other.ProjectID == a.ProjectID && other.Slug == a.Slug {
			return applications.ErrNameTaken
		}
	}
	a.ObservedStatus, a.ConfigVersion = "not_deployed", 1
	s.apps[a.ID] = a
	s.record(event)
	return nil
}

// UpdateApplication implements applications.Store.
func (s *Apps) UpdateApplication(_ context.Context, id uuid.UUID, _ time.Time, change func(*applications.Application) (string, audit.Event, error)) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	a, ok := s.apps[id]
	if !ok {
		return applications.ErrNotFound
	}
	host, event, err := change(&a)
	if err != nil {
		return err
	}
	if err := s.checkCredential(a, host); err != nil {
		return err
	}
	s.apps[id] = a
	s.record(event)
	return nil
}

// DeleteApplication implements applications.Store.
func (s *Apps) DeleteApplication(_ context.Context, id uuid.UUID, _ time.Time, event audit.Event) ([]uuid.UUID, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.apps[id]; !ok {
		return nil, false, applications.ErrNotFound
	}
	if s.busy[id] {
		return nil, false, applications.ErrBusy
	}
	hadDomains := false
	for key, d := range s.domains {
		if d.ApplicationID == id {
			delete(s.domains, key)
			hadDomains = true
		}
	}
	delete(s.apps, id)
	delete(s.env, id)
	s.record(event)
	return nil, hadDomains, nil
}

func (s *Apps) variables(id uuid.UUID) []applications.EnvVar {
	var list []applications.EnvVar
	for _, v := range s.env[id] {
		list = append(list, v)
	}
	slices.SortFunc(list, func(a, b applications.EnvVar) int { return cmp.Compare(a.Key, b.Key) })
	return list
}

// ListEnvVars implements applications.Store.
func (s *Apps) ListEnvVars(_ context.Context, id uuid.UUID) ([]applications.EnvVar, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.variables(id), nil
}

// ChangeEnvVars implements applications.Store.
func (s *Apps) ChangeEnvVars(_ context.Context, id, _ uuid.UUID, _ time.Time, plan func([]applications.EnvVar) ([]applications.EnvVar, []string, audit.Event, error)) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	a, ok := s.apps[id]
	if !ok {
		return applications.ErrNotFound
	}
	set, unset, event, err := plan(s.variables(id))
	if err != nil {
		return err
	}
	if s.env[id] == nil {
		s.env[id] = map[string]applications.EnvVar{}
	}
	for _, key := range unset {
		delete(s.env[id], key)
	}
	for _, v := range set {
		s.env[id][v.Key] = v
	}
	if len(set)+len(unset) > 0 {
		a.ConfigVersion++
		s.apps[id] = a
	}
	s.record(event)
	return nil
}

// GitCredential implements applications.Store.
func (s *Apps) GitCredential(_ context.Context, projectID, id uuid.UUID) (applications.SealedCredential, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c, ok := s.creds[id]
	if !ok || c.ProjectID != projectID {
		return applications.SealedCredential{}, applications.ErrNotFound
	}
	return applications.SealedCredential{Host: c.Host, Username: c.Username, TokenEnc: c.TokenEnc}, nil
}

func (s *Apps) target(applicationID uuid.UUID) (domains.Target, bool) {
	a, ok := s.apps[applicationID]
	if !ok {
		return domains.Target{}, false
	}
	t := domains.Target{ProjectID: a.ProjectID, ServerID: a.ServerID}
	if r, ok := s.server(a.ServerID); ok {
		t.PublicIPv4, t.PublicIPv6 = r.PublicIPv4, r.PublicIPv6
	}
	return t, true
}

// DomainTarget implements domains.Store.
func (s *Apps) DomainTarget(_ context.Context, applicationID uuid.UUID) (domains.Target, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	t, ok := s.target(applicationID)
	if !ok {
		return t, domains.ErrNotFound
	}
	return t, nil
}

func (s *Apps) matching(keep func(domains.Domain) bool) []domains.Domain {
	var list []domains.Domain
	for _, d := range s.domains {
		d.Target, _ = s.target(d.ApplicationID)
		if keep(d) {
			list = append(list, d)
		}
	}
	slices.SortFunc(list, func(a, b domains.Domain) int { return strings.Compare(a.Hostname, b.Hostname) })
	return list
}

// ListDomains implements domains.Store.
func (s *Apps) ListDomains(_ context.Context, applicationID uuid.UUID) ([]domains.Domain, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.matching(func(d domains.Domain) bool { return d.ApplicationID == applicationID }), nil
}

// ServerDomains implements domains.Store.
func (s *Apps) ServerDomains(_ context.Context, serverID uuid.UUID) ([]domains.Domain, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.matching(func(d domains.Domain) bool { return d.ServerID == serverID }), nil
}

// PendingDomains implements domains.Store.
func (s *Apps) PendingDomains(_ context.Context, limit int) ([]domains.Domain, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	list := s.matching(func(d domains.Domain) bool { return d.Status == domains.PendingDNS })
	return list[:min(len(list), limit)], nil
}

// GetDomain implements domains.Store.
func (s *Apps) GetDomain(_ context.Context, id uuid.UUID) (domains.Domain, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	d, ok := s.domains[id]
	if !ok {
		return d, domains.ErrNotFound
	}
	d.Target, _ = s.target(d.ApplicationID)
	return d, nil
}

// CreateDomain implements domains.Store.
func (s *Apps) CreateDomain(_ context.Context, d domains.Domain, event audit.Event) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, other := range s.domains {
		if other.Hostname == d.Hostname {
			return domains.ErrNameTaken
		}
	}
	s.domains[d.ID] = d
	s.record(event)
	return nil
}

// UpdateDomain implements domains.Store.
func (s *Apps) UpdateDomain(_ context.Context, id uuid.UUID, apply func(*domains.Domain)) (domains.Domain, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	d, ok := s.domains[id]
	if !ok {
		return d, domains.ErrNotFound
	}
	d.Target, _ = s.target(d.ApplicationID)
	apply(&d)
	s.domains[id] = d
	return d, nil
}

// DeleteDomain implements domains.Store.
func (s *Apps) DeleteDomain(_ context.Context, id uuid.UUID, event audit.Event) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.domains[id]; !ok {
		return domains.ErrNotFound
	}
	delete(s.domains, id)
	s.record(event)
	return nil
}
