package admin

import (
	"github.com/metap-org/metap/internal/access"
	"github.com/metap-org/metap/internal/admin/kernel"
)

// AuditEntityUsers is the audit-trail entity name user administration records under.
const AuditEntityUsers = kernel.AuditEntityUsers

// RolePlatformAdmin is the built-in role of the platform tenant.
const RolePlatformAdmin = access.RolePlatformAdmin

// IdentityConfig is what the administrative slices are built from (kernel.Config).
type IdentityConfig = kernel.Config
