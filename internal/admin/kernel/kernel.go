// Package kernel is what every administrative slice (internal/admin/<slice>) shares: who is calling,
// the error envelope, and the audit record of an administrative change. It depends on nothing in
// internal/admin, so a slice and the older services in package admin can both use it without an
// import cycle, and there is one definition of each of these things instead of one per package.
package kernel

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/metap-org/metap/internal/access"
	"github.com/metap-org/metap/pkg/action"
	"github.com/metap-org/metap/pkg/audit"
	"github.com/metap-org/metap/pkg/auth/identity"
	"github.com/metap-org/metap/pkg/kit/errcode"
	"github.com/metap-org/metap/pkg/kit/standard"
	"github.com/metap-org/metap/pkg/permission"
	"github.com/metap-org/metap/pkg/tenancy/tenantctx"
)

// msgBadAuthorization says nothing about which part of the header was wrong.
const msgBadAuthorization = "Missing or invalid authorization header."

type callerKey struct{}

// WithCaller is ctx carrying the authenticated caller a service acts as.
//
// The tenant in ctx becomes the caller's own, whatever the request named (X-Tenant-ID): the identity
// database is chosen by it.
func WithCaller(ctx context.Context, rc *permission.RequestContext) context.Context {
	return context.WithValue(tenantctx.WithID(ctx, rc.TenantID), callerKey{}, rc)
}

// CallerFrom is the caller WithCaller put in ctx; nil when none.
func CallerFrom(ctx context.Context) *permission.RequestContext {
	rc, _ := ctx.Value(callerKey{}).(*permission.RequestContext)
	return rc
}

type authenticatorKey struct{}

// Authenticator resolves the caller when a service call needs it.
type Authenticator func(ctx context.Context) (*permission.RequestContext, error)

// WithAuthenticator is ctx whose caller is resolved by auth at call time rather than up front: a
// token revoked between two calls made with the same ctx fails the second one.
func WithAuthenticator(ctx context.Context, auth Authenticator) context.Context {
	return context.WithValue(ctx, authenticatorKey{}, auth)
}

// Resolve is the caller in ctx (WithCaller, else WithAuthenticator); nil when there is none.
func Resolve(ctx context.Context) (*permission.RequestContext, error) {
	if rc := CallerFrom(ctx); rc != nil {
		return rc, nil
	}
	if auth, ok := ctx.Value(authenticatorKey{}).(Authenticator); ok && auth != nil {
		return auth(ctx)
	}
	return nil, nil
}

// Err is a business failure with the platform's error envelope.
func Err(status uint16, code, message string) error {
	return action.NewError(status, code, message)
}

// Principal is the caller in ctx when there is one: any signed-in subject will do, with no claim
// about its tenant checked here (a service that needs the tenant takes it from its own source).
func Principal(ctx context.Context) (*permission.RequestContext, error) {
	rc, err := Resolve(ctx)
	if err != nil {
		return nil, err
	}
	if rc == nil {
		return nil, Err(
			http.StatusUnauthorized,
			errcode.Unauthorized,
			msgBadAuthorization,
		)
	}
	return rc, nil
}

// Caller is an authenticated request's identity: its request context, tenant and own member id
// (uuid.Nil for a subject that is not a person).
type Caller struct {
	RC     *permission.RequestContext
	Tenant uuid.UUID
	Self   uuid.UUID
}

// SelfPtr is the caller's own member id, or nil for a subject that is not a person (a service token).
func (c Caller) SelfPtr() *uuid.UUID {
	if c.Self == uuid.Nil {
		return nil
	}
	self := c.Self
	return &self
}

// Authenticated is the caller in ctx when there is one and it carries a tenant.
func Authenticated(ctx context.Context) (Caller, error) {
	rc, err := Resolve(ctx)
	if err != nil {
		return Caller{}, err
	}
	if rc == nil {
		return Caller{}, Err(
			http.StatusUnauthorized,
			errcode.Unauthorized,
			msgBadAuthorization,
		)
	}
	tenant, err := uuid.Parse(rc.TenantID)
	if err != nil {
		return Caller{}, Err(
			http.StatusUnauthorized,
			errcode.Unauthorized,
			"token is missing required claims",
		)
	}
	self, _ := uuid.Parse(rc.UserID)
	return Caller{
		RC:     rc,
		Tenant: tenant,
		Self:   self,
	}, nil
}

// At is the authenticated caller, who must also pass level.
func At(ctx context.Context, level access.Level) (Caller, error) {
	c, err := Authenticated(ctx)
	if err != nil {
		return Caller{}, err
	}
	if why := access.Refusal(level, c.RC); why != "" {
		return Caller{}, Err(http.StatusForbidden, errcode.Forbidden, why)
	}
	return c, nil
}

// SupportRefusal is why a vendor's support session may not use an access.Durable operation.
const SupportRefusal = "A support session cannot create people, keys, roles or sign-in settings: those outlive the grant. Ask a workspace admin."

// SupportCheck says whether a member is a vendor's support session (it needs the database, so it is
// asked of the slice's store).
type SupportCheck func(ctx context.Context, tenant, member uuid.UUID) (bool, error)

// Durable is the authenticated caller for an operation that creates access outliving the moment (a
// person, a key, a role, a password or MFA reset, a sign-in provider): an admin who is not a
// vendor's support session, so revoking or lapsing a support grant really ends what it could do.
func Durable(ctx context.Context, isSupport SupportCheck) (Caller, error) {
	return durableAt(ctx, access.Durable, isSupport)
}

func durableAt(ctx context.Context, level access.Level, isSupport SupportCheck) (Caller, error) {
	c, err := At(ctx, level)
	if err != nil {
		return Caller{}, err
	}
	if c.Self == uuid.Nil {
		return c, nil
	}
	support, err := isSupport(ctx, c.Tenant, c.Self)
	if err != nil {
		return Caller{}, err
	}
	if support {
		return Caller{}, Err(http.StatusForbidden, errcode.Forbidden, SupportRefusal)
	}
	return c, nil
}

// ParseID reads an id from a request, or is the 400 that says it must be a UUID.
func ParseID(id string) (uuid.UUID, error) {
	parsed, err := uuid.Parse(id)
	if err != nil {
		return uuid.Nil, Err(http.StatusBadRequest, errcode.ValidationFailed, "`id` must be a UUID")
	}
	return parsed, nil
}

// IdentityErr maps pkg/identity's errors onto the platform error envelope; anything it does not
// know is returned as it is (an internal error the HTTP layer logs).
func IdentityErr(err error) error {
	switch {
	case errors.Is(err, identity.ErrNotFound):
		return Err(http.StatusNotFound, errcode.NotFound, "User not found.")
	case errors.Is(err, identity.ErrAlreadyMember):
		return Err(
			http.StatusConflict,
			errcode.AlreadyMember,
			"This person is already a member of the tenant.",
		)
	case errors.Is(err, identity.ErrWeakPassword):
		return &action.Error{
			Status:      http.StatusBadRequest,
			Code:        errcode.WeakPassword,
			Message:     err.Error(),
			FieldErrors: map[string][]string{"password": {err.Error()}},
		}
	case errors.Is(err, identity.ErrMFAInvalidCode):
		return Err(http.StatusUnauthorized, errcode.MFAInvalidCode, err.Error())
	case errors.Is(err, identity.ErrMFALocked):
		return Err(http.StatusTooManyRequests, errcode.AccountLocked, err.Error())
	case errors.Is(err, identity.ErrInviteLimitAddress):
		return Err(
			http.StatusTooManyRequests,
			errcode.InviteLimit,
			"This address got too many invitations today. Try again tomorrow.",
		)
	case errors.Is(err, identity.ErrInviteLimit):
		return Err(
			http.StatusTooManyRequests,
			errcode.InviteLimit,
			"You sent too many invitations today. Try again tomorrow, or ask a workspace admin.",
		)
	case errors.Is(err, identity.ErrWebAuthnLimit):
		return Err(http.StatusConflict, errcode.WebAuthnLimit, err.Error())
	case errors.Is(err, identity.ErrWebAuthnDuplicate),
		errors.Is(err, identity.ErrWebAuthnCeremony):
		return Err(http.StatusBadRequest, errcode.WebAuthnInvalid, err.Error())
	case errors.Is(err, identity.ErrMFAAlreadyOn):
		return Err(http.StatusConflict, errcode.MFAAlreadyOn, err.Error())
	case errors.Is(err, identity.ErrMFANotEnrolled), errors.Is(err, identity.ErrMFAEnrollNotRun):
		return Err(http.StatusConflict, errcode.MFANotEnrolled, err.Error())
	case errors.Is(err, identity.ErrInvalidEmail):
		return &action.Error{
			Status:      http.StatusBadRequest,
			Code:        errcode.ValidationFailed,
			Message:     err.Error(),
			FieldErrors: map[string][]string{"email": {err.Error()}},
		}
	}
	return err
}

// Auditor records the audit entry of an administrative change.
type Auditor interface {
	// Record notes that c changed (action) the administered thing (entity, id): a before/after pair
	// per field. Best-effort: the change has already happened, and a failure to note it must not turn
	// a successful change into a failed response.
	Record(
		ctx context.Context,
		c Caller,
		entity string,
		id uuid.UUID,
		verb audit.AuditAction,
		diff map[string][2]any,
	)
}

// StoreAuditor is the Auditor that writes to an audit.Store (nil records nothing).
type StoreAuditor struct {
	Store audit.Store
	Now   func() time.Time
}

func (a StoreAuditor) Record(
	ctx context.Context,
	c Caller,
	entity string,
	id uuid.UUID,
	verb audit.AuditAction,
	diff map[string][2]any,
) {
	now := time.Now()
	if a.Now != nil {
		now = a.Now()
	}
	WriteAudit(ctx, a.Store, AuditedChange{
		Tenant: c.Tenant,
		Actor:  c.Self,
		Entity: entity,
		ID:     id,
		Verb:   verb,
		Diff:   diff,
	}, now)
}

// AuditedChange is one audit entry of an administrative change.
type AuditedChange struct {
	Tenant uuid.UUID
	Actor  uuid.UUID
	Entity string
	ID     uuid.UUID
	Verb   audit.AuditAction
	Diff   map[string][2]any
}

// WriteAudit records one audit entry for an administrative change: who (actor, uuid.Nil for none),
// on which administered thing (entity, id), what kind of change, and a before/after pair per field.
// A nil store records nothing. Production runs with a Sink (the entry joins the change's
// transaction, see Change); this older path serves a service built without one, and tests.
func WriteAudit(
	ctx context.Context,
	store audit.Store,
	change AuditedChange,
	now time.Time,
) {
	tenant, actor, entity, id, verb, diff := change.Tenant, change.Actor, change.Entity, change.ID, change.Verb, change.Diff
	if store == nil {
		return
	}
	if err := store.Record(
		ctx,
		tenant,
		AuditEntryOf(tenant, actor, entity, id, verb, diff, now),
	); err != nil {
		// Best effort by design (this is the path without a Sink), but never silent: a lost
		// entry shows in the log with what it was about.
		slog.ErrorContext(
			ctx,
			"administrative change was not audited",
			standard.LogError,
			err,
			"entity",
			entity,
			"record_id",
			id,
			"action",
			verb,
		)
	}
}

// AuditEntryOf is the audit entry of an administrative change, in the form WriteAudit records it:
// a slice that writes the entry atomically (action.Unit.AuditPrepared) builds the same one.
func AuditEntryOf(tenant, actor uuid.UUID, entity string, id uuid.UUID,
	verb audit.AuditAction, diff map[string][2]any, now time.Time) audit.Entry {
	obj := audit.JsonObject{}
	for field, ba := range diff {
		raw, err := json.Marshal(map[string]any{"before": ba[0], "after": ba[1]})
		if err == nil {
			obj[field] = raw
		}
	}
	entry := audit.Entry{
		TenantID:   tenant,
		Entity:     entity,
		RecordID:   id,
		Action:     verb,
		Diff:       obj,
		OccurredAt: now,
	}
	if actor != uuid.Nil {
		entry.ActorUserID = &actor
	}
	return entry
}

// Dedupe is in without blanks and repeats, in order.
func Dedupe(in []string) []string {
	out := make([]string, 0, len(in))
	for _, s := range in {
		s = strings.TrimSpace(s)
		if s != "" && !slices.Contains(out, s) {
			out = append(out, s)
		}
	}
	return out
}

// FormatTime is t as the API shows a moment ("" for none).
func FormatTime(t *time.Time) string {
	if t == nil {
		return ""
	}
	return t.UTC().Format(time.RFC3339Nano)
}

// NamedID is a stable id for something an audit entry is about that has no uuid of its own (a
// configuration key, the policy set of one entity): the same name always gives the same id, so its
// history reads as one record's.
func NamedID(kind, name string) uuid.UUID {
	return uuid.NewSHA1(uuid.NameSpaceURL, []byte(kind+":"+name))
}

// CallerOf is the Caller for a request context whose tenant claim is a uuid.
func CallerOf(rc *permission.RequestContext) (Caller, error) {
	tenant, err := uuid.Parse(rc.TenantID)
	if err != nil {
		return Caller{}, err
	}
	self, _ := uuid.Parse(rc.UserID)
	return Caller{
		RC:     rc,
		Tenant: tenant,
		Self:   self,
	}, nil
}
