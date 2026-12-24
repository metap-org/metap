package credentials

import (
	"context"
	"errors"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/metap-org/metap/internal/admin/kernel"
	"github.com/metap-org/metap/pkg/jobs/cron"
)

// PgCredentialRepository keeps credential rows in meta_tenant_credentials.
type PgCredentialRepository struct{ dbs kernel.Databases }

// PgCredentialRepository is checked against the interface at compile time.
var _ CredentialRepository = (*PgCredentialRepository)(nil)

func NewPgCredentialRepository(dbs kernel.Databases) *PgCredentialRepository {
	return &PgCredentialRepository{dbs: dbs}
}

const columns = `id, name, description, kind, source, username, created_at, updated_at`

func scan(row pgx.Row) (Row, error) {
	var c Row
	err := row.Scan(
		&c.ID,
		&c.Name,
		&c.Description,
		&c.Kind,
		&c.Source,
		&c.Username,
		&c.CreatedAt,
		&c.UpdatedAt,
	)
	return c, err
}

func nameTaken(err error) error {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "23505" {
		return ErrNameTaken
	}
	return err
}

func (s *PgCredentialRepository) Get(ctx context.Context, tenant, id uuid.UUID) (Row, error) {
	c, err := scan(s.dbs.DB().QueryRow(ctx,
		`SELECT `+columns+` FROM meta_tenant_credentials WHERE id = $1`, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return c, ErrNotFound
	}
	return c, err
}

func (s *PgCredentialRepository) List(ctx context.Context, tenant uuid.UUID) ([]Row, error) {
	rows, err := s.dbs.DB().Query(ctx,
		`SELECT `+columns+` FROM meta_tenant_credentials ORDER BY lower(name)`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var list []Row
	for rows.Next() {
		c, err := scan(rows)
		if err != nil {
			return nil, err
		}
		list = append(list, c)
	}
	return list, rows.Err()
}

func (s *PgCredentialRepository) Insert(
	ctx context.Context,
	tenant uuid.UUID,
	r Row,
	createdBy *uuid.UUID,
) error {
	_, err := s.dbs.DB().
		Exec(ctx, `INSERT INTO meta_tenant_credentials (id, name, description, kind, source, username, created_by)
		VALUES ($1, $2, $3, $4, $5, $6, $7)`, r.ID, r.Name, r.Description, r.Kind, r.Source, r.Username, createdBy)
	return nameTaken(err)
}

func (s *PgCredentialRepository) Update(ctx context.Context, tenant uuid.UUID, r Row) error {
	_, err := s.dbs.DB().Exec(ctx, `UPDATE meta_tenant_credentials
		SET name = $2, description = $3, source = $4, username = $5, updated_at = now() WHERE id = $1`,
		r.ID, r.Name, r.Description, r.Source, r.Username)
	return nameTaken(err)
}

func (s *PgCredentialRepository) Delete(ctx context.Context, tenant, id uuid.UUID) error {
	_, err := s.dbs.DB().Exec(ctx, `DELETE FROM meta_tenant_credentials WHERE id = $1`, id)
	return err
}

func (s *PgCredentialRepository) Usage(
	ctx context.Context,
	tenant uuid.UUID,
) (map[uuid.UUID][]*CredentialUse, error) {
	jobs, err := cron.ListJobs(ctx, s.dbs.Router.SharedPool(), tenant)
	if err != nil {
		return nil, err
	}
	used := map[uuid.UUID][]*CredentialUse{}
	for _, job := range jobs {
		for _, id := range cron.ReferencedCredentials(job.TargetType, job.TargetConfig) {
			used[id] = append(used[id], &CredentialUse{
				Kind: "cronJob",
				Id:   job.ID.String(),
				Name: job.Name,
			})
		}
	}
	return used, nil
}
