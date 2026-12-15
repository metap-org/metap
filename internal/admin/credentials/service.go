// Package credentials keeps a tenant's named credentials as an administrative slice: the row (name,
// kind, where) in meta_tenant_credentials, the value in the chosen home (kernel.CredentialManager:
// the metap database or the deployment's secret manager). Other features link to a credential by id (a
// cron webhook's `credentialId`); the value is write-only and the audit trail never holds one.
// types.go, rules.go (what a name, a value and a home may be, the wire form), the repository interface with its
// Postgres adapter, and this file.
package credentials

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/metap-org/metap/internal/admin/kernel"
	"github.com/metap-org/metap/pkg/audit"
	"github.com/metap-org/metap/pkg/kit/errcode"
	"github.com/metap-org/metap/pkg/secrets"
)

// ErrNotFound: no credential with that id in the tenant. ErrNameTaken: another credential of the
// tenant already has the name (compared case-insensitively).
var (
	ErrNotFound  = errors.New("credential not found")
	ErrNameTaken = errors.New("credential name taken")
)

// Row is a credential as stored: everything but its value, which lives in the chosen home.
type Row struct {
	ID                   uuid.UUID
	Name, Description    string
	Kind, Source         string
	Username             string
	CreatedAt, UpdatedAt time.Time
}

// CredentialRepository is the credential rows of a tenant on the shared database. Writes run on the transaction of
// the unit of work in ctx when there is one (kernel.IdentityDB), so a row and its audit entry are
// one transaction.
type CredentialRepository interface {
	Get(ctx context.Context, tenant, id uuid.UUID) (Row, error)
	// List is the tenant's credentials by name, case-insensitively.
	List(ctx context.Context, tenant uuid.UUID) ([]Row, error)
	Insert(ctx context.Context, tenant uuid.UUID, r Row, createdBy *uuid.UUID) error
	// Update writes name, description, source and username; the kind never changes.
	Update(ctx context.Context, tenant uuid.UUID, r Row) error
	Delete(ctx context.Context, tenant, id uuid.UUID) error
	// Usage maps each credential id to what of the tenant's uses it.
	Usage(ctx context.Context, tenant uuid.UUID) (map[uuid.UUID][]*CredentialUse, error)
}

type Service struct {
	repo    CredentialRepository
	manager kernel.CredentialManager
	gate    kernel.Gate
	journal kernel.Journal
}

// New is the service over store. manager keeps the values (nil: every call answers 501, the
// deployment has nowhere to put one).
func New(
	repo CredentialRepository,
	manager kernel.CredentialManager,
	gate kernel.Gate,
	journal kernel.Journal,
) *Service {
	return &Service{
		repo:    repo,
		manager: manager,
		gate:    gate,
		journal: journal,
	}
}

func (s *Service) mgr() (kernel.CredentialManager, error) {
	if s.manager == nil {
		return nil, kernel.Err(
			http.StatusNotImplemented,
			errcode.NotFound,
			"Credential storage is not available on this service.",
		)
	}
	return s.manager, nil
}

func (s *Service) get(ctx context.Context, tenant, id uuid.UUID) (Row, error) {
	r, err := s.repo.Get(ctx, tenant, id)
	if errors.Is(err, ErrNotFound) {
		return r, kernel.Err(http.StatusNotFound, errcode.NotFound, "Credential not found.")
	}
	return r, err
}

func (s *Service) view(
	ctx context.Context,
	tenant uuid.UUID,
	m kernel.CredentialManager,
) (*CredentialsView, error) {
	caps := m.Capabilities()
	out := &CredentialsView{
		DatabaseAvailable: caps.Database,
		ExternalAvailable: caps.External,
		ExternalKind:      caps.ExternalKind,
		Credentials:       []*Credential{},
	}
	list, err := s.repo.List(ctx, tenant)
	if err != nil {
		return nil, err
	}
	used, err := s.repo.Usage(ctx, tenant)
	if err != nil {
		return nil, err
	}
	for _, c := range list {
		out.Credentials = append(out.Credentials, view(c, used[c.ID]))
	}
	return out, nil
}

func (s *Service) List(ctx context.Context, _ *kernel.Empty) (*CredentialsView, error) {
	c, err := s.gate.Admin(ctx)
	if err != nil {
		return nil, err
	}
	m, err := s.mgr()
	if err != nil {
		return nil, err
	}
	return s.view(ctx, c.Tenant, m)
}

func (s *Service) Create(
	ctx context.Context,
	req *CreateCredentialRequest,
) (*CredentialsView, error) {
	c, err := s.gate.Admin(ctx)
	if err != nil {
		return nil, err
	}
	m, err := s.mgr()
	if err != nil {
		return nil, err
	}
	name, err := checkName(req.Name)
	if err != nil {
		return nil, err
	}
	if !validKind(req.Kind) {
		return nil, fieldInvalid("kind", "`kind` must be authorization or secret.")
	}
	if err := checkHome(m.Capabilities(), req.Source); err != nil {
		return nil, err
	}
	username, stored := "", req.Value
	if req.Kind == KindUserPass {
		if username, err = checkUsername(req.Username); err != nil {
			return nil, err
		}
		if err := checkValue(req.Kind, req.Value); err != nil {
			return nil, err
		}
		stored = secrets.EncodeUserPass(username, req.Value)
	} else {
		if req.Username != "" {
			return nil, fieldInvalid(
				"username",
				"Only a username and password credential has a username.",
			)
		}
		if err := checkValue(req.Kind, req.Value); err != nil {
			return nil, err
		}
	}
	row := Row{
		ID:          uuid.New(),
		Name:        name,
		Description: strings.TrimSpace(req.Description),
		Kind:        req.Kind,
		Source:      req.Source,
		Username:    username,
	}
	ref := secrets.TenantCredentialRef(c.Tenant, row.ID)
	// The value first, then the row: a failure leaves an unreferenced secret, never a credential that
	// points at nothing. The put is a network call, so it stays outside the change.
	if err := m.Put(ctx, ref, req.Source, stored); err != nil {
		return nil, kernel.Err(http.StatusConflict, errcode.Forbidden, err.Error())
	}
	err = s.journal.Change(
		ctx,
		c,
		AuditEntity,
		row.ID,
		audit.ActionCreate,
		func(ctx context.Context) (map[string][2]any, error) {
			err := s.repo.Insert(ctx, c.Tenant, row, c.SelfPtr())
			return map[string][2]any{
				"name":   {nil, name},
				"kind":   {nil, req.Kind},
				"source": {nil, req.Source},
			}, err
		},
	)
	if err != nil {
		_ = m.Remove(ctx, ref)
		if errors.Is(err, ErrNameTaken) {
			return nil, fieldInvalid("name", "A credential with this name already exists.")
		}
		return nil, err
	}
	return s.view(ctx, c.Tenant, m)
}

func (s *Service) Update(
	ctx context.Context,
	req *UpdateCredentialRequest,
) (*CredentialsView, error) {
	c, err := s.gate.Admin(ctx)
	if err != nil {
		return nil, err
	}
	m, err := s.mgr()
	if err != nil {
		return nil, err
	}
	id, err := kernel.ParseID(req.Id)
	if err != nil {
		return nil, err
	}
	cur, err := s.get(ctx, c.Tenant, id)
	if err != nil {
		return nil, err
	}
	change := credentialChange{
		cur:  cur,
		next: cur,
		diff: map[string][2]any{},
		req:  req,
	}
	if err := change.describe(m); err != nil {
		return nil, err
	}
	if err := change.secret(ctx, m, secrets.TenantCredentialRef(c.Tenant, id)); err != nil {
		return nil, err
	}
	next, diff := change.next, change.diff
	err = s.journal.Change(
		ctx,
		c,
		AuditEntity,
		id,
		audit.ActionUpdate,
		func(ctx context.Context) (map[string][2]any, error) {
			if err := s.repo.Update(ctx, c.Tenant, next); err != nil {
				return nil, err
			}
			if len(diff) == 0 {
				return nil, nil // nothing a person would call a change (a description edit): no entry
			}
			return diff, nil
		},
	)
	if err != nil {
		if errors.Is(err, ErrNameTaken) {
			return nil, fieldInvalid("name", "A credential with this name already exists.")
		}
		return nil, err
	}
	return s.view(ctx, c.Tenant, m)
}

func (s *Service) Delete(ctx context.Context, req *CredentialIdRequest) (*CredentialsView, error) {
	c, err := s.gate.Admin(ctx)
	if err != nil {
		return nil, err
	}
	m, err := s.mgr()
	if err != nil {
		return nil, err
	}
	id, err := kernel.ParseID(req.Id)
	if err != nil {
		return nil, err
	}
	cur, err := s.get(ctx, c.Tenant, id)
	if err != nil {
		return nil, err
	}
	used, err := s.repo.Usage(ctx, c.Tenant)
	if err != nil {
		return nil, err
	}
	if uses := used[id]; len(uses) > 0 {
		return nil, inUseError(uses)
	}
	if err := m.Remove(ctx, secrets.TenantCredentialRef(c.Tenant, id)); err != nil {
		return nil, kernel.Err(http.StatusConflict, errcode.Forbidden, err.Error())
	}
	err = s.journal.Change(
		ctx,
		c,
		AuditEntity,
		id,
		audit.ActionDelete,
		func(ctx context.Context) (map[string][2]any, error) {
			err := s.repo.Delete(ctx, c.Tenant, id)
			return map[string][2]any{"name": {cur.Name, nil}}, err
		},
	)
	if err != nil {
		return nil, err
	}
	return s.view(ctx, c.Tenant, m)
}

// credentialChange works out what an update request does to a credential.
type credentialChange struct {
	cur, next Row
	diff      map[string][2]any
	req       *UpdateCredentialRequest
}

// describe applies everything but the secret value: name, description, home and username.
func (u *credentialChange) describe(m kernel.CredentialManager) error {
	if u.req.Name != nil {
		name, err := checkName(*u.req.Name)
		if err != nil {
			return err
		}
		if name != u.cur.Name {
			u.diff["name"] = [2]any{u.cur.Name, name}
		}
		u.next.Name = name
	}
	if u.req.Description != nil {
		u.next.Description = strings.TrimSpace(*u.req.Description)
	}
	if err := u.move(m); err != nil {
		return err
	}
	return u.username()
}

func (u *credentialChange) move(m kernel.CredentialManager) error {
	if u.req.Source == nil || *u.req.Source == u.cur.Source {
		return nil
	}
	if err := checkHome(m.Capabilities(), *u.req.Source); err != nil {
		return err
	}
	if u.value() == "" {
		return fieldInvalid(
			"value",
			"A value is required to move a credential: it is never read back.",
		)
	}
	u.diff["source"] = [2]any{u.cur.Source, *u.req.Source}
	u.next.Source = *u.req.Source
	return nil
}

func (u *credentialChange) username() error {
	if u.req.Username == nil {
		return nil
	}
	if u.cur.Kind != KindUserPass {
		return fieldInvalid("username", "Only a username and password credential has a username.")
	}
	username, err := checkUsername(*u.req.Username)
	if err != nil {
		return err
	}
	if username != u.cur.Username {
		u.diff["username"] = [2]any{u.cur.Username, username}
		u.next.Username = username
	}
	return nil
}

func (u *credentialChange) value() string {
	if u.req.Value == nil {
		return ""
	}
	return *u.req.Value
}

// secret writes the new stored value when the value or the username changed.
func (u *credentialChange) secret(
	ctx context.Context,
	m kernel.CredentialManager,
	ref string,
) error {
	newValue := u.value()
	if newValue == "" && u.next.Username == u.cur.Username {
		return nil
	}
	stored, err := u.stored(ctx, m, ref, newValue)
	if err != nil {
		return err
	}
	if err := checkHome(m.Capabilities(), u.next.Source); err != nil {
		return err
	}
	if err := m.Put(ctx, ref, u.next.Source, stored); err != nil {
		return kernel.Err(http.StatusConflict, errcode.Forbidden, err.Error())
	}
	if _, moved := u.diff["source"]; !moved && newValue != "" {
		u.diff["value"] = [2]any{"set", "replaced"}
	}
	return nil
}

// stored is the checked value as the secret backend keeps it.
func (u *credentialChange) stored(
	ctx context.Context,
	m kernel.CredentialManager,
	ref, newValue string,
) (string, error) {
	if u.cur.Kind != KindUserPass {
		return newValue, checkValue(u.cur.Kind, newValue)
	}
	password := newValue
	if password == "" {
		// A new username keeps the stored password: read it for this alone.
		existing, err := m.Get(ctx, ref)
		_, kept, ok := secrets.DecodeUserPass(existing)
		if err != nil || !ok {
			return "", fieldInvalid(
				"value",
				"The stored password could not be read: enter the password again.",
			)
		}
		password = kept
	}
	if err := checkValue(u.cur.Kind, password); err != nil {
		return "", err
	}
	return secrets.EncodeUserPass(u.next.Username, password), nil
}
