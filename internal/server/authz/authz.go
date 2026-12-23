// Package authz holds the role matrix of docs/04-api/authentication.md and the
// single entry point that applies it.
package authz

import (
	"github.com/google/uuid"

	"github.com/coxess/forgecloud/internal/server/apperr"
)

// InstanceRole is a role across the whole installation.
type InstanceRole string

// Instance roles.
const (
	Admin  InstanceRole = "admin"
	Member InstanceRole = "member"
)

// Valid reports whether r is a known role.
func (r InstanceRole) Valid() bool { return r == Admin || r == Member }

// ProjectRole is a role inside one project.
type ProjectRole string

// Project roles. NotMember means no role.
const (
	NotMember ProjectRole = ""
	Viewer    ProjectRole = "viewer"
	Developer ProjectRole = "developer"
	Owner     ProjectRole = "owner"
)

func (r ProjectRole) rank() int {
	switch r {
	case Viewer:
		return 1
	case Developer:
		return 2
	case Owner:
		return 3
	default:
		return 0
	}
}

// Principal is the signed in user.
type Principal struct {
	UserID       uuid.UUID
	InstanceRole InstanceRole
}

// IsAdmin reports whether the user administers the instance.
func (p Principal) IsAdmin() bool { return p.InstanceRole == Admin }

// Action is something a user may do.
type Action string

// Actions of the role matrix.
const (
	// Signed in users.
	SignedIn      Action = "signed_in"
	ProjectCreate Action = "project.create"

	// Project scoped.
	ProjectRead    Action = "project.read"
	LogsRead       Action = "logs.read"
	VariableRead   Action = "variable.read"
	SecretRead     Action = "secret.read"
	ResourceWrite  Action = "resource.write"
	Deploy         Action = "application.deploy"
	ResourceDelete Action = "resource.delete"
	ProjectManage  Action = "project.manage"
	ProjectDelete  Action = "project.delete"
	GrantServers   Action = "project.grant_servers"

	// Server scoped.
	ServerRead Action = "server.read"

	// Instance administration.
	ServerManage Action = "server.manage"
	UserManage   Action = "user.manage"
	AuditRead    Action = "audit.read"
)

type scope int

const (
	scopeSignedIn scope = iota + 1
	scopeProject
	scopeServerRead
	scopeAdmin
	scopeNobody
)

type rule struct {
	scope   scope
	minimum ProjectRole
}

// matrix is the role table. Instance administrators have owner rights in every
// project, so they satisfy every rule except scopeNobody.
var matrix = map[Action]rule{
	SignedIn:       {scope: scopeSignedIn},
	ProjectCreate:  {scope: scopeSignedIn},
	ProjectRead:    {scope: scopeProject, minimum: Viewer},
	LogsRead:       {scope: scopeProject, minimum: Viewer},
	VariableRead:   {scope: scopeProject, minimum: Developer},
	SecretRead:     {scope: scopeNobody},
	ResourceWrite:  {scope: scopeProject, minimum: Developer},
	Deploy:         {scope: scopeProject, minimum: Developer},
	ResourceDelete: {scope: scopeProject, minimum: Owner},
	ProjectManage:  {scope: scopeProject, minimum: Owner},
	ProjectDelete:  {scope: scopeProject, minimum: Owner},
	GrantServers:   {scope: scopeAdmin},
	ServerRead:     {scope: scopeServerRead},
	ServerManage:   {scope: scopeAdmin},
	UserManage:     {scope: scopeAdmin},
	AuditRead:      {scope: scopeAdmin},
}

// Resource describes how the principal relates to the target of an action.
type Resource struct {
	// private marks a resource whose existence is hidden from outsiders.
	private bool
	// visible is whether the principal may know that it exists.
	visible bool
	role    ProjectRole
}

// Instance is the installation itself, or a collection such as all users.
func Instance() Resource { return Resource{} }

// Project is a project, or anything inside it, in which the principal holds
// role. NotMember hides the resource.
func Project(role ProjectRole) Resource {
	return Resource{private: true, visible: role.rank() > 0, role: role}
}

// Server is a managed server. granted is true when a project of the principal
// may deploy to it.
func Server(granted bool) Resource {
	return Resource{private: true, visible: granted}
}

// Authorize returns nil when the principal may perform the action. It returns a
// not_found error for resources the principal may not know about, and a
// forbidden error otherwise.
func Authorize(p Principal, action Action, r Resource) error {
	rl, known := matrix[action]
	if known && p.UserID != uuid.Nil && p.InstanceRole.Valid() && allowed(p, rl, r) {
		return nil
	}
	if r.private && !r.visible && !p.IsAdmin() {
		return apperr.New(apperr.NotFound, "Not found.")
	}
	return apperr.New(apperr.Forbidden, "You are not allowed to do this.")
}

func allowed(p Principal, rl rule, r Resource) bool {
	if rl.scope == scopeNobody {
		return false
	}
	if p.IsAdmin() {
		return true
	}
	switch rl.scope {
	case scopeSignedIn:
		return true
	case scopeProject:
		return r.role.rank() >= rl.minimum.rank()
	case scopeServerRead:
		return r.visible
	default:
		return false
	}
}
