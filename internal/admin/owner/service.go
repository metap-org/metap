// Package owner is a tenant owner who is more than an admin, and a recovery path the tenant can see
// coming and cancel (roadmap 115 M8), plus deleting the workspace (UC-81), as an administrative slice:
// types.go, rules.go, the repository interface with its Postgres adapter, and this file. Ensure is what every other
// slice that asks "who owns this tenant" calls: the owner is assigned lazily, to the oldest active
// admin, the first time anything asks.
package owner

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/metap-org/metap/internal/admin/kernel"
	"github.com/metap-org/metap/pkg/audit"
	"github.com/metap-org/metap/pkg/auth/identity"
	"github.com/metap-org/metap/pkg/auth/mail"
	"github.com/metap-org/metap/pkg/kit/errcode"
	"github.com/metap-org/metap/pkg/tenancy"
)

// OwnerRepository is who owns a tenant and what a recovery of that ownership needs: the identity database, the
// tenant's own role table (the new owner becomes an admin there) and the tenant registry (deleting the
// workspace). Writes run on the transaction of the unit of work in ctx when there is one
// (kernel.IdentityDB), so a change and its audit entry are one transaction. Errors are identity's and
// tenancy's, which the service maps onto the envelope.
type OwnerRepository interface {
	OwnerID(ctx context.Context, tenant uuid.UUID) (uuid.UUID, error)
	SetOwner(ctx context.Context, tenant, member uuid.UUID) error
	// ActiveAdmins is the tenant's active people holding the tenant-wide admin role (service accounts
	// are not people).
	ActiveAdmins(ctx context.Context, tenant uuid.UUID) ([]identity.Member, error)
	Member(ctx context.Context, tenant, id uuid.UUID) (*identity.Member, error)
	TenantName(ctx context.Context, tenant uuid.UUID) string

	PendingRecovery(ctx context.Context, tenant uuid.UUID) (*identity.OwnerRecovery, error)
	CancelRecovery(
		ctx context.Context,
		tenant, by uuid.UUID,
		now time.Time,
	) (*identity.OwnerRecovery, error)

	// ScheduleDeletion suspends the workspace for retention and then deletes it; CancelDeletion undoes it.
	ScheduleDeletion(
		ctx context.Context,
		tenant uuid.UUID,
		now time.Time,
		retention time.Duration,
	) error
	CancelDeletion(ctx context.Context, tenant uuid.UUID, now time.Time) error
	// CancelToken is the secret a cancellation link carries, valid until expiresAt.
	CancelToken(ctx context.Context, tenant uuid.UUID, expiresAt time.Time) (string, error)

	// AccountOf is the person behind a member (one person may be a member of several tenants).
	AccountOf(ctx context.Context, tenant, member uuid.UUID) (uuid.UUID, error)
	// SessionOpened is how (identity.SignIn*) and when that session was opened.
	SessionOpened(ctx context.Context, id string) (string, time.Time, error)
	// VerifyPassword checks the current password; a wrong one counts toward the sign-in lockout.
	VerifyPassword(ctx context.Context, id uuid.UUID, password string, now time.Time) error
	MFAEnabled(ctx context.Context, id uuid.UUID) (bool, error)
	// VerifyMFA checks a second-factor code; a wrong code is counted even though the call fails.
	VerifyMFA(ctx context.Context, id uuid.UUID, code string, now time.Time) error
}

// Notifier emails a tenant's admins (mail.Mailer does). Nil sends nothing.
type Notifier interface {
	Configured() bool
	Link(path, token string) string
	SendWorkspaceDeletionNotice(ctx context.Context, n mail.WorkspaceDeletionNotice) error
}

// confirmedFor is how long somebody who signed in again may do what needs it.
const confirmedFor = 10 * time.Minute

type Service struct {
	repo    OwnerRepository
	notify  Notifier
	gate    kernel.Gate
	journal kernel.Journal
}

// New is the service over store. notify emails the tenant's admins (nil sends nothing); deps carry the
// clock, the audit sink and the caller checks.
func New(repo OwnerRepository, notify Notifier, gate kernel.Gate, journal kernel.Journal) *Service {
	return &Service{
		repo:    repo,
		notify:  notify,
		gate:    gate,
		journal: journal,
	}
}

// Ensure returns the tenant's owner, assigning the oldest active admin when none is set yet (tenants
// that predate owners, and brand-new ones, are covered the first time anything asks). uuid.Nil: no
// owner and no admin to make one.
func Ensure(ctx context.Context, s OwnerRepository, tenant uuid.UUID) (uuid.UUID, error) {
	owner, err := s.OwnerID(ctx, tenant)
	if err != nil || owner != uuid.Nil {
		return owner, err
	}
	admins, err := s.ActiveAdmins(ctx, tenant)
	if err != nil || len(admins) == 0 {
		return uuid.Nil, err
	}
	first := oldest(admins)
	if err := s.SetOwner(ctx, tenant, first.ID); err != nil {
		return uuid.Nil, err
	}
	return first.ID, nil
}

// Guard refuses an action on the owner by anyone but the owner.
func Guard(
	ctx context.Context,
	s OwnerRepository,
	c kernel.Caller,
	target uuid.UUID,
	what string,
) error {
	owner, err := Ensure(ctx, s, c.Tenant)
	if err != nil {
		return err
	}
	if owner != uuid.Nil && target == owner && c.Self != owner {
		return kernel.Err(
			http.StatusForbidden,
			errcode.OwnerProtected,
			"Only the tenant owner can "+what+" the owner.",
		)
	}
	return nil
}

func (s *Service) status(ctx context.Context, tenant uuid.UUID) (*OwnerStatus, error) {
	owner, err := Ensure(ctx, s.repo, tenant)
	if err != nil {
		return nil, err
	}
	out := &OwnerStatus{WorkspaceName: s.repo.TenantName(ctx, tenant)}
	if owner != uuid.Nil {
		out.OwnerMemberId = owner.String()
		if m, err := s.repo.Member(ctx, tenant, owner); err == nil {
			out.OwnerEmail = m.Email
		}
	}
	if r, err := s.repo.PendingRecovery(ctx, tenant); err == nil {
		out.PendingRecovery = recoveryView(r)
	} else if !errors.Is(err, identity.ErrNoRecovery) {
		return nil, err
	}
	return out, nil
}

func (s *Service) GetStatus(ctx context.Context, _ *kernel.Empty) (*OwnerStatus, error) {
	c, err := s.gate.Admin(ctx)
	if err != nil {
		return nil, err
	}
	return s.status(ctx, c.Tenant)
}

func (s *Service) Transfer(
	ctx context.Context,
	req *TransferOwnershipRequest,
) (*OwnerStatus, error) {
	c, err := s.gate.Admin(ctx)
	if err != nil {
		return nil, err
	}
	owner, err := Ensure(ctx, s.repo, c.Tenant)
	if err != nil {
		return nil, err
	}
	if owner == uuid.Nil || c.Self != owner {
		return nil, kernel.Err(
			http.StatusForbidden,
			errcode.OwnerProtected,
			"Only the tenant owner can transfer ownership.",
		)
	}
	target, err := kernel.ParseID(req.MemberId)
	if err != nil {
		return nil, err
	}
	if target == owner {
		return s.status(ctx, c.Tenant)
	}
	admins, err := s.repo.ActiveAdmins(ctx, c.Tenant)
	if err != nil {
		return nil, err
	}
	if !slices.ContainsFunc(admins, func(m identity.Member) bool { return m.ID == target }) {
		return nil, kernel.Err(
			http.StatusBadRequest,
			errcode.ValidationFailed,
			"The new owner must be an active admin of this tenant.",
		)
	}
	err = s.journal.Change(
		ctx,
		c,
		AuditEntity,
		c.Tenant,
		audit.ActionUpdate,
		func(ctx context.Context) (map[string][2]any, error) {
			return map[string][2]any{
				"owner": {owner.String(), target.String()},
			}, s.repo.SetOwner(
				ctx,
				c.Tenant,
				target,
			)
		},
	)
	if err != nil {
		return nil, storeErr(err)
	}
	return s.status(ctx, c.Tenant)
}

func (s *Service) CancelRecovery(ctx context.Context, _ *kernel.Empty) (*OwnerStatus, error) {
	c, err := s.gate.Admin(ctx)
	if err != nil {
		return nil, err
	}
	err = s.journal.Change(
		ctx,
		c,
		AuditEntity,
		c.Tenant,
		audit.ActionUpdate,
		func(ctx context.Context) (map[string][2]any, error) {
			r, err := s.repo.CancelRecovery(ctx, c.Tenant, c.Self, s.journal.Now())
			if err != nil {
				return nil, err
			}
			return map[string][2]any{
				"ownerRecovery": {"pending for " + r.NewOwnerMember.String(), "cancelled"},
			}, nil
		},
	)
	if err != nil {
		return nil, storeErr(err)
	}
	return s.status(ctx, c.Tenant)
}

// RequestWorkspaceDeletion lets the owner (and only the owner) delete the workspace (UC-81): it is
// suspended for the retention period, then deleted unless someone cancels with the link every admin is
// emailed. The caller must type the workspace's name and prove it is them: the password, and a
// second-factor code when they have one.
func (s *Service) RequestWorkspaceDeletion(
	ctx context.Context,
	req *RequestWorkspaceDeletionRequest,
) (*WorkspaceDeletion, error) {
	c, err := s.gate.Admin(ctx)
	if err != nil {
		return nil, err
	}
	owner, err := Ensure(ctx, s.repo, c.Tenant)
	if err != nil {
		return nil, err
	}
	if owner == uuid.Nil || c.Self != owner {
		return nil, kernel.Err(
			http.StatusForbidden,
			errcode.OwnerProtected,
			"Only the workspace owner can delete it.",
		)
	}
	name := s.repo.TenantName(ctx, c.Tenant)
	if strings.TrimSpace(req.ConfirmName) != name || name == "" {
		return nil, kernel.Err(
			http.StatusBadRequest,
			errcode.ValidationFailed,
			"Type the workspace's name to confirm.",
		)
	}
	// Typing the name stops a stray click; it does not stop somebody who holds the owner's session.
	// Deleting the workspace needs the owner's password (and a second-factor code, when they have one).
	if err := s.stepUp(ctx, c, req.Password, req.MfaCode); err != nil {
		return nil, err
	}
	now := s.journal.Now()
	effective := now.Add(tenancy.DefaultDeletionRetention)
	// Everything the tenant's own database has to say comes first: once the deletion is scheduled the tenant is
	// suspended, and its database may be refused from then on.
	admins, requestedBy := s.deletionRecipients(ctx, c)
	var token string
	scheduled := false
	err = s.journal.Change(
		ctx,
		c,
		AuditEntity,
		c.Tenant,
		audit.ActionUpdate,
		func(ctx context.Context) (map[string][2]any, error) {
			var err error
			if token, err = s.repo.CancelToken(ctx, c.Tenant, effective); err != nil {
				return nil, err
			}
			if err := s.repo.ScheduleDeletion(
				ctx,
				c.Tenant,
				now,
				tenancy.DefaultDeletionRetention,
			); err != nil {
				return nil, scheduleErr(err)
			}
			scheduled = true
			return map[string][2]any{"deletionRequested": {false, true}}, nil
		},
	)
	if err != nil {
		if scheduled {
			// Without a way to cancel, do not leave the workspace scheduled.
			_ = s.repo.CancelDeletion(context.WithoutCancel(ctx), c.Tenant, now)
		}
		return nil, err
	}
	link := s.cancelLink(token)
	out := &WorkspaceDeletion{EffectiveAt: kernel.FormatTime(&effective)}
	sent := s.sendDeletionNotices(ctx, admins, mail.WorkspaceDeletionNotice{
		TenantName:  name,
		RequestedBy: requestedBy,
		EffectiveAt: effective,
		CancelLink:  link,
	})
	if sent == 0 {
		out.CancelLink = link
	}
	return out, nil
}

func scheduleErr(err error) error {
	if errors.Is(err, tenancy.ErrWrongState) {
		return kernel.Err(
			http.StatusConflict,
			errcode.ValidationFailed,
			"A deletion is already scheduled for this workspace.",
		)
	}
	return kernel.TenantErr(err)
}

// stepUp asks the caller who is already signed in to prove it is them again before something that
// cannot be undone: the current password (a wrong one counts toward the sign-in lockout), and a
// second-factor code when the person has one. Somebody who came from the accounts service has no password here, so they
// sign in there again (/auth/with/accounts/start?again=1), and their new session counts for confirmedFor.
func (s *Service) stepUp(ctx context.Context, c kernel.Caller, password, mfaCode string) error {
	how, at, err := s.repo.SessionOpened(ctx, c.RC.SessionID)
	if err != nil {
		return err
	}
	switch {
	case how == identity.SignInAccountAgain && s.journal.Now().Sub(at) < confirmedFor:
		return nil
	case how == identity.SignInAccount, how == identity.SignInAccountAgain:
		return kernel.Err(http.StatusForbidden, errcode.SignInAgain,
			"Sign in again to confirm that it is you.")
	}
	id, err := s.repo.AccountOf(ctx, c.Tenant, c.Self)
	if err != nil {
		return kernel.IdentityErr(err)
	}
	if password == "" {
		return fieldRequired("password", "Enter your password to confirm.")
	}
	if err := s.repo.VerifyPassword(ctx, id, password, s.journal.Now()); err != nil {
		return stepUpErr(err)
	}
	enabled, err := s.repo.MFAEnabled(ctx, id)
	if err != nil {
		return err
	}
	if !enabled {
		return nil
	}
	if mfaCode == "" {
		return fieldRequired("mfaCode", "Enter your authentication code to confirm.")
	}
	return kernelIdentity(s.repo.VerifyMFA(ctx, id, mfaCode, s.journal.Now()))
}

func kernelIdentity(err error) error {
	if err == nil {
		return nil
	}
	return kernel.IdentityErr(err)
}

func (s *Service) cancelLink(token string) string {
	if m, ok := s.notify.(interface {
		Link(path, token string) string
	}); ok {
		return m.Link("/cancel-deletion", token)
	}
	return (*mail.Mailer)(nil).Link("/cancel-deletion", token)
}

// deletionRecipients is whom to mail about a deletion, and who asks for it. Nobody without a mailer.
func (s *Service) deletionRecipients(
	ctx context.Context,
	c kernel.Caller,
) (admins []identity.Member, requestedBy string) {
	if s.notify == nil || !s.notify.Configured() {
		return nil, ""
	}
	if m, err := s.repo.Member(ctx, c.Tenant, c.Self); err == nil {
		requestedBy = m.Email
	}
	admins, err := s.repo.ActiveAdmins(ctx, c.Tenant)
	if err != nil {
		return nil, requestedBy
	}
	return admins, requestedBy
}

// sendDeletionNotices mails every admin and returns how many mails went out.
func (s *Service) sendDeletionNotices(
	ctx context.Context,
	admins []identity.Member,
	notice mail.WorkspaceDeletionNotice,
) int {
	sent := 0
	for _, a := range admins {
		notice.To = a.Email
		if s.notify.SendWorkspaceDeletionNotice(ctx, notice) == nil {
			sent++
		}
	}
	return sent
}
