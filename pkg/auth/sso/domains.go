package sso

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"
)

// VerifyRecordPrefix is the label a domain's ownership record lives under:
// `_metap-verify.<domain>` with the domain's token as a TXT value.
const VerifyRecordPrefix = "_metap-verify."

// ErrDomainClaimed: another tenant already proved it owns the domain.
var ErrDomainClaimed = errors.New("another workspace has already verified this domain")

// SSODomain is one domain a tenant named, and whether it has proved it owns it.
type SSODomain struct {
	Domain     string
	Token      string
	VerifiedAt *time.Time
}

// VerifyHost is the DNS name to publish the token under.
func (d SSODomain) VerifyHost() string { return VerifyRecordPrefix + d.Domain }

// SyncDomains makes the domains the connection owns match domains: a new one gets a pending row with a
// fresh token, one another connection owned moves to this one with its proof (the settings API from
// before connections saves one protocol at a time, both naming the same domains), and one no longer
// named stays proved but owned by nobody.
func SyncDomains(ctx context.Context, db DBTX, connection uuid.UUID, domains []string) error {
	keep := make([]string, 0, len(domains))
	for _, d := range domains {
		d = strings.ToLower(strings.TrimSpace(d))
		if d == "" {
			continue
		}
		keep = append(keep, d)
		if _, err := db.Exec(ctx, `INSERT INTO meta_sso_domains (domain, token, connection_id)
			VALUES ($1, $2, $3)
			ON CONFLICT (domain) DO UPDATE SET connection_id = EXCLUDED.connection_id`,
			d, generateRandomToken(), connection); err != nil {
			return err
		}
	}
	_, err := db.Exec(ctx, `UPDATE meta_sso_domains SET connection_id = NULL
		WHERE connection_id = $1 AND NOT (domain = ANY($2))`, connection, keep)
	return err
}

// DomainsOf lists the domains the connections own, oldest first.
func DomainsOf(ctx context.Context, db DBTX, connections ...uuid.UUID) ([]SSODomain, error) {
	rows, err := db.Query(
		ctx,
		`SELECT domain, token, verified_at FROM meta_sso_domains
		WHERE connection_id = ANY($1) ORDER BY created_at, domain`,
		connections,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []SSODomain{}
	for rows.Next() {
		var d SSODomain
		if err := rows.Scan(&d.Domain, &d.Token, &d.VerifiedAt); err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

// MarkDomainVerified records that the domain is proved. ErrDomainClaimed when another workspace got
// there first; a domain nobody named gets (false, nil).
func MarkDomainVerified(
	ctx context.Context,
	db DBTX,
	domain string,
	now time.Time,
) (bool, error) {
	tag, err := db.Exec(
		ctx,
		`UPDATE meta_sso_domains SET verified_at = $2 WHERE domain = $1 AND verified_at IS NULL`,
		strings.ToLower(domain),
		now,
	)
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "23505" {
		return false, ErrDomainClaimed
	}
	if err != nil {
		return false, err
	}
	if tag.RowsAffected() == 0 {
		var one int
		err := db.QueryRow(ctx, `SELECT 1 FROM meta_sso_domains WHERE domain = $1`, strings.ToLower(domain)).
			Scan(&one)
		return err == nil, nil
	}
	return true, nil
}

// DomainVerifiedFor reports whether the connection owns the domain of address and has proved it: only
// then may the provider's say-so find, link or create a member with that address.
func DomainVerifiedFor(
	ctx context.Context,
	db DBTX,
	connection uuid.UUID,
	address string,
) (bool, error) {
	at := strings.LastIndex(address, "@")
	if at < 0 {
		return false, nil
	}
	var verified bool
	err := db.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM meta_sso_domains
		WHERE domain = $1 AND verified_at IS NOT NULL AND connection_id = $2)`,
		strings.ToLower(address[at+1:]), connection).Scan(&verified)
	return verified, err
}

// TXTLookup resolves a TXT record (net.Resolver.LookupTXT in production, a fake in tests).
type TXTLookup func(ctx context.Context, name string) ([]string, error)

// DomainRecordPublished reports whether d's ownership record is in DNS with the expected value. A
// record that is not found and a lookup that failed both read as "not yet": try again later. It
// asks the network only, so a caller can ask before opening the transaction that marks the domain.
func DomainRecordPublished(ctx context.Context, lookup TXTLookup, d SSODomain) bool {
	values, err := lookup(ctx, d.VerifyHost())
	if err != nil {
		return false
	}
	for _, v := range values {
		if strings.TrimSpace(v) == d.Token {
			return true
		}
	}
	return false
}
