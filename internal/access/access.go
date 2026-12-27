// Package access is the one place that says who an administrative operation lets in: any signed-in
// caller, a tenant admin, or the platform's own admin (roadmap 120, P4).
//
// Five places used to spell this out: the HTTP gates, the helpers every admin service starts with,
// and the tenant service's own copy. They agreed by habit. Now they ask Refusal, so a caller is let
// in or refused for the same reason and with the same words wherever the question is asked.
//
// What needs the database (an admin who is a vendor's support session may not create people or
// keys) is not decided here: that is admin.Require, which asks Refusal first.
package access

import (
	"github.com/metap-org/metap/pkg/permission"
)

// Level is who an operation lets in.
type Level int

const (
	// Authenticated: any signed-in caller (what the operation shows or changes is bounded by its own rules).
	Authenticated Level = iota
	// Admin: a tenant admin, holding the admin OAuth2 scope when the token is scoped.
	Admin
	// Durable: an admin who is not a vendor's support session. The operation creates access that
	// outlives the moment (a person, a key, a role, a password or MFA reset, a sign-in provider), so
	// revoking or lapsing a support grant must really end it. The support-session half needs the
	// database and is checked by admin.Require; Refusal covers the admin half.
	Durable
	// ScopeAdmin: a tenant admin, or a member holding the admin role inside some scope (roadmap 133).
	// It only opens the door: the operation then checks that the scope it acts on is one the caller
	// administers (AdminOfScope), so an admin of one account never reaches another's.
	ScopeAdmin
)

func (l Level) String() string {
	switch l {
	case Authenticated:
		return "authenticated"
	case Admin:
		return "admin"
	case Durable:
		return "durable"
	case ScopeAdmin:
		return "scopeAdmin"
	}
	return "unknown"
}

// RolePlatformAdmin is the role of the people who run a tenancy service. No route here is gated on it (a
// tenancy service checks it on its own actions); it is named so an identity provider can never map a group to it.
const RolePlatformAdmin = "platform_admin"

// Refusal says why rc may not use an operation of level l, or "" when it may. It needs nothing but
// the caller, so it is the same on the route and inside a service.
func Refusal(l Level, rc *permission.RequestContext) string {
	switch l {
	case Admin, Durable:
		if !rc.IsAdmin() {
			return "This action requires the admin role."
		}
		if !rc.ScopePermitsAdminSurface() {
			return "This action requires the `admin` OAuth2 scope."
		}
	case ScopeAdmin:
		if !rc.IsAdmin() && !holdsScopedAdmin(rc) {
			return "This action requires the admin role, for the workspace or inside a scope."
		}
		if !rc.ScopePermitsAdminSurface() {
			return "This action requires the `admin` OAuth2 scope."
		}
	}
	return ""
}

func holdsScopedAdmin(rc *permission.RequestContext) bool {
	for _, sr := range rc.ScopedRoles {
		if sr.Role == permission.RoleAdmin {
			return true
		}
	}
	return false
}

// AdminOfScope reports whether rc administers the scope: a tenant admin administers every scope (and
// the whole tenant, scopeType ""), anyone else only a scope they hold the admin role in. A scoped
// admin is never a tenant admin.
func AdminOfScope(rc *permission.RequestContext, scopeType, scopeID string) bool {
	if !rc.ScopePermitsAdminSurface() {
		return false
	}
	if rc.IsAdmin() {
		return true
	}
	if scopeType == "" {
		return false
	}
	for _, sr := range rc.ScopedRoles {
		if sr.Role == permission.RoleAdmin && sr.ScopeType == scopeType && sr.ScopeID == scopeID {
			return true
		}
	}
	return false
}
