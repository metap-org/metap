package identity

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// SessionTouchEvery is how often a busy session's last_seen_at is written.
const SessionTouchEvery = time.Minute

// Session is one sign-in of a person.
type Session struct {
	ID         uuid.UUID
	AccountID  uuid.UUID
	MemberID   uuid.UUID
	TenantID   uuid.UUID
	TenantName string
	CreatedAt  time.Time
	LastSeenAt time.Time
	ExpiresAt  time.Time
	IP         string
	UserAgent  string
	// SignInMethod is how the session was opened (the SignIn* constants); "" for sessions that
	// predate the column.
	SignInMethod string
}

// How a session was opened. password_code and password_key are a password followed by a second factor
// (an app or recovery code, a security key); passkey is a passkey alone.
const (
	SignInPassword     = "password"
	SignInPasswordCode = "password_code"
	SignInPasswordKey  = "password_key"
	SignInPasskey      = "passkey"
	SignInSSO          = "sso"
	SignInInvitation   = "invitation"
	// SignInAccount is the accounts service of the deployment.
	SignInAccount = "account"
	// SignInAccountAgain is the same, when the person had to sign in there once more for something that cannot be undone.
	SignInAccountAgain = "account_again"
)

func clip(s string, n int) string {
	s = strings.TrimSpace(s)
	if len(s) > n {
		return s[:n]
	}
	return s
}

// NewSession is the sign-in a session is created for.
type NewSession struct {
	AccountID uuid.UUID
	MemberID  uuid.UUID
	TenantID  uuid.UUID
	TTL       time.Duration
	IP        string
	UserAgent string
	// Method is how the person signed in (the SignIn* constants).
	Method string
	// MaxActive caps the account's live sessions (auth.maxConcurrentSessions): the oldest ones beyond
	// it are revoked when this one is created. 0 is no cap.
	MaxActive int
}

// CreateSession records a sign-in and returns its id (the token's "sid").
func CreateSession(
	ctx context.Context,
	db DBTX,
	s NewSession,
	now time.Time,
) (uuid.UUID, error) {
	accountID, memberID, ttl, ip, userAgent := s.AccountID, s.MemberID, s.TTL, s.IP, s.UserAgent
	var id uuid.UUID
	err := db.QueryRow(ctx, `INSERT INTO meta_sessions
		(user_id, member_id, created_at, last_seen_at, expires_at, ip, user_agent, sign_in_method)
		VALUES ($1,$2,$3,$3,$4,$5,$6,$7) RETURNING id`,
		accountID, memberID, now, now.Add(ttl), nullIfEmpty(clip(ip, 64)),
		nullIfEmpty(clip(userAgent, 300)), nullIfEmpty(clip(s.Method, 24))).
		Scan(&id)
	if err != nil || s.MaxActive <= 0 {
		return id, err
	}
	// The new session always counts first, so it is never the one revoked.
	_, err = db.Exec(ctx, `UPDATE meta_sessions SET revoked_at = $2 WHERE id IN (
		SELECT id FROM meta_sessions
		WHERE user_id = $1 AND revoked_at IS NULL AND expires_at > $2
		ORDER BY (id = $3) DESC, created_at DESC, id DESC OFFSET $4)`,
		accountID, now, id, s.MaxActive)
	return id, err
}

func nullIfEmpty(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

// CheckSessionID fails with ErrSessionRevoked when the session behind a token was revoked or no
// longer exists, and otherwise records activity (at most once per SessionTouchEvery).
func CheckSessionID(
	ctx context.Context,
	db DBTX,
	tenantID, memberID, sessionID uuid.UUID,
	now time.Time,
) error {
	var revoked *time.Time
	err := db.QueryRow(ctx, `SELECT revoked_at FROM meta_sessions WHERE id = $1 AND member_id = $2`,
		sessionID, memberID).Scan(&revoked)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrSessionRevoked
	}
	if err != nil {
		return err
	}
	if revoked != nil {
		return ErrSessionRevoked
	}
	_, err = db.Exec(
		ctx,
		`UPDATE meta_sessions SET last_seen_at = $2 WHERE id = $1 AND last_seen_at < $3`,
		sessionID,
		now,
		now.Add(-SessionTouchEvery),
	)
	return err
}

// ErrSessionEnded is ErrSessionRevoked for one session: its owner signed out, or ended it from another device.
var ErrSessionEnded = fmt.Errorf("%w: this session was ended", ErrSessionRevoked)

// CheckLogin is CheckSession and CheckSessionID in one query, as they come with every request. A session that
// was ended or is unknown fails with ErrSessionEnded.
func CheckLogin(
	ctx context.Context,
	db DBTX,
	memberID, sessionID uuid.UUID,
	issuedAt *time.Time,
	now time.Time,
) error {
	_, err := checkLogin(
		ctx,
		db,
		memberID,
		sessionID,
		issuedAt,
		now,
		loginColumns+`, 0::bigint`+loginTables,
	)
	return err
}

// CheckLoginAndVersion is CheckLogin that also reads how often the roles and policies in this database
// changed (meta_permission_version, platform migration 0107).
func CheckLoginAndVersion(
	ctx context.Context,
	db DBTX,
	memberID, sessionID uuid.UUID,
	issuedAt *time.Time,
	now time.Time,
) (int64, error) {
	return checkLogin(ctx, db, memberID, sessionID, issuedAt, now,
		loginColumns+`, coalesce((SELECT version FROM meta_permission_version), 0)`+loginTables)
}

const (
	loginColumns = `SELECT u.status, u.deleted_at, u.sessions_revoked_at, s.last_seen_at, s.revoked_at`
	loginTables  = ` FROM (SELECT $1::uuid AS member, $2::uuid AS session) t
		LEFT JOIN meta_users u ON u.id = t.member
		LEFT JOIN meta_sessions s ON s.id = t.session AND s.member_id = t.member`
)

func checkLogin(
	ctx context.Context,
	db DBTX,
	memberID, sessionID uuid.UUID,
	issuedAt *time.Time,
	now time.Time,
	sql string,
) (int64, error) {
	var (
		changes                   int64
		status                    *string
		deleted, revoked          *time.Time
		sessionSeen, sessionEnded *time.Time
	)
	err := db.QueryRow(ctx, sql, memberID, sessionID).
		Scan(&status, &deleted, &revoked, &sessionSeen, &sessionEnded, &changes)
	if err != nil {
		return 0, err
	}
	// No row in meta_users is not a person, as in CheckSession.
	if status != nil {
		if err := mayGoOn(*status, deleted, revoked, issuedAt); err != nil {
			return 0, err
		}
	}
	if sessionSeen == nil || sessionEnded != nil {
		return 0, ErrSessionEnded
	}
	if !sessionSeen.Before(now.Add(-SessionTouchEvery)) {
		return changes, nil
	}
	// The condition again: other requests of the same session may do this at the same moment.
	_, err = db.Exec(
		ctx,
		`UPDATE meta_sessions SET last_seen_at = $2 WHERE id = $1 AND last_seen_at < $3`,
		sessionID,
		now,
		now.Add(-SessionTouchEvery),
	)
	return changes, err
}

// ExtendSession moves a session's expiry when its token was renewed.
func ExtendSession(
	ctx context.Context,
	db DBTX,
	sessionID uuid.UUID,
	ttl time.Duration,
	now time.Time,
) error {
	_, err := db.Exec(
		ctx,
		`UPDATE meta_sessions SET expires_at = $2 WHERE id = $1 AND revoked_at IS NULL`,
		sessionID,
		now.Add(ttl),
	)
	return err
}

// ListSessions returns the identity's live sessions (not revoked, not past expiry), newest first.
func ListSessions(
	ctx context.Context,
	db DBTX,
	accountID uuid.UUID,
	now time.Time,
) ([]Session, error) {
	rows, err := db.Query(
		ctx,
		`SELECT s.id, s.user_id, s.member_id, '00000000-0000-0000-0000-000000000000'::uuid, '', s.created_at,
		s.last_seen_at, s.expires_at, coalesce(s.ip, ''), coalesce(s.user_agent, ''),
		coalesce(s.sign_in_method, '')
		FROM meta_sessions s
		WHERE s.user_id = $1 AND s.revoked_at IS NULL AND s.expires_at > $2
		ORDER BY s.last_seen_at DESC`,
		accountID,
		now,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Session{}
	for rows.Next() {
		var s Session
		if err := rows.Scan(
			&s.ID,
			&s.AccountID,
			&s.MemberID,
			&s.TenantID,
			&s.TenantName,
			&s.CreatedAt,
			&s.LastSeenAt,
			&s.ExpiresAt,
			&s.IP,
			&s.UserAgent,
			&s.SignInMethod,
		); err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

// SessionOpened is how and when a live session was opened, "" for none.
func SessionOpened(
	ctx context.Context,
	db DBTX,
	id string,
) (method string, at time.Time, err error) {
	err = db.QueryRow(ctx, `SELECT coalesce(sign_in_method, ''), created_at FROM meta_sessions
		WHERE id::text = $1 AND revoked_at IS NULL`, id).Scan(&method, &at)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", time.Time{}, nil
	}
	return method, at, err
}

// RevokeSession ends one of the identity's own sessions (ErrNotFound if it is not theirs or is
// already over: a person cannot probe another person's session ids).
func RevokeSession(
	ctx context.Context,
	db DBTX,
	accountID, sessionID uuid.UUID,
	now time.Time,
) error {
	tag, err := db.Exec(ctx, `UPDATE meta_sessions SET revoked_at = $3
		WHERE id = $1 AND user_id = $2 AND revoked_at IS NULL`, sessionID, accountID, now)
	return expectOne(tag, err)
}

// RevokeOtherSessions ends every live session of the identity except keep, returning how many.
func RevokeOtherSessions(
	ctx context.Context,
	db DBTX,
	accountID, keep uuid.UUID,
	now time.Time,
) (int, error) {
	tag, err := db.Exec(ctx, `UPDATE meta_sessions SET revoked_at = $3
		WHERE user_id = $1 AND id <> $2 AND revoked_at IS NULL AND expires_at > $3`, accountID, keep, now)
	return int(tag.RowsAffected()), err
}

// PurgeSessions deletes sessions that ended more than a week ago (no token of theirs can still be
// valid by then).
func PurgeSessions(ctx context.Context, db DBTX, now time.Time) error {
	_, err := db.Exec(
		ctx,
		`DELETE FROM meta_sessions WHERE expires_at < $1`,
		now.Add(-7*24*time.Hour),
	)
	return err
}
