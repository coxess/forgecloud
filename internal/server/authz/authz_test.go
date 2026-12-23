package authz

import (
	"testing"

	"github.com/google/uuid"

	"github.com/coxess/forgecloud/internal/server/apperr"
)

// Outcomes of the matrix.
const (
	yes       = "ok"
	forbidden = string(apperr.Forbidden)
	notFound  = string(apperr.NotFound)
)

func result(err error) string {
	if err == nil {
		return yes
	}
	return string(apperr.CodeOf(err))
}

func user(role InstanceRole) Principal { return Principal{UserID: uuid.New(), InstanceRole: role} }

// The table of docs/04-api/authentication.md, for every role and a non-member.
func TestProjectMatrix(t *testing.T) {
	cases := []struct {
		action                                     Action
		nonMember, viewer, developer, owner, admin string
	}{
		{ProjectRead, notFound, yes, yes, yes, yes},
		{LogsRead, notFound, yes, yes, yes, yes},
		{VariableRead, notFound, forbidden, yes, yes, yes},
		{SecretRead, notFound, forbidden, forbidden, forbidden, forbidden},
		{ResourceWrite, notFound, forbidden, yes, yes, yes},
		{Deploy, notFound, forbidden, yes, yes, yes},
		{ResourceDelete, notFound, forbidden, forbidden, yes, yes},
		{ProjectManage, notFound, forbidden, forbidden, yes, yes},
		{ProjectDelete, notFound, forbidden, forbidden, yes, yes},
		{GrantServers, notFound, forbidden, forbidden, forbidden, yes},
	}
	for _, c := range cases {
		for role, want := range map[ProjectRole]string{NotMember: c.nonMember, Viewer: c.viewer, Developer: c.developer, Owner: c.owner} {
			if got := result(Authorize(user(Member), c.action, Project(role))); got != want {
				t.Errorf("%s as %q: got %s, want %s", c.action, role, got, want)
			}
		}
		if got := result(Authorize(user(Admin), c.action, Project(NotMember))); got != c.admin {
			t.Errorf("%s as admin: got %s, want %s", c.action, got, c.admin)
		}
	}
}

func TestInstanceAndServerActions(t *testing.T) {
	cases := []struct {
		name   string
		action Action
		res    Resource
		member string
		admin  string
	}{
		{"create project", ProjectCreate, Instance(), yes, yes},
		{"signed in", SignedIn, Instance(), yes, yes},
		{"register server", ServerManage, Instance(), forbidden, yes},
		{"manage users", UserManage, Instance(), forbidden, yes},
		{"read audit", AuditRead, Instance(), forbidden, yes},
		{"read granted server", ServerRead, Server(true), yes, yes},
		{"read other server", ServerRead, Server(false), notFound, yes},
		{"manage granted server", ServerManage, Server(true), forbidden, yes},
		{"manage other server", ServerManage, Server(false), notFound, yes},
	}
	for _, c := range cases {
		if got := result(Authorize(user(Member), c.action, c.res)); got != c.member {
			t.Errorf("%s as member: got %s, want %s", c.name, got, c.member)
		}
		if got := result(Authorize(user(Admin), c.action, c.res)); got != c.admin {
			t.Errorf("%s as admin: got %s, want %s", c.name, got, c.admin)
		}
	}
}

func TestRefusesUnknownActionsAndPrincipals(t *testing.T) {
	if err := Authorize(user(Admin), Action("anything.else"), Instance()); err == nil {
		t.Error("an action without a rule was allowed")
	}
	if err := Authorize(Principal{InstanceRole: Admin}, SignedIn, Instance()); err == nil {
		t.Error("a principal without a user was allowed")
	}
	if err := Authorize(Principal{UserID: uuid.New(), InstanceRole: "root"}, SignedIn, Instance()); err == nil {
		t.Error("an unknown instance role was allowed")
	}
	if err := Authorize(user(Member), ProjectRead, Project("superuser")); err == nil {
		t.Error("an unknown project role was allowed")
	}
}

// Every action constant must have a rule.
func TestEveryActionHasARule(t *testing.T) {
	for _, a := range []Action{
		SignedIn, ProjectCreate, ProjectRead, LogsRead, VariableRead, SecretRead, ResourceWrite,
		Deploy, ResourceDelete, ProjectManage, ProjectDelete, GrantServers, ServerRead,
		ServerManage, UserManage, AuditRead,
	} {
		if _, ok := matrix[a]; !ok {
			t.Errorf("%s has no rule", a)
		}
	}
	if len(matrix) != 16 {
		t.Errorf("the matrix has %d rules, update this test", len(matrix))
	}
}
