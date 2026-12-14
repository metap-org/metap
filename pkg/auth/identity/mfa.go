package identity

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha1" //nolint:gosec // RFC 6238 TOTP is defined over HMAC-SHA1; authenticator apps expect it.
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base32"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// MFA errors. ErrMFAInvalidCode covers a wrong, replayed or already-used code alike.
var (
	ErrMFAInvalidCode = errors.New("invalid verification code")
	ErrMFALocked      = errors.New(
		"too many wrong codes: two-factor verification is locked for a while, try again later",
	)
	ErrMFAChallenge    = errors.New("this sign-in step expired, sign in again")
	ErrMFANotEnrolled  = errors.New("two-factor authentication is not set up")
	ErrMFAAlreadyOn    = errors.New("two-factor authentication is already on")
	ErrMFAEnrollNotRun = errors.New("start the setup first")
)

// MFA tunables.
const (
	totpPeriod      = 30
	totpDigits      = 6
	totpSkewSteps   = 1 // accept one step either side of now (clock drift)
	recoveryCodes   = 10
	ChallengeTTL    = 5 * time.Minute
	MaxChallengeTry = 5
	ChallengeSignIn = "signin"
	ChallengeSetup  = "setup"
	// ChallengeTenant is the proof of a passkey sign-in that still has to choose a tenant.
	ChallengeTenant  = "tenant"
	totpIssuerPrefix = "Metap"
)

func totpCode(secret []byte, step int64) string {
	var msg [8]byte
	binary.BigEndian.PutUint64(msg[:], uint64(step))
	mac := hmac.New(sha1.New, secret)
	mac.Write(msg[:])
	sum := mac.Sum(nil)
	off := sum[len(sum)-1] & 0x0f
	v := (binary.BigEndian.Uint32(sum[off:off+4]) & 0x7fffffff) % 1_000_000
	return fmt.Sprintf("%0*d", totpDigits, v)
}

func decodeSecret(s string) ([]byte, error) {
	return base32.StdEncoding.WithPadding(base32.NoPadding).DecodeString(strings.ToUpper(s))
}

// matchTOTP returns the step a code matches within the skew window and after lastUsed, or 0.
func matchTOTP(secret []byte, code string, now time.Time, lastUsed int64) int64 {
	code = strings.TrimSpace(code)
	if len(code) != totpDigits {
		return 0
	}
	cur := now.Unix() / totpPeriod
	for d := int64(-totpSkewSteps); d <= totpSkewSteps; d++ {
		step := cur + d
		if step <= lastUsed {
			continue // a code is single use: replaying one inside its window is refused
		}
		if subtle.ConstantTimeCompare([]byte(totpCode(secret, step)), []byte(code)) == 1 {
			return step
		}
	}
	return 0
}

// SecondFactors is what an account has registered as a second step of sign-in.
type SecondFactors struct {
	// TOTP: a confirmed authenticator-app factor.
	TOTP bool
	// WebAuthn: how many security keys or passkeys are registered.
	WebAuthn int
}

// Any reports whether the account has at least one second factor.
func (f SecondFactors) Any() bool { return f.TOTP || f.WebAuthn > 0 }

// SecondFactorsOf reads which second factors the account has.
func SecondFactorsOf(ctx context.Context, db DBTX, accountID uuid.UUID) (SecondFactors, error) {
	var f SecondFactors
	err := db.QueryRow(ctx, `SELECT
		EXISTS (SELECT 1 FROM meta_mfa_factors WHERE user_id = $1 AND confirmed_at IS NOT NULL),
		(SELECT count(*) FROM meta_webauthn_credentials WHERE user_id = $1)`, accountID).
		Scan(&f.TOTP, &f.WebAuthn)
	return f, err
}

// MFAEnabled reports whether the identity has a second factor of any kind: a confirmed TOTP factor or
// at least one registered security key or passkey.
func MFAEnabled(ctx context.Context, db DBTX, accountID uuid.UUID) (bool, error) {
	f, err := SecondFactorsOf(ctx, db, accountID)
	return f.Any(), err
}

// BeginMFAEnrollment creates (or restarts) an unconfirmed TOTP factor and returns the base32
// secret and the otpauth:// URI an authenticator app scans. A confirmed factor is not replaced:
// turn it off first.
func BeginMFAEnrollment(
	ctx context.Context,
	db DBTX,
	accountID uuid.UUID,
	account string,
	now time.Time,
) (secret, uri string, err error) {
	if f, err := SecondFactorsOf(ctx, db, accountID); err != nil {
		return "", "", err
	} else if f.TOTP {
		return "", "", ErrMFAAlreadyOn
	}
	raw := make([]byte, 20)
	if _, err := rand.Read(raw); err != nil {
		return "", "", err
	}
	secret = base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(raw)
	stored, err := storeMFASecret(accountID, secret)
	if err != nil {
		return "", "", err
	}
	if _, err := db.Exec(
		ctx,
		`INSERT INTO meta_mfa_factors (user_id, secret, created_at) VALUES ($1,$2,$3)
		ON CONFLICT (user_id) DO UPDATE SET secret = EXCLUDED.secret, confirmed_at = NULL, last_used_step = 0,
		created_at = EXCLUDED.created_at`,
		accountID,
		stored,
		now,
	); err != nil {
		return "", "", err
	}
	label := url.PathEscape(totpIssuerPrefix + ":" + account)
	uri = fmt.Sprintf("otpauth://totp/%s?secret=%s&issuer=%s&algorithm=SHA1&digits=%d&period=%d",
		label, secret, url.QueryEscape(totpIssuerPrefix), totpDigits, totpPeriod)
	return secret, uri, nil
}

// ConfirmMFAEnrollment checks the first code from the app, turns the factor on and returns the
// recovery codes — shown once, stored hashed.
func ConfirmMFAEnrollment(
	ctx context.Context,
	db DBTX,
	accountID uuid.UUID,
	code string,
	now time.Time,
) ([]string, error) {
	var secretText string
	var confirmed *time.Time
	err := db.QueryRow(ctx, `SELECT secret, confirmed_at FROM meta_mfa_factors WHERE user_id = $1 FOR UPDATE`, accountID).
		Scan(&secretText, &confirmed)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrMFAEnrollNotRun
	}
	if err != nil {
		return nil, err
	}
	if confirmed != nil {
		return nil, ErrMFAAlreadyOn
	}
	plainText, _, err := loadMFASecret(accountID, secretText)
	if err != nil {
		return nil, err
	}
	secret, err := decodeSecret(plainText)
	if err != nil {
		return nil, err
	}
	step := matchTOTP(secret, code, now, 0)
	if step == 0 {
		return nil, ErrMFAInvalidCode
	}
	if _, err := db.Exec(
		ctx,
		`UPDATE meta_mfa_factors SET confirmed_at = $2, last_used_step = $3 WHERE user_id = $1`,
		accountID,
		now,
		step,
	); err != nil {
		return nil, err
	}
	return EnsureRecoveryCodes(ctx, db, accountID)
}

// EnsureRecoveryCodes makes sure the account has recovery codes: when it has none yet (this is its first
// second factor) it creates a set and returns it, shown once; when it already has some (from an earlier
// factor) it returns nil and leaves them. Call it after a factor of any kind is turned on.
func EnsureRecoveryCodes(ctx context.Context, db DBTX, accountID uuid.UUID) ([]string, error) {
	var has bool
	if err := db.QueryRow(
		ctx,
		`SELECT EXISTS (SELECT 1 FROM meta_mfa_recovery_codes WHERE user_id = $1)`,
		accountID,
	).Scan(&has); err != nil {
		return nil, err
	}
	if has {
		return nil, nil
	}
	return replaceRecoveryCodes(ctx, db, accountID)
}

// PruneRecoveryCodes deletes the recovery codes of an account that no longer has any second factor:
// they only make sense next to one. Call it after a factor of any kind is removed.
func PruneRecoveryCodes(ctx context.Context, db DBTX, accountID uuid.UUID) error {
	on, err := MFAEnabled(ctx, db, accountID)
	if err != nil || on {
		return err
	}
	_, err = db.Exec(ctx, `DELETE FROM meta_mfa_recovery_codes WHERE user_id = $1`, accountID)
	return err
}

func newRecoveryCode() (string, error) {
	b := make([]byte, 6)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	s := strings.ToLower(
		base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(b),
	) // 10 chars
	return s[:5] + "-" + s[5:], nil
}

func hashRecoveryCode(code string) []byte {
	code = strings.ToLower(strings.ReplaceAll(strings.TrimSpace(code), " ", ""))
	h := sha256.Sum256([]byte(code))
	return h[:]
}

func replaceRecoveryCodes(ctx context.Context, db DBTX, accountID uuid.UUID) ([]string, error) {
	if _, err := db.Exec(
		ctx,
		`DELETE FROM meta_mfa_recovery_codes WHERE user_id = $1`,
		accountID,
	); err != nil {
		return nil, err
	}
	out := make([]string, 0, recoveryCodes)
	for i := 0; i < recoveryCodes; i++ {
		c, err := newRecoveryCode()
		if err != nil {
			return nil, err
		}
		if _, err := db.Exec(
			ctx,
			`INSERT INTO meta_mfa_recovery_codes (user_id, code_hash) VALUES ($1,$2)
			ON CONFLICT DO NOTHING`,
			accountID,
			hashRecoveryCode(c),
		); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, nil
}

// RegenerateRecoveryCodes replaces every recovery code (the caller proved a current code first).
func RegenerateRecoveryCodes(ctx context.Context, db DBTX, accountID uuid.UUID) ([]string, error) {
	if on, err := MFAEnabled(ctx, db, accountID); err != nil {
		return nil, err
	} else if !on {
		return nil, ErrMFANotEnrolled
	}
	return replaceRecoveryCodes(ctx, db, accountID)
}

// RecoveryCodesLeft counts the unused recovery codes.
func RecoveryCodesLeft(ctx context.Context, db DBTX, accountID uuid.UUID) (int, error) {
	var n int
	err := db.QueryRow(ctx, `SELECT count(*) FROM meta_mfa_recovery_codes WHERE user_id = $1 AND used_at IS NULL`, accountID).
		Scan(&n)
	return n, err
}

// Lockout: MaxMFAFailures consecutive wrong codes lock the factor for MFALockout, on every route
// that checks a code, so a six-digit code cannot be guessed by minting fresh sign-in challenges or
// from a stolen session.
const (
	MaxMFAFailures = 5
	MFALockout     = 15 * time.Minute
)

// MFAAttemptCounts reports whether err is a verification outcome the caller must still commit: the
// wrong-code counter and the lock are written in the caller's transaction, so rolling it back on a
// wrong code would undo the very count that stops guessing.
func MFAAttemptCounts(err error) bool {
	return errors.Is(err, ErrMFAInvalidCode) || errors.Is(err, ErrMFALocked)
}

// VerifyMFA accepts a current TOTP code, an unused recovery code (which it then burns) or, for an
// account with a security key, a step-up proof earned by a key assertion (NewStepUpProof; used once). A TOTP
// code is single use: the step it matched is recorded and anything at or before it is refused.
// Wrong codes are counted and lock the account's second factors (see MaxMFAFailures), whichever kind
// was tried; commit the transaction when MFAAttemptCounts(err) so the count is kept. An account with a
// security key but no authenticator app can still use a recovery code here.
func VerifyMFA(
	ctx context.Context,
	db DBTX,
	accountID uuid.UUID,
	code string,
	now time.Time,
) error {
	f, err := SecondFactorsOf(ctx, db, accountID)
	if err != nil {
		return err
	}
	if !f.Any() {
		return ErrMFANotEnrolled
	}
	// One row per account carries the count and the lock, taken first so concurrent guesses queue up.
	var lockedUntil *time.Time
	if err := db.QueryRow(ctx, `INSERT INTO meta_mfa_guard (user_id) VALUES ($1)
		ON CONFLICT (user_id) DO UPDATE SET user_id = EXCLUDED.user_id
		RETURNING locked_until`, accountID).Scan(&lockedUntil); err != nil {
		return err
	}
	if lockedUntil != nil && lockedUntil.After(now) {
		return ErrMFALocked
	}
	ok := false
	if f.TOTP {
		matched, err := verifyTOTP(ctx, db, accountID, code, now)
		if err != nil {
			return err
		}
		ok = matched
	}
	if !ok && f.WebAuthn > 0 && strings.HasPrefix(code, StepUpProofPrefix) {
		used, err := consumeStepUpProof(ctx, db, accountID, code, now)
		if err != nil {
			return err
		}
		ok = used
	}
	if !ok {
		tag, err := db.Exec(ctx, `UPDATE meta_mfa_recovery_codes SET used_at = $3
			WHERE user_id = $1 AND code_hash = $2 AND used_at IS NULL`, accountID, hashRecoveryCode(code), now)
		if err != nil {
			return err
		}
		ok = tag.RowsAffected() > 0
	}
	if ok {
		_, err := db.Exec(
			ctx,
			`UPDATE meta_mfa_guard SET failed_attempts = 0, locked_until = NULL WHERE user_id = $1`,
			accountID,
		)
		return err
	}
	if _, err := db.Exec(ctx, `UPDATE meta_mfa_guard SET
			failed_attempts = CASE WHEN failed_attempts + 1 >= $2 THEN 0 ELSE failed_attempts + 1 END,
			locked_until = CASE WHEN failed_attempts + 1 >= $2 THEN $3::timestamptz ELSE locked_until END
		WHERE user_id = $1`, accountID, MaxMFAFailures, now.Add(MFALockout)); err != nil {
		return err
	}
	return ErrMFAInvalidCode
}

// verifyTOTP checks a code against the account's confirmed TOTP factor and records the step it matched.
func verifyTOTP(
	ctx context.Context,
	db DBTX,
	accountID uuid.UUID,
	code string,
	now time.Time,
) (bool, error) {
	var secretText string
	var last int64
	err := db.QueryRow(ctx, `SELECT secret, last_used_step FROM meta_mfa_factors
		WHERE user_id = $1 AND confirmed_at IS NOT NULL FOR UPDATE`, accountID).Scan(&secretText, &last)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	plainText, wasPlain, err := loadMFASecret(accountID, secretText)
	if err != nil {
		return false, err
	}
	secret, err := decodeSecret(plainText)
	if err != nil {
		return false, err
	}
	if wasPlain && mfaSealer.Load() != nil {
		// A secret stored before sealing was turned on: seal it now, while the row is locked.
		if sealed, err := storeMFASecret(accountID, plainText); err == nil {
			if _, err := db.Exec(
				ctx,
				`UPDATE meta_mfa_factors SET secret = $2 WHERE user_id = $1`,
				accountID,
				sealed,
			); err != nil {
				return false, err
			}
		}
	}
	step := matchTOTP(secret, code, now, last)
	if step == 0 {
		return false, nil
	}
	if _, err := db.Exec(
		ctx,
		`UPDATE meta_mfa_factors SET last_used_step = $2 WHERE user_id = $1`,
		accountID,
		step,
	); err != nil {
		return false, err
	}
	return true, nil
}

// DisableMFA removes every second factor the account has (the authenticator app, the security keys and
// passkeys, the recovery codes and the wrong-code counter): the caller proved a code, or an admin reset
// the account for a locked-out person.
func DisableMFA(ctx context.Context, db DBTX, accountID uuid.UUID) error {
	for _, q := range []string{
		`DELETE FROM meta_webauthn_ceremonies WHERE user_id = $1`,
		`DELETE FROM meta_webauthn_credentials WHERE user_id = $1`,
		`DELETE FROM meta_mfa_recovery_codes WHERE user_id = $1`,
		`DELETE FROM meta_mfa_guard WHERE user_id = $1`,
		`DELETE FROM meta_mfa_factors WHERE user_id = $1`,
	} {
		if _, err := db.Exec(ctx, q, accountID); err != nil {
			return err
		}
	}
	return nil
}

// Challenge is the "password was right" proof between the two sign-in steps.
type Challenge struct {
	AccountID uuid.UUID
	TenantID  *uuid.UUID
	Purpose   string
}

func challengeHash(token string) []byte {
	h := sha256.Sum256([]byte(token))
	return h[:]
}

// CreateChallenge issues a short-lived single-use token. purpose is ChallengeSignIn (enter a code)
// or ChallengeSetup (the tenant requires MFA and the person has none yet: enrol first).
func CreateChallenge(
	ctx context.Context,
	db DBTX,
	accountID uuid.UUID,
	tenantID *uuid.UUID,
	purpose string,
	now time.Time,
) (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	token := base64.RawURLEncoding.EncodeToString(b)
	_, err := db.Exec(
		ctx,
		`INSERT INTO meta_mfa_challenges (token_hash, user_id, purpose, expires_at, created_at)
		VALUES ($1,$2,$3,$4,$5)`,
		challengeHash(token),
		accountID,
		purpose,
		now.Add(ChallengeTTL),
		now,
	)
	return token, err
}

// LookupChallenge returns a live challenge of purpose without using it up.
func LookupChallenge(
	ctx context.Context,
	db DBTX,
	token, purpose string,
	now time.Time,
) (*Challenge, error) {
	var c Challenge
	err := db.QueryRow(
		ctx,
		`SELECT user_id, NULL::uuid, purpose FROM meta_mfa_challenges
		WHERE token_hash = $1 AND purpose = $2 AND expires_at > $3 AND attempts < $4`,
		challengeHash(
			token,
		),
		purpose,
		now,
		MaxChallengeTry,
	).Scan(&c.AccountID, &c.TenantID, &c.Purpose)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrMFAChallenge
	}
	return &c, err
}

// FailChallenge counts a wrong code against the challenge; MaxChallengeTry of them kill it.
func FailChallenge(ctx context.Context, db DBTX, token string) error {
	_, err := db.Exec(
		ctx,
		`UPDATE meta_mfa_challenges SET attempts = attempts + 1 WHERE token_hash = $1`,
		challengeHash(token),
	)
	return err
}

// ConsumeChallenge uses the challenge up once the second step succeeded.
func ConsumeChallenge(ctx context.Context, db DBTX, token string) error {
	_, err := db.Exec(
		ctx,
		`DELETE FROM meta_mfa_challenges WHERE token_hash = $1`,
		challengeHash(token),
	)
	return err
}

// PurgeChallenges drops expired challenges (called opportunistically at sign-in).
func PurgeChallenges(ctx context.Context, db DBTX, now time.Time) error {
	_, err := db.Exec(ctx, `DELETE FROM meta_mfa_challenges WHERE expires_at < $1`, now)
	return err
}

// FindAccountByID returns the identity, or ErrNotFound.
func FindAccountByID(ctx context.Context, db DBTX, id uuid.UUID) (*Account, error) {
	var ident Account
	err := db.QueryRow(ctx, `SELECT id, email, status, NULL::uuid FROM meta_users WHERE id = $1`, id).
		Scan(&ident.ID, &ident.Email, &ident.Status, &ident.LastTenantID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	return &ident, err
}

// TOTPAt returns the code an authenticator app shows for the base32 secret at time at. Tests and
// operator tooling use it to act as the app.
func TOTPAt(secret string, at time.Time) (string, error) {
	raw, err := decodeSecret(secret)
	if err != nil {
		return "", err
	}
	return totpCode(raw, at.Unix()/totpPeriod), nil
}

// SecretSealer seals the TOTP secret kept in meta_mfa_factors. backend.Keyring is one.
type SecretSealer interface {
	Seal(ref string, plaintext []byte) (string, error)
	Open(ref, sealed string) ([]byte, error)
}

const sealedMFAPrefix = "v1:"

var mfaSealer atomic.Pointer[SecretSealer]

// UseMFASecretSealer makes new TOTP secrets be stored sealed (AES-256-GCM, bound to the account).
// Call it once at start; nil goes back to plain text. A plain secret already stored keeps
// working and is sealed the next time its owner signs in with a code.
func UseMFASecretSealer(s SecretSealer) {
	if s == nil {
		mfaSealer.Store(nil)
		return
	}
	mfaSealer.Store(&s)
}

func mfaRef(accountID uuid.UUID) string { return "mfa:" + accountID.String() }

// storeMFASecret is the column value for a base32 secret.
func storeMFASecret(accountID uuid.UUID, secret string) (string, error) {
	p := mfaSealer.Load()
	if p == nil {
		return secret, nil
	}
	return (*p).Seal(mfaRef(accountID), []byte(secret))
}

// loadMFASecret is the base32 secret behind a column value, and whether it was plain text.
func loadMFASecret(accountID uuid.UUID, stored string) (secret string, plain bool, err error) {
	if !strings.HasPrefix(stored, sealedMFAPrefix) {
		return stored, true, nil
	}
	p := mfaSealer.Load()
	if p == nil {
		return "", false, errors.New(
			"the second factor is sealed but no SECRETS_ENCRYPTION_KEYS is set",
		)
	}
	raw, err := (*p).Open(mfaRef(accountID), stored)
	if err != nil {
		return "", false, err
	}
	return string(raw), false, nil
}
