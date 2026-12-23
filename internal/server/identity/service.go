package identity

import (
	"context"
	"errors"
	"fmt"
	"net/mail"
	"net/netip"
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

// Service implements bootstrap, login and session handling.
type Service struct {
	store  Store
	hasher *Hasher
	audit  *audit.Recorder
	now    func() time.Time
	// decoy is verified for unknown users, so that they cost the same work.
	decoy string
}

// NewService returns a Service.
func NewService(ctx context.Context, store Store, hasher *Hasher, recorder *audit.Recorder, now func() time.Time) (*Service, error) {
	decoy, err := hasher.Hash(ctx, secrets.NewToken(""))
	if err != nil {
		return nil, fmt.Errorf("prepare password hashing: %w", err)
	}
	return &Service{store: store, hasher: hasher, audit: recorder, now: now, decoy: decoy}, nil
}

// Client describes the caller of a sign in.
type Client struct {
	IP        netip.Addr
	UserAgent string
}

// SignedIn is the result of a successful sign in. Token goes into the cookie
// and nowhere else.
type SignedIn struct {
	User      User
	Token     secret.String
	ExpiresAt time.Time
}

// BootstrapInput creates the first administrator.
type BootstrapInput struct {
	Token       secret.String
	Email       string
	DisplayName string
	Password    secret.String
	Client      Client
}

// LoginInput starts a session.
type LoginInput struct {
	Email    string
	Password secret.String
	// Previous is the session token the browser already holds, if any.
	Previous secret.String
	Client   Client
}

var (
	errInvalidCredentials = apperr.New(apperr.InvalidCredentials, "Email or password is incorrect.")
	errUnauthenticated    = apperr.New(apperr.Unauthenticated, "Sign in to continue.")
	errBootstrapToken     = apperr.New(apperr.InvalidCredentials, "The bootstrap token is invalid or has expired.")
	errBootstrapped       = apperr.New(apperr.AlreadyExists, "An administrator already exists.")
)

// CreateBootstrapToken issues the one time token for the first administrator.
// Only one unused bootstrap token exists at a time.
func (s *Service) CreateBootstrapToken(ctx context.Context) (secret.String, time.Time, error) {
	now := s.now()
	token := secrets.NewToken(secrets.BootstrapTokenPrefix)
	expires := now.Add(BootstrapTokenLifetime)
	id := uuid.Must(uuid.NewV7())
	event := audit.New(ctx, now, "bootstrap_token.create", "user_token").On(id)
	err := s.store.CreateBootstrapToken(ctx, id, secrets.HashToken(token.Expose()), expires, event)
	switch {
	case errors.Is(err, ErrAlreadyBootstrapped):
		return secret.String{}, time.Time{}, errBootstrapped
	case err != nil:
		return secret.String{}, time.Time{}, fmt.Errorf("create bootstrap token: %w", err)
	}
	s.audit.Committed(ctx, event)
	return token, expires, nil
}

// Bootstrap creates the first administrator and signs them in.
func (s *Service) Bootstrap(ctx context.Context, in BootstrapInput) (SignedIn, error) {
	email := strings.TrimSpace(in.Email)
	name := strings.TrimSpace(in.DisplayName)
	var fields []apperr.FieldError
	if !validEmail(email) {
		fields = append(fields, apperr.FieldError{Field: "email", Code: "invalid_email", Message: "Enter a valid email address."})
	}
	if !validName(name) {
		fields = append(fields, apperr.FieldError{Field: "display_name", Code: "invalid_name", Message: "Enter a name of 1 to 100 characters."})
	}
	if code, message := passwordProblem(in.Password); code != "" {
		fields = append(fields, apperr.FieldError{Field: "password", Code: code, Message: message})
	}
	if len(fields) > 0 {
		return SignedIn{}, apperr.Invalid(fields...)
	}

	// Checked again inside the transaction. This avoids hashing work and gives
	// a clear answer once the instance is set up.
	count, err := s.store.CountUsers(ctx)
	if err != nil {
		return SignedIn{}, fmt.Errorf("count users: %w", err)
	}
	if count > 0 {
		return SignedIn{}, errBootstrapped
	}
	if !secrets.ValidToken(secrets.BootstrapTokenPrefix, in.Token.Expose()) {
		return SignedIn{}, errBootstrapToken
	}
	hash, err := s.hasher.Hash(ctx, in.Password)
	if err != nil {
		return SignedIn{}, err
	}

	now := s.now()
	user := NewUser{ID: uuid.Must(uuid.NewV7()), Email: email, DisplayName: name, PasswordHash: hash, InstanceRole: authz.Admin}
	session, signedIn := s.newSession(user.ID, in.Client, now)
	signedIn.User = User{ID: user.ID, Email: email, DisplayName: name, InstanceRole: authz.Admin}
	events := []audit.Event{
		audit.New(ctx, now, "user.bootstrap", "user").ByUser(user.ID).On(user.ID).With("email", email),
		audit.New(ctx, now, "session.login", "user").ByUser(user.ID).On(user.ID),
	}
	err = s.store.Bootstrap(ctx, secrets.HashToken(in.Token.Expose()), now, user, session, events...)
	switch {
	case errors.Is(err, ErrAlreadyBootstrapped):
		return SignedIn{}, errBootstrapped
	case errors.Is(err, ErrInvalidToken):
		failed := audit.New(ctx, now, "user.bootstrap", "user").As(audit.Failure).With("reason", "invalid_token")
		if err := s.audit.Record(ctx, failed); err != nil {
			return SignedIn{}, err
		}
		return SignedIn{}, errBootstrapToken
	case err != nil:
		return SignedIn{}, fmt.Errorf("bootstrap: %w", err)
	}
	s.audit.Committed(ctx, events...)
	return signedIn, nil
}

// Login checks a password and starts a new session. Unknown users, disabled
// users and wrong passwords give the same error after the same hashing work.
func (s *Service) Login(ctx context.Context, in LoginInput) (SignedIn, error) {
	email := strings.TrimSpace(in.Email)
	creds, err := s.store.UserByEmail(ctx, email)
	known := err == nil
	if err != nil && !errors.Is(err, ErrNoUser) {
		return SignedIn{}, fmt.Errorf("look up user: %w", err)
	}
	hash := s.decoy
	if known {
		hash = creds.PasswordHash
	}
	ok, outdated, err := s.hasher.Verify(ctx, in.Password, hash)
	if err != nil {
		return SignedIn{}, fmt.Errorf("verify password: %w", err)
	}

	now := s.now()
	if !known || !ok || creds.Disabled {
		event := audit.New(ctx, now, "session.login", "user").As(audit.Failure)
		event.ActorType = audit.ActorUser
		if known {
			event = event.ByUser(creds.ID).On(creds.ID)
		}
		reason := "wrong_password"
		switch {
		case !known:
			reason = "unknown_user"
		case creds.Disabled:
			reason = "disabled"
		}
		// Only well formed addresses are recorded, so that a password typed in
		// the wrong box does not end up in the audit log.
		if validEmail(email) {
			event = event.With("email", email)
		}
		if err := s.audit.Record(ctx, event.With("reason", reason)); err != nil {
			return SignedIn{}, err
		}
		return SignedIn{}, errInvalidCredentials
	}

	if outdated {
		upgraded, err := s.hasher.Hash(ctx, in.Password)
		if err != nil {
			return SignedIn{}, err
		}
		if err := s.store.UpdatePasswordHash(ctx, creds.ID, upgraded); err != nil {
			return SignedIn{}, fmt.Errorf("upgrade password hash: %w", err)
		}
	}

	session, signedIn := s.newSession(creds.ID, in.Client, now)
	signedIn.User = creds.User
	var replaces []byte
	if !in.Previous.IsZero() {
		replaces = secrets.HashToken(in.Previous.Expose())
	}
	event := audit.New(ctx, now, "session.login", "user").ByUser(creds.ID).On(creds.ID)
	if err := s.store.CreateSession(ctx, session, replaces, event); err != nil {
		return SignedIn{}, fmt.Errorf("create session: %w", err)
	}
	s.audit.Committed(ctx, event)
	return signedIn, nil
}

// Authenticate returns the session of a cookie token.
func (s *Service) Authenticate(ctx context.Context, token secret.String) (Session, error) {
	if !secrets.ValidToken(secrets.SessionTokenPrefix, token.Expose()) {
		return Session{}, errUnauthenticated
	}
	session, err := s.store.SessionByTokenHash(ctx, secrets.HashToken(token.Expose()))
	if errors.Is(err, ErrNoSession) {
		return Session{}, errUnauthenticated
	}
	if err != nil {
		return Session{}, fmt.Errorf("look up session: %w", err)
	}
	now := s.now()
	if !now.Before(session.ExpiresAt) || now.Sub(session.LastSeenAt) >= SessionIdleTimeout || session.User.Disabled {
		return Session{}, errUnauthenticated
	}
	if now.Sub(session.LastSeenAt) >= touchInterval {
		if err := s.store.TouchSession(ctx, session.ID, now); err != nil {
			return Session{}, fmt.Errorf("record session use: %w", err)
		}
		session.LastSeenAt = now
	}
	return session, nil
}

// Logout ends a session.
func (s *Service) Logout(ctx context.Context, session Session) error {
	event := audit.New(ctx, s.now(), "session.logout", "user").ByUser(session.User.ID).On(session.User.ID)
	if err := s.store.DeleteSession(ctx, session.ID, event); err != nil {
		return fmt.Errorf("end session: %w", err)
	}
	s.audit.Committed(ctx, event)
	return nil
}

// Purge removes expired sessions, tokens and idempotency keys.
func (s *Service) Purge(ctx context.Context) error {
	now := s.now()
	err := s.store.Purge(ctx, now.Add(-expiredRetention), now.Add(-SessionIdleTimeout-expiredRetention), now.Add(-idempotencyRetention))
	if err != nil {
		return fmt.Errorf("purge expired identity data: %w", err)
	}
	return nil
}

func (s *Service) newSession(userID uuid.UUID, client Client, now time.Time) (NewSession, SignedIn) {
	token := secrets.NewToken(secrets.SessionTokenPrefix)
	expires := now.Add(SessionLifetime)
	agent := strings.ToValidUTF8(client.UserAgent, "")
	if len(agent) > maxUserAgentLength {
		agent = strings.ToValidUTF8(agent[:maxUserAgentLength], "")
	}
	return NewSession{
		ID:        uuid.Must(uuid.NewV7()),
		UserID:    userID,
		TokenHash: secrets.HashToken(token.Expose()),
		IP:        client.IP,
		UserAgent: agent,
		CreatedAt: now,
		ExpiresAt: expires,
	}, SignedIn{Token: token, ExpiresAt: expires}
}

func validEmail(email string) bool {
	if email == "" || len(email) > 254 {
		return false
	}
	addr, err := mail.ParseAddress(email)
	return err == nil && addr.Address == email
}

func validName(name string) bool {
	n := utf8.RuneCountInString(name)
	return n >= 1 && n <= 100 && utf8.ValidString(name) && strings.IndexFunc(name, unicode.IsControl) < 0
}
