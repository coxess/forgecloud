package projects

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/coxess/forgecloud/internal/server/apperr"
	"github.com/coxess/forgecloud/internal/server/audit"
	"github.com/coxess/forgecloud/internal/server/authz"
	"github.com/coxess/forgecloud/internal/server/secrets"
	"github.com/coxess/forgecloud/internal/shared/secret"
)

// Service implements the project API.
type Service struct {
	store Store
	box   *secrets.Box
	audit *audit.Recorder
	now   func() time.Time
}

// NewService returns a Service.
func NewService(store Store, box *secrets.Box, recorder *audit.Recorder, now func() time.Time) *Service {
	return &Service{store: store, box: box, audit: recorder, now: now}
}

var errProjectNotFound = apperr.New(apperr.NotFound, "Project not found.")

// Authorize checks that the user may perform action in the project and returns
// the project. Refusals are audited against the target.
func (s *Service) Authorize(ctx context.Context, p authz.Principal, action authz.Action, projectID uuid.UUID) (Project, error) {
	project, err := s.store.GetProject(ctx, projectID, p.UserID)
	if err != nil {
		return Project{}, storeError("read project", err)
	}
	denied := authz.Authorize(p, action, authz.Project(project.Role))
	if denied == nil {
		return project, nil
	}
	event := audit.New(ctx, s.now(), string(action), "project").ByUser(p.UserID).On(projectID).As(audit.Denied)
	event.ProjectID = uuid.NullUUID{UUID: projectID, Valid: true}
	if err := s.audit.Record(ctx, event); err != nil {
		return Project{}, err
	}
	return Project{}, denied
}

// List returns a page of the projects the user may see, newest first.
func (s *Service) List(ctx context.Context, p authz.Principal, limit int, before uuid.UUID) ([]Project, bool, error) {
	if err := authz.Authorize(p, authz.SignedIn, authz.Instance()); err != nil {
		return nil, false, err
	}
	list, err := s.store.ListProjects(ctx, ListFilter{UserID: p.UserID, All: p.IsAdmin(), Before: before, Limit: limit + 1})
	if err != nil {
		return nil, false, fmt.Errorf("list projects: %w", err)
	}
	more := len(list) > limit
	if more {
		list = list[:limit]
	}
	for i := range list {
		list[i] = effective(p, list[i])
	}
	return list, more, nil
}

// CredentialChoices lists the credentials of a project that the user may pick
// for an application. It is nil for viewers.
func (s *Service) CredentialChoices(ctx context.Context, project Project) ([]Credential, error) {
	if project.Role != authz.Developer && project.Role != authz.Owner {
		return nil, nil
	}
	list, err := s.store.ListCredentials(ctx, project.ID)
	if err != nil {
		return nil, fmt.Errorf("list git credentials: %w", err)
	}
	return append([]Credential{}, list...), nil
}

// Get returns one project.
func (s *Service) Get(ctx context.Context, p authz.Principal, id uuid.UUID) (Project, error) {
	project, err := s.Authorize(ctx, p, authz.ProjectRead, id)
	if err != nil {
		return Project{}, err
	}
	return effective(p, project), nil
}

// effective gives administrators the owner rights they have everywhere.
func effective(p authz.Principal, project Project) Project {
	if p.IsAdmin() {
		project.Role = authz.Owner
	}
	return project
}

var slugPattern = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,38}[a-z0-9])?$`)

// CheckName trims a display name and reports whether it is usable.
func CheckName(name string, limit int) (string, bool) {
	name = strings.TrimSpace(name)
	n := utf8.RuneCountInString(name)
	return name, n >= 1 && n <= limit && utf8.ValidString(name) && strings.IndexFunc(name, unicode.IsControl) < 0
}

// CheckSlug reports whether s is a valid project or application slug.
func CheckSlug(s string) bool { return slugPattern.MatchString(s) }

// Field errors shared with applications.
var (
	BadName = apperr.FieldError{Field: "name", Code: "invalid_name", Message: "Use 1 to 100 characters."}
	BadSlug = apperr.FieldError{Field: "slug", Code: "invalid_slug", Message: "Use 1 to 40 lower-case letters, digits and hyphens, not at either end."}
)

// Create makes a project owned by the user.
func (s *Service) Create(ctx context.Context, p authz.Principal, name, slug string) (Project, error) {
	if err := authz.Authorize(p, authz.ProjectCreate, authz.Instance()); err != nil {
		return Project{}, err
	}
	name, ok := CheckName(name, 100)
	var fields []apperr.FieldError
	if !ok {
		fields = append(fields, BadName)
	}
	if !CheckSlug(slug) {
		fields = append(fields, BadSlug)
	}
	if len(fields) > 0 {
		return Project{}, apperr.Invalid(fields...)
	}
	project := Project{ID: uuid.Must(uuid.NewV7()), Name: name, Slug: slug, CreatedBy: p.UserID, CreatedAt: s.now(), Role: authz.Owner}
	event := s.event(ctx, p, "project.create", "project", project.ID, project.ID).With("name", name)
	if err := s.store.CreateProject(ctx, project, event); err != nil {
		if errors.Is(err, ErrNameTaken) {
			return Project{}, apperr.New(apperr.AlreadyExists, "A project with this slug already exists.")
		}
		return Project{}, fmt.Errorf("create project: %w", err)
	}
	s.audit.Committed(ctx, event)
	return project, nil
}

// Servers lists the servers the project may use.
func (s *Service) Servers(ctx context.Context, p authz.Principal, id uuid.UUID) ([]ProjectServer, error) {
	if _, err := s.Authorize(ctx, p, authz.ProjectRead, id); err != nil {
		return nil, err
	}
	list, err := s.store.ListProjectServers(ctx, id)
	if err != nil {
		return nil, fmt.Errorf("list project servers: %w", err)
	}
	return list, nil
}

// Grant allows the project to deploy to a server.
func (s *Service) Grant(ctx context.Context, p authz.Principal, projectID, serverID uuid.UUID) error {
	if _, err := s.Authorize(ctx, p, authz.GrantServers, projectID); err != nil {
		return err
	}
	event := s.event(ctx, p, "project.server.grant", "server", serverID, projectID)
	if err := s.store.GrantServer(ctx, projectID, serverID, p.UserID, event); err != nil {
		if errors.Is(err, ErrNotFound) {
			return apperr.New(apperr.NotFound, "Server not found.")
		}
		return fmt.Errorf("grant server: %w", err)
	}
	s.audit.Committed(ctx, event)
	return nil
}

// Withdraw removes a grant that no application depends on.
func (s *Service) Withdraw(ctx context.Context, p authz.Principal, projectID, serverID uuid.UUID) error {
	if _, err := s.Authorize(ctx, p, authz.GrantServers, projectID); err != nil {
		return err
	}
	event := s.event(ctx, p, "project.server.withdraw", "server", serverID, projectID)
	if err := s.store.WithdrawServer(ctx, projectID, serverID, s.now(), event); err != nil {
		switch {
		case errors.Is(err, ErrNotFound):
			return apperr.New(apperr.NotFound, "The project has no access to this server.")
		case errors.Is(err, ErrInUse):
			return apperr.New(apperr.ResourceInUse, "Applications of this project are on the server.")
		}
		return fmt.Errorf("withdraw server: %w", err)
	}
	s.audit.Committed(ctx, event)
	return nil
}

// Credentials lists the Git credentials without their tokens.
func (s *Service) Credentials(ctx context.Context, p authz.Principal, projectID uuid.UUID) ([]Credential, error) {
	if _, err := s.Authorize(ctx, p, authz.ProjectManage, projectID); err != nil {
		return nil, err
	}
	list, err := s.store.ListCredentials(ctx, projectID)
	if err != nil {
		return nil, fmt.Errorf("list git credentials: %w", err)
	}
	return list, nil
}

// NewCredential is a Git token to store.
type NewCredential struct {
	Name, Host, Username string
	Token                secret.String
}

// CreateCredential stores an encrypted token bound to one host.
func (s *Service) CreateCredential(ctx context.Context, p authz.Principal, projectID uuid.UUID, in NewCredential) (Credential, error) {
	if _, err := s.Authorize(ctx, p, authz.ProjectManage, projectID); err != nil {
		return Credential{}, err
	}
	var fields []apperr.FieldError
	name, ok := CheckName(in.Name, 100)
	if !ok {
		fields = append(fields, BadName)
	}
	host := strings.ToLower(in.Host)
	if !IsDNSName(host) {
		fields = append(fields, apperr.FieldError{Field: "host", Code: "invalid_host", Message: "Enter a host name such as github.com."})
	}
	if _, ok := CheckName(in.Username, 100); !ok || in.Username != strings.TrimSpace(in.Username) {
		fields = append(fields, apperr.FieldError{Field: "username", Code: "invalid_username", Message: "Use 1 to 100 characters."})
	}
	token := in.Token.Expose()
	if token == "" || len(token) > 4096 || strings.IndexFunc(token, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) >= 0 {
		fields = append(fields, apperr.FieldError{Field: "token", Code: "invalid_token", Message: "Paste the token without spaces or line breaks."})
	}
	if len(fields) > 0 {
		return Credential{}, apperr.Invalid(fields...)
	}
	c := Credential{ID: uuid.Must(uuid.NewV7()), ProjectID: projectID, Name: name, Host: host, Username: in.Username, CreatedBy: p.UserID, CreatedAt: s.now()}
	sealed, err := s.box.Seal([]byte(token), TokenAAD(c.ID))
	if err != nil {
		return Credential{}, fmt.Errorf("encrypt token: %w", err)
	}
	c.TokenEnc = sealed
	event := s.event(ctx, p, "git_credential.create", "git_credential", c.ID, projectID).With("name", name).With("host", host)
	if err := s.store.CreateCredential(ctx, c, event); err != nil {
		if errors.Is(err, ErrNameTaken) {
			return Credential{}, apperr.New(apperr.AlreadyExists, "A credential with this name already exists.")
		}
		return Credential{}, fmt.Errorf("create git credential: %w", err)
	}
	s.audit.Committed(ctx, event)
	c.TokenEnc = nil
	return c, nil
}

// DeleteCredential removes an unused credential.
func (s *Service) DeleteCredential(ctx context.Context, p authz.Principal, projectID, id uuid.UUID) error {
	if _, err := s.Authorize(ctx, p, authz.ProjectManage, projectID); err != nil {
		return err
	}
	event := s.event(ctx, p, "git_credential.delete", "git_credential", id, projectID)
	if err := s.store.DeleteCredential(ctx, projectID, id, event); err != nil {
		switch {
		case errors.Is(err, ErrNotFound):
			return apperr.New(apperr.NotFound, "Credential not found.")
		case errors.Is(err, ErrInUse):
			return apperr.New(apperr.ResourceInUse, "An application uses this credential.")
		}
		return fmt.Errorf("delete git credential: %w", err)
	}
	s.audit.Committed(ctx, event)
	return nil
}

// TokenAAD binds an encrypted token to its row.
func TokenAAD(id uuid.UUID) []byte { return secrets.AAD("git_credentials", "token_enc", id.String()) }

func (s *Service) event(ctx context.Context, p authz.Principal, action, targetType string, target, project uuid.UUID) audit.Event {
	e := audit.New(ctx, s.now(), action, targetType).ByUser(p.UserID).On(target)
	e.ProjectID = uuid.NullUUID{UUID: project, Valid: true}
	return e
}

func storeError(operation string, err error) error {
	if errors.Is(err, ErrNotFound) {
		return errProjectNotFound
	}
	return fmt.Errorf("%s: %w", operation, err)
}

var (
	dnsLabel  = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)
	allDigits = regexp.MustCompile(`^[0-9]+$`)
)

// IsDNSName reports whether host is a lower-case DNS name with at least two
// labels. IP addresses are not names: their last label is numeric.
func IsDNSName(host string) bool {
	labels := strings.Split(host, ".")
	if len(host) > 253 || len(labels) < 2 || allDigits.MatchString(labels[len(labels)-1]) {
		return false
	}
	for _, l := range labels {
		if !dnsLabel.MatchString(l) {
			return false
		}
	}
	return true
}
