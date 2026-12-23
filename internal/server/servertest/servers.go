package servertest

import (
	"bytes"
	"context"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/coxess/forgecloud/internal/server/audit"
	"github.com/coxess/forgecloud/internal/server/servers"
)

type serverRecord struct {
	servers.Server
	host    servers.HostInfo
	deleted bool
}

type enrollmentToken struct {
	servers.EnrollmentToken
	used bool
}

type certificate struct {
	servers.Certificate
	revoked bool
}

// Servers is an in-memory servers.Store.
type Servers struct {
	mu     sync.Mutex
	audit  *AuditLog
	all    map[uuid.UUID]*serverRecord
	tokens []*enrollmentToken
	certs  map[string]*certificate
	grants map[uuid.UUID]map[uuid.UUID]bool
	apps   map[uuid.UUID]int
	err    error
}

var _ servers.Store = (*Servers)(nil)

// NewServers returns an empty store writing audit events to log.
func NewServers(log *AuditLog) *Servers {
	return &Servers{
		audit:  log,
		all:    map[uuid.UUID]*serverRecord{},
		certs:  map[string]*certificate{},
		grants: map[uuid.UUID]map[uuid.UUID]bool{},
		apps:   map[uuid.UUID]int{},
	}
}

// Fail makes every later call fail, like a lost database connection. Nil
// restores the store.
func (s *Servers) Fail(err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.err = err
}

// Grant lets a project of the user deploy to the server.
func (s *Servers) Grant(serverID, userID uuid.UUID) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.grants[serverID] == nil {
		s.grants[serverID] = map[uuid.UUID]bool{}
	}
	s.grants[serverID][userID] = true
}

// SetApplications sets how many applications a server holds.
func (s *Servers) SetApplications(serverID uuid.UUID, n int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.apps[serverID] = n
}

// HostInfo returns what was recorded about a server.
func (s *Servers) HostInfo(id uuid.UUID) servers.HostInfo {
	s.mu.Lock()
	defer s.mu.Unlock()
	if r, ok := s.all[id]; ok {
		return r.host
	}
	return servers.HostInfo{}
}

// Snapshot returns a server, including a deleted one.
func (s *Servers) Snapshot(id uuid.UUID) (servers.Server, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.all[id]
	if !ok {
		return servers.Server{}, false
	}
	return r.Server, true
}

// SetSeen overrides the time a server was last heard from.
func (s *Servers) SetSeen(id uuid.UUID, at time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if r, ok := s.all[id]; ok {
		r.LastSeenAt = &at
	}
}

func (s *Servers) live(id uuid.UUID) (*serverRecord, error) {
	if s.err != nil {
		return nil, s.err
	}
	r, ok := s.all[id]
	if !ok || r.deleted {
		return nil, servers.ErrNotFound
	}
	return r, nil
}

func (s *Servers) visible(member uuid.UUID) []*serverRecord {
	var out []*serverRecord
	for id, r := range s.all {
		if !r.deleted && (member == uuid.Nil || s.grants[id][member]) {
			out = append(out, r)
		}
	}
	slices.SortFunc(out, func(a, b *serverRecord) int { return bytes.Compare(b.ID[:], a.ID[:]) })
	return out
}

// List implements servers.Store.
func (s *Servers) List(_ context.Context, f servers.ListFilter) ([]servers.Server, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []servers.Server
	for _, r := range s.visible(f.Member) {
		if f.Before != uuid.Nil && bytes.Compare(r.ID[:], f.Before[:]) >= 0 {
			continue
		}
		if len(out) < f.Limit {
			out = append(out, r.Server)
		}
	}
	return out, s.err
}

// Get implements servers.Store.
func (s *Servers) Get(_ context.Context, id uuid.UUID) (servers.Server, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, err := s.live(id)
	if err != nil {
		return servers.Server{}, err
	}
	return r.Server, nil
}

// Granted implements servers.Store.
func (s *Servers) Granted(_ context.Context, serverID, userID uuid.UUID) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.grants[serverID][userID], s.err
}

// CountByStatus implements servers.Store.
func (s *Servers) CountByStatus(_ context.Context, member uuid.UUID) (map[servers.Status]int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	counts := map[servers.Status]int{}
	for _, r := range s.visible(member) {
		counts[r.Status]++
	}
	return counts, s.err
}

func (s *Servers) nameTaken(name string, except uuid.UUID) bool {
	for id, r := range s.all {
		if id != except && !r.deleted && strings.EqualFold(r.Name, name) {
			return true
		}
	}
	return false
}

// Create implements servers.Store.
func (s *Servers) Create(_ context.Context, server servers.Server, token servers.EnrollmentToken, event audit.Event) (servers.Server, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.err != nil {
		return servers.Server{}, s.err
	}
	if s.nameTaken(server.Name, server.ID) {
		return servers.Server{}, servers.ErrNameTaken
	}
	if err := s.audit.add(event); err != nil {
		return servers.Server{}, err
	}
	s.all[server.ID] = &serverRecord{Server: server}
	s.tokens = append(s.tokens, &enrollmentToken{EnrollmentToken: token})
	return server, nil
}

// Update implements servers.Store.
func (s *Servers) Update(_ context.Context, id uuid.UUID, apply func(*servers.Server) (audit.Event, error)) (servers.Server, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, err := s.live(id)
	if err != nil {
		return servers.Server{}, err
	}
	updated := r.Server
	event, err := apply(&updated)
	if err != nil {
		return servers.Server{}, err
	}
	if s.nameTaken(updated.Name, id) {
		return servers.Server{}, servers.ErrNameTaken
	}
	if err := s.audit.add(event); err != nil {
		return servers.Server{}, err
	}
	r.Server = updated
	return updated, nil
}

func (s *Servers) dropIdentity(id uuid.UUID) {
	for _, c := range s.certs {
		if c.ServerID == id {
			c.revoked = true
		}
	}
	s.dropUnusedTokens(id)
}

func (s *Servers) dropUnusedTokens(id uuid.UUID) {
	s.tokens = slices.DeleteFunc(s.tokens, func(t *enrollmentToken) bool { return t.ServerID == id && !t.used })
}

// Delete implements servers.Store.
func (s *Servers) Delete(_ context.Context, id uuid.UUID, _ time.Time, event audit.Event) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, err := s.live(id)
	if err != nil {
		return err
	}
	if s.apps[id] > 0 {
		return servers.ErrInUse
	}
	if err := s.audit.add(event); err != nil {
		return err
	}
	r.deleted, r.Status = true, servers.Revoked
	s.dropIdentity(id)
	delete(s.grants, id)
	return nil
}

// Revoke implements servers.Store.
func (s *Servers) Revoke(_ context.Context, id uuid.UUID, _ time.Time, event audit.Event) (servers.Server, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, err := s.live(id)
	if err != nil {
		return servers.Server{}, err
	}
	if err := s.audit.add(event); err != nil {
		return servers.Server{}, err
	}
	r.Status = servers.Revoked
	s.dropIdentity(id)
	return r.Server, nil
}

// ReplaceEnrollmentToken implements servers.Store.
func (s *Servers) ReplaceEnrollmentToken(_ context.Context, token servers.EnrollmentToken, event audit.Event) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, err := s.live(token.ServerID); err != nil {
		return err
	}
	if err := s.audit.add(event); err != nil {
		return err
	}
	s.dropUnusedTokens(token.ServerID)
	s.tokens = append(s.tokens, &enrollmentToken{EnrollmentToken: token})
	return nil
}

func (s *Servers) usableToken(hash []byte, now time.Time) *enrollmentToken {
	for _, t := range s.tokens {
		if bytes.Equal(t.Hash, hash) && !t.used && t.ExpiresAt.After(now) {
			return t
		}
	}
	return nil
}

// FindEnrollmentToken implements servers.Store.
func (s *Servers) FindEnrollmentToken(_ context.Context, hash []byte, now time.Time) (uuid.UUID, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.err != nil {
		return uuid.Nil, s.err
	}
	t := s.usableToken(hash, now)
	if t == nil {
		return uuid.Nil, servers.ErrInvalidToken
	}
	if r, ok := s.all[t.ServerID]; !ok || r.deleted {
		return uuid.Nil, servers.ErrInvalidToken
	}
	return t.ServerID, nil
}

// Enroll implements servers.Store.
func (s *Servers) Enroll(_ context.Context, e servers.Enrollment, event audit.Event) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, err := s.live(e.Certificate.ServerID)
	if err != nil {
		if s.err != nil {
			return s.err
		}
		return servers.ErrInvalidToken
	}
	t := s.usableToken(e.TokenHash, e.Now)
	if t == nil || t.ServerID != r.ID {
		return servers.ErrInvalidToken
	}
	if err := s.audit.add(event); err != nil {
		return err
	}
	t.used = true
	for _, c := range s.certs {
		if c.ServerID == r.ID {
			c.revoked = true
		}
	}
	s.certs[e.Certificate.Serial] = &certificate{Certificate: e.Certificate}
	r.Status, r.AgentVersion, r.host = servers.Pending, e.Agent.Version, e.Agent.Host
	return nil
}

// CertificateStatus implements servers.Store.
func (s *Servers) CertificateStatus(_ context.Context, serial string) (servers.CertificateStatus, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.err != nil {
		return servers.CertificateStatus{}, s.err
	}
	c, ok := s.certs[serial]
	if !ok {
		return servers.CertificateStatus{}, servers.ErrNotFound
	}
	r := s.all[c.ServerID]
	return servers.CertificateStatus{ServerID: c.ServerID, Revoked: c.revoked, ServerStatus: r.Status, ServerDeleted: r.deleted}, nil
}

// AddCertificate implements servers.Store.
func (s *Servers) AddCertificate(_ context.Context, cert servers.Certificate, event audit.Event) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, err := s.live(cert.ServerID)
	if s.err != nil {
		return s.err
	}
	if err != nil || r.Status == servers.Revoked {
		return servers.ErrRevoked
	}
	if err := s.audit.add(event); err != nil {
		return err
	}
	s.certs[cert.Serial] = &certificate{Certificate: cert}
	return nil
}

func (s *Servers) alive(id uuid.UUID) (*serverRecord, error) {
	r, err := s.live(id)
	if s.err != nil {
		return nil, s.err
	}
	if err != nil || r.Status == servers.Revoked {
		return nil, servers.ErrRevoked
	}
	return r, nil
}

// Connected implements servers.Store.
func (s *Servers) Connected(_ context.Context, id uuid.UUID, agent servers.AgentInfo, generation int64, now time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, err := s.alive(id)
	if err != nil {
		return err
	}
	r.Status, r.AgentVersion, r.host = servers.Online, agent.Version, agent.Host
	r.LastSeenAt, r.RoutesAppliedGeneration = &now, generation
	return nil
}

// Heartbeat implements servers.Store.
func (s *Servers) Heartbeat(_ context.Context, id uuid.UUID, now time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, err := s.alive(id)
	if err != nil {
		return err
	}
	r.Status, r.LastSeenAt = servers.Online, &now
	return nil
}

// RoutesApplied implements servers.Store.
func (s *Servers) RoutesApplied(_ context.Context, id uuid.UUID, generation int64, problem string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if r, ok := s.all[id]; ok && s.err == nil {
		r.RoutesAppliedGeneration, r.RoutesError = generation, problem
	}
	return s.err
}

// MarkSilentOffline implements servers.Store.
func (s *Servers) MarkSilentOffline(_ context.Context, cutoff time.Time) ([]uuid.UUID, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.err != nil {
		return nil, s.err
	}
	var ids []uuid.UUID
	for id, r := range s.all {
		if !r.deleted && r.Status == servers.Online && (r.LastSeenAt == nil || r.LastSeenAt.Before(cutoff)) {
			r.Status = servers.Offline
			ids = append(ids, id)
		}
	}
	return ids, nil
}

// Expiring implements servers.Store.
func (s *Servers) Expiring(_ context.Context, before time.Time) ([]servers.Expiring, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	newest := map[uuid.UUID]time.Time{}
	for _, c := range s.certs {
		r := s.all[c.ServerID]
		if !c.revoked && !r.deleted && r.Status != servers.Revoked && c.NotAfter.After(newest[c.ServerID]) {
			newest[c.ServerID] = c.NotAfter
		}
	}
	var out []servers.Expiring
	for id, notAfter := range newest {
		if notAfter.Before(before) {
			out = append(out, servers.Expiring{ServerID: id, NotAfter: notAfter})
		}
	}
	return out, s.err
}

// HasLiveCertificates implements servers.Store.
func (s *Servers) HasLiveCertificates(_ context.Context, now time.Time) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, c := range s.certs {
		if !c.revoked && c.NotAfter.After(now) {
			return true, s.err
		}
	}
	return false, s.err
}

// PurgeEnrollmentTokens implements servers.Store.
func (s *Servers) PurgeEnrollmentTokens(_ context.Context, before time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.tokens = slices.DeleteFunc(s.tokens, func(t *enrollmentToken) bool { return t.ExpiresAt.Before(before) })
	return s.err
}
