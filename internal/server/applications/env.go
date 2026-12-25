package applications

import (
	"context"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/google/uuid"

	"github.com/coxess/forgecloud/internal/server/apperr"
	"github.com/coxess/forgecloud/internal/server/audit"
	"github.com/coxess/forgecloud/internal/server/authz"
	"github.com/coxess/forgecloud/internal/server/secrets"
	"github.com/coxess/forgecloud/internal/shared/secret"
)

const (
	maxValue     = 32 << 10
	maxAllValues = 256 << 10
	// reservedKey is set by ForgeCloud from the container port.
	reservedKey = "PORT"
)

var keyPattern = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,127}$`)

// SetVariable sets one variable. A nil IsSecret means secret.
type SetVariable struct {
	Key              string
	Value            secret.String
	IsSecret         *bool
	AvailableAtBuild bool
}

// ShownVariable is a variable as the API lists it. Value is nil for secrets.
type ShownVariable struct {
	Key              string
	Value            *string
	IsSecret         bool
	AvailableAtBuild bool
}

// VariableList is the variables of an application.
type VariableList struct {
	Items          []ShownVariable
	PendingChanges bool
}

// ListVariables shows the variables, without the values of secrets.
func (s *Service) ListVariables(ctx context.Context, p authz.Principal, id uuid.UUID) (VariableList, error) {
	a, err := s.authorized(ctx, p, authz.VariableRead, id)
	if err != nil {
		return VariableList{}, err
	}
	return s.shown(ctx, a)
}

func (s *Service) shown(ctx context.Context, a Application) (VariableList, error) {
	stored, err := s.store.ListEnvVars(ctx, a.ID)
	if err != nil {
		return VariableList{}, fmt.Errorf("list variables: %w", err)
	}
	list := VariableList{Items: make([]ShownVariable, len(stored)), PendingChanges: a.PendingChanges()}
	for i, v := range stored {
		list.Items[i] = ShownVariable{Key: v.Key, IsSecret: v.IsSecret, AvailableAtBuild: v.AvailableAtBuild}
		if !v.IsSecret {
			value, err := s.open(v.ValueEnc, valueAAD(a.ID, v.Key))
			if err != nil {
				return VariableList{}, fmt.Errorf("decrypt variable %s: %w", v.Key, err)
			}
			text := value.Expose()
			list.Items[i].Value = &text
		}
	}
	return list, nil
}

// UpdateVariables sets and removes variables.
func (s *Service) UpdateVariables(ctx context.Context, p authz.Principal, id uuid.UUID, in []SetVariable, unset []string) (VariableList, error) {
	a, err := s.authorized(ctx, p, authz.ResourceWrite, id)
	if err != nil {
		return VariableList{}, err
	}
	if err := validateVariables(in, unset); err != nil {
		return VariableList{}, err
	}
	sealed := make([]EnvVar, len(in))
	for i, v := range in {
		enc, err := s.box.Seal([]byte(v.Value.Expose()), valueAAD(id, v.Key))
		if err != nil {
			return VariableList{}, fmt.Errorf("encrypt variable: %w", err)
		}
		sealed[i] = EnvVar{Key: v.Key, ValueEnc: enc, IsSecret: v.IsSecret == nil || *v.IsSecret, AvailableAtBuild: v.AvailableAtBuild}
	}
	var event audit.Event
	err = s.store.ChangeEnvVars(ctx, id, p.UserID, s.now(), func(current []EnvVar) ([]EnvVar, []string, audit.Event, error) {
		sizes := map[string]int{}
		for _, v := range current {
			value, err := s.open(v.ValueEnc, valueAAD(id, v.Key))
			if err != nil {
				return nil, nil, audit.Event{}, fmt.Errorf("decrypt variable %s: %w", v.Key, err)
			}
			sizes[v.Key] = len(value.Expose())
		}
		var removed []string
		for _, key := range unset {
			if _, ok := sizes[key]; ok {
				removed = append(removed, key)
				delete(sizes, key)
			}
		}
		names := make([]string, len(in))
		for i, v := range in {
			names[i] = v.Key
			sizes[v.Key] = len(v.Value.Expose())
		}
		total := 0
		for size := range maps.Values(sizes) {
			total += size
		}
		if len(in) > 0 && total > maxAllValues {
			return nil, nil, audit.Event{}, apperr.InvalidField("set", "too_large", "All values together are limited to 256 KiB.")
		}
		// Names only: values never reach the audit log.
		event = s.event(ctx, p, "application.env.update", id, a.ProjectID).With("set", names).With("unset", removed)
		return sealed, removed, event, nil
	})
	if err != nil {
		return VariableList{}, storeError("change variables", err)
	}
	s.audit.Committed(ctx, event)
	a, err = s.Settings(ctx, id)
	if err != nil {
		return VariableList{}, err
	}
	return s.shown(ctx, a)
}

func validateVariables(in []SetVariable, unset []string) error {
	var fields []apperr.FieldError
	seen := map[string]bool{}
	for i, v := range in {
		field := "set." + strconv.Itoa(i)
		bad := func(name, code, message string) {
			fields = append(fields, apperr.FieldError{Field: field + "." + name, Code: code, Message: message})
		}
		switch {
		case !keyPattern.MatchString(v.Key):
			bad("key", "invalid_key", "Use letters, digits and underscores, not starting with a digit.")
		case v.Key == reservedKey:
			bad("key", "reserved", "PORT is set from the container port.")
		case seen[v.Key]:
			bad("key", "duplicate", "The variable is given twice.")
		}
		seen[v.Key] = true
		if len(v.Value.Expose()) > maxValue {
			bad("value", "too_long", "A value is limited to 32 KiB.")
		} else if strings.ContainsRune(v.Value.Expose(), 0) {
			bad("value", "invalid_value", "A value cannot contain a zero byte.")
		}
	}
	if i := slices.IndexFunc(unset, func(k string) bool { return seen[k] }); i >= 0 {
		fields = append(fields, apperr.FieldError{Field: "unset." + strconv.Itoa(i), Code: "duplicate", Message: "The variable is also being set."})
	}
	if len(fields) > 0 {
		return apperr.Invalid(fields...)
	}
	return nil
}

// Env returns the decrypted variables for a deployment job. It does not check
// permissions.
func (s *Service) Env(ctx context.Context, id uuid.UUID) ([]Variable, error) {
	stored, err := s.store.ListEnvVars(ctx, id)
	if err != nil {
		return nil, fmt.Errorf("list variables: %w", err)
	}
	list := make([]Variable, len(stored))
	for i, v := range stored {
		value, err := s.open(v.ValueEnc, valueAAD(id, v.Key))
		if err != nil {
			return nil, fmt.Errorf("decrypt variable %s: %w", v.Key, err)
		}
		list[i] = Variable{Key: v.Key, Value: value, IsSecret: v.IsSecret, AvailableAtBuild: v.AvailableAtBuild}
	}
	return list, nil
}

func (s *Service) open(envelope, aad []byte) (secret.String, error) {
	plain, err := s.box.Open(envelope, aad)
	if err != nil {
		return secret.String{}, err
	}
	return secret.New(string(plain)), nil
}

func valueAAD(applicationID uuid.UUID, key string) []byte {
	return secrets.AAD("application_env_vars", "value_enc", applicationID.String(), key)
}
