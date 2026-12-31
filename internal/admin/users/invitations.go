// Inviting people and re-sending the link.

package users

import (
	"context"
	"errors"
	"log/slog"
	"net/http"

	"github.com/google/uuid"

	"github.com/metap-org/metap/internal/admin/kernel"
	"github.com/metap-org/metap/pkg/audit"
	"github.com/metap-org/metap/pkg/auth/identity"
	"github.com/metap-org/metap/pkg/auth/mail"
	"github.com/metap-org/metap/pkg/kit/errcode"
	"github.com/metap-org/metap/pkg/kit/standard"
)

// Invite adds someone as an invited member and emails them a link; accepting it (REST
// /auth/invitations/accept, which sets the session cookie) activates them.
func (s *Service) Invite(ctx context.Context, req *InviteUserRequest) (*InviteUserResponse, error) {
	c, err := s.gate.AdminDurable(ctx)
	if err != nil {
		return nil, err
	}
	roles := kernel.Dedupe(req.Roles)
	if err := s.checkRoles(ctx, c.Tenant, roles); err != nil {
		return nil, err
	}
	m, err := s.addInvited(ctx, c, req.Email, req.DisplayName, roles)
	if err != nil {
		return nil, err
	}
	if len(roles) > 0 {
		if err := s.repo.Grant(ctx, c.Tenant, m.ID, roles, c.SelfPtr()); err != nil {
			s.undoMember(ctx, c, m, reasonRolesFailed)
			return nil, err
		}
	}
	resp, err := s.issueInvitation(ctx, c, m.ID)
	if err != nil {
		s.undoMember(ctx, c, m, "the invitation could not be issued")
		return nil, err
	}
	return resp, nil
}

// addInvited adds someone who has yet to join. The membership and its entry are one change. The roles
// (the tenant's own database) and the link come after it; if either fails the caller undoes the member,
// and the trail says so.
func (s *Service) addInvited(
	ctx context.Context,
	c kernel.Caller,
	email, displayName string,
	roles []string,
) (*identity.Member, error) {
	var m *identity.Member
	err := s.journal.ChangeNew(
		ctx,
		c,
		AuditEntity,
		audit.ActionCreate,
		func(ctx context.Context) (uuid.UUID, map[string][2]any, error) {
			var err error
			if m, _, err = s.repo.Add(ctx, identity.NewMember{
				TenantID:    c.Tenant,
				Email:       email,
				DisplayName: displayName,
				InvitedBy:   c.SelfPtr(),
				Status:      identity.StatusInvited,
			}); err != nil {
				return uuid.Nil, nil, kernel.IdentityErr(err)
			}
			return m.ID, map[string][2]any{
				"email": {nil, m.Email}, "displayName": {nil, m.DisplayName}, "roles": {nil, roles},
				"status": {nil, identity.StatusInvited},
			}, nil
		},
	)
	return m, err
}

// undoMember removes a member this request just added, in the trail too (the entry of its creation
// stays, as it was written when the membership was). A failed undo is logged: nothing else can act on it.
func (s *Service) undoMember(ctx context.Context, c kernel.Caller, m *identity.Member, why string) {
	err := s.journal.Change(
		ctx,
		c,
		AuditEntity,
		m.ID,
		audit.ActionDelete,
		func(ctx context.Context) (map[string][2]any, error) {
			return map[string][2]any{
					"email":       {m.Email, nil},
					"displayName": {m.DisplayName, nil},
					"undone":      {nil, why},
				},
				s.repo.Remove(
					ctx,
					c.Tenant,
					m.ID,
					s.journal.Now(),
				)
		},
	)
	if err != nil {
		slog.ErrorContext(
			ctx,
			"could not undo a member this request added",
			"member_id",
			m.ID,
			standard.LogError,
			err,
		)
	}
}

func (s *Service) ResendInvitation(
	ctx context.Context,
	req *UserIdRequest,
) (*InviteUserResponse, error) {
	c, err := s.gate.AdminDurable(ctx)
	if err != nil {
		return nil, err
	}
	id, err := kernel.ParseID(req.Id)
	if err != nil {
		return nil, err
	}
	m, err := s.invitee(ctx, c, id)
	if err != nil {
		return nil, err
	}
	var link newLink
	// The new link (which replaces the old one) and its entry are one change; the email follows it.
	err = s.journal.Change(
		ctx,
		c,
		AuditEntity,
		id,
		audit.ActionUpdate,
		func(ctx context.Context) (map[string][2]any, error) {
			var err error
			link, err = s.newInvitation(ctx, c, m)
			return map[string][2]any{"invitation": {nil, "resent"}}, err
		},
	)
	if err != nil {
		return nil, err
	}
	return s.sendInvitation(ctx, c, m, link)
}

// issueInvitation creates a fresh link for invited member id and emails it. A relay failure is not an
// error: the invitation stands and the link comes back for the admin to pass on.
func (s *Service) issueInvitation(
	ctx context.Context,
	c kernel.Caller,
	id uuid.UUID,
) (*InviteUserResponse, error) {
	m, err := s.invitee(ctx, c, id)
	if err != nil {
		return nil, err
	}
	link, err := s.newInvitation(ctx, c, m)
	if err != nil {
		return nil, err
	}
	return s.sendInvitation(ctx, c, m, link)
}

// invitee is the member id, who must still be waiting to join.
func (s *Service) invitee(
	ctx context.Context,
	c kernel.Caller,
	id uuid.UUID,
) (*identity.Member, error) {
	m, err := s.repo.Member(ctx, c.Tenant, id)
	if err != nil {
		return nil, kernel.IdentityErr(err)
	}
	if m.Status != identity.StatusInvited {
		return nil, kernel.Err(
			http.StatusConflict,
			errcode.AlreadyMember,
			"This person has already joined the tenant.",
		)
	}
	return m, nil
}

type newLink struct {
	token      string
	inv        *identity.Invitation
	newAccount bool
}

func (s *Service) newInvitation(
	ctx context.Context,
	c kernel.Caller,
	m *identity.Member,
) (newLink, error) {
	token, inv, newAccount, err := s.repo.NewInvitation(
		ctx,
		c.Tenant,
		m,
		c.SelfPtr(),
		s.journal.Now(),
		s.limitsOf(c),
	)
	return newLink{
		token:      token,
		inv:        inv,
		newAccount: newAccount,
	}, kernel.IdentityErr(err)
}

// sendInvitation emails the link. It talks to the mail relay, so it runs outside any transaction.
func (s *Service) sendInvitation(
	ctx context.Context,
	c kernel.Caller,
	m *identity.Member,
	issued newLink,
) (*InviteUserResponse, error) {
	token, inv, newAccount := issued.token, issued.inv, issued.newAccount
	// Without a mailer the link is relative: the portal resolves it.
	link := (*mail.Mailer)(nil).Link("/accept-invite", token)
	var sendErr error = mail.ErrNotConfigured
	if s.notify != nil {
		link = mail.LinkAt(ctx, s.notify, "/accept-invite", token)
		sendErr = s.notify.SendInvitation(ctx, mail.Invitation{
			To:          m.Email,
			TenantName:  inv.TenantName,
			InviterName: s.repo.InviterName(ctx, c),
			Link:        link,
			ExpiresAt:   inv.ExpiresAt,
			NewAccount:  newAccount,
		})
	}
	if sendErr != nil && !errors.Is(sendErr, mail.ErrNotConfigured) {
		slog.WarnContext(
			ctx,
			"invitation email not sent",
			"member_id",
			m.ID,
			standard.LogError,
			sendErr,
		)
	}
	u, err := s.userOr(ctx, c.Tenant, m.ID)
	if err != nil {
		return nil, err
	}
	resp := &InviteUserResponse{
		User:      u,
		ExpiresAt: kernel.FormatTime(&inv.ExpiresAt),
		EmailSent: sendErr == nil,
	}
	if sendErr != nil {
		resp.AcceptUrl = link
	}
	return resp, nil
}
