// Package trail is the tenant admin's view of the audit trail (roadmap 115 M9) as an administrative
// slice: searching it and verifying its hash chain. The trail itself is written elsewhere (pkg/audit,
// and every administrative change); this slice only reads. types.go, rules.go (turning filters into
// a query, paging, the wire form), the repository interface (the read port, audit.Store satisfies it) and this file.
package trail

import (
	"context"
	"net/http"
	"time"

	"github.com/google/uuid"

	"github.com/metap-org/metap/internal/access"
	"github.com/metap-org/metap/internal/admin/kernel"
	"github.com/metap-org/metap/pkg/audit"
	"github.com/metap-org/metap/pkg/kit/errcode"
)

// TrailRepository is the read side of the audit trail the service needs; audit.Store (PostgresStore in
// production) is one. nil means no trail is kept, and the service answers "nothing found" and "the
// chain is fine".
type TrailRepository interface {
	Search(ctx context.Context, tenant uuid.UUID, q audit.SearchQuery) ([]audit.Row, error)
	VerifyChain(ctx context.Context, tenant uuid.UUID) (audit.ChainReport, error)
}

// archivedTrail is a repository whose old entries can be elsewhere.
type archivedTrail interface {
	ArchivedBefore(ctx context.Context, tenant uuid.UUID) (*time.Time, error)
}

type Service struct{ repo TrailRepository }

// New is the service over store (nil: no trail is kept).
func New(repo TrailRepository) *Service { return &Service{repo: repo} }

// Search is one page of the caller's tenant's trail, newest first.
func (s *Service) Search(
	ctx context.Context,
	req *SearchAuditRequest,
) (*SearchAuditResponse, error) {
	c, err := kernel.At(ctx, access.Admin)
	if err != nil {
		return nil, err
	}
	if s.repo == nil {
		return &SearchAuditResponse{}, nil
	}
	q, bad := SearchFromRequest(req)
	if bad != "" {
		code := errcode.ValidationFailed
		if bad == invalidCursor {
			code = errcode.InvalidCursor
		}
		return nil, kernel.Err(http.StatusBadRequest, code, bad)
	}
	q.Limit = pageSize(q.Limit)
	rows, err := s.repo.Search(ctx, c.Tenant, q)
	if err != nil {
		return nil, err
	}
	rows, next := page(rows, q.Limit)
	resp := &SearchAuditResponse{NextCursor: next}
	if old, ok := s.repo.(archivedTrail); ok && next == "" {
		at, err := old.ArchivedBefore(ctx, c.Tenant)
		if err != nil {
			return nil, err
		}
		if at != nil {
			resp.ArchivedBefore = at.UTC().Format(time.RFC3339)
		}
	}
	for _, r := range rows {
		resp.Entries = append(resp.Entries, View(r))
	}
	return resp, nil
}

// Verify walks the tenant's hash chain and reports the first link that does not hold.
func (s *Service) Verify(ctx context.Context) (*AuditChainReport, error) {
	c, err := kernel.At(ctx, access.Admin)
	if err != nil {
		return nil, err
	}
	if s.repo == nil {
		return &AuditChainReport{Ok: true}, nil
	}
	rep, err := s.repo.VerifyChain(ctx, c.Tenant)
	if err != nil {
		return nil, err
	}
	return &AuditChainReport{
		Ok:        rep.OK,
		Checked:   rep.Checked,
		Archived:  rep.Archived,
		BrokenSeq: rep.BrokenSeq,
		Reason:    rep.Reason,
		HeadSeq:   rep.HeadSeq,
		HeadHash:  rep.HeadHash,
	}, nil
}
