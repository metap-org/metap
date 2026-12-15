package identity

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// MaxWebAuthnKeys is how many security keys or passkeys one account may register.
const MaxWebAuthnKeys = 10

var (
	// ErrWebAuthnLimit: the account already has MaxWebAuthnKeys keys.
	ErrWebAuthnLimit = errors.New("too many security keys are registered")
	// ErrWebAuthnDuplicate: this authenticator credential is already registered (by anyone).
	ErrWebAuthnDuplicate = errors.New("this security key is already registered")
	// ErrWebAuthnCeremony: no begun registration or sign-in is waiting (never begun, already used,
	// or older than the ceremony lifetime).
	ErrWebAuthnCeremony = errors.New("start the security key setup first")
	// ErrStaleSignCount: the key's signature counter did not move past the stored one (a copied key, or
	// two sign-ins with the same key racing); the sign-in is refused like a cloned key.
	ErrStaleSignCount = errors.New("the key's signature counter did not advance")
)

// MaxAnonymousCeremonies is how many sign-ins that began before anyone was known may wait at once;
// beginning one more drops the oldest, so a flood of begun sign-ins delays people, never locks them out.
const MaxAnonymousCeremonies = 10000

// WebAuthnKey is one registered security key or passkey as the database keeps it.
type WebAuthnKey struct {
	ID             uuid.UUID
	Name           string
	CredentialID   []byte
	PublicKey      []byte
	SignCount      uint32
	Transports     []string
	AAGUID         []byte
	BackupEligible bool
	BackupState    bool
	// Passwordless: registered through the passkey flow with the person verified, so it may sign
	// someone in without a password (roadmap 131). Other keys are a second factor only.
	Passwordless bool
	CreatedAt    time.Time
	LastUsedAt   *time.Time
}

// CeremonyKind says what a stored ceremony was begun for.
const (
	CeremonyRegister = "register"
	CeremonyLogin    = "login"
	// CeremonyPasskey is a registration begun as a passkey (resident key and user verification required).
	CeremonyPasskey = "passkey"
	// CeremonyStepUp is an assertion begun by a signed-in person to confirm a sensitive action;
	// CeremonyProof holds the one-use proof it earns (see NewStepUpProof).
	CeremonyStepUp = "stepup"
	CeremonyProof  = "proof"
)

// StepUpProofPrefix starts every step-up proof token, so VerifyMFA can tell one from a code.
const StepUpProofPrefix = "wap_"

// StepUpProofTTL is how long a proof earned by a security key assertion can be used.
const StepUpProofTTL = 2 * time.Minute

const webauthnKeyColumns = `id, name, credential_id, public_key, sign_count, transports, aaguid,
	backup_eligible, backup_state, passwordless, created_at, last_used_at`

func scanWebAuthnKey(row pgx.Row) (WebAuthnKey, error) {
	var (
		k     WebAuthnKey
		count int64
	)
	err := row.Scan(&k.ID, &k.Name, &k.CredentialID, &k.PublicKey, &count, &k.Transports,
		&k.AAGUID, &k.BackupEligible, &k.BackupState, &k.Passwordless, &k.CreatedAt,
		&k.LastUsedAt)
	k.SignCount = uint32(count)
	return k, err
}

// WebAuthnKeys lists the account's keys, oldest first.
func WebAuthnKeys(ctx context.Context, db DBTX, accountID uuid.UUID) ([]WebAuthnKey, error) {
	rows, err := db.Query(ctx, `SELECT `+webauthnKeyColumns+` FROM meta_webauthn_credentials
		WHERE user_id = $1 ORDER BY created_at, id`, accountID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []WebAuthnKey
	for rows.Next() {
		k, err := scanWebAuthnKey(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, k)
	}
	return out, rows.Err()
}

// AddWebAuthnKey stores a verified credential under name. ErrWebAuthnLimit past MaxWebAuthnKeys,
// ErrWebAuthnDuplicate when the credential id exists. The count is taken under a lock on the account's
// row so two registrations cannot both pass it.
func AddWebAuthnKey(
	ctx context.Context,
	db DBTX,
	accountID uuid.UUID,
	k WebAuthnKey,
	now time.Time,
) (WebAuthnKey, error) {
	if _, err := db.Exec(
		ctx,
		`SELECT 1 FROM meta_users WHERE id = $1 FOR UPDATE`,
		accountID,
	); err != nil {
		return WebAuthnKey{}, err
	}
	var n int
	if err := db.QueryRow(ctx, `SELECT count(*) FROM meta_webauthn_credentials WHERE user_id = $1`, accountID).
		Scan(&n); err != nil {
		return WebAuthnKey{}, err
	}
	if n >= MaxWebAuthnKeys {
		return WebAuthnKey{}, ErrWebAuthnLimit
	}
	transports := k.Transports
	if transports == nil {
		transports = []string{}
	}
	out, err := scanWebAuthnKey(db.QueryRow(ctx, `INSERT INTO meta_webauthn_credentials
		(user_id, credential_id, public_key, sign_count, transports, aaguid, backup_eligible,
		 backup_state, name, created_at, passwordless)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11)
		RETURNING `+webauthnKeyColumns,
		accountID, k.CredentialID, k.PublicKey, int64(k.SignCount), transports, k.AAGUID,
		k.BackupEligible, k.BackupState, strings.TrimSpace(k.Name), now, k.Passwordless))
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "23505" {
		return WebAuthnKey{}, ErrWebAuthnDuplicate
	}
	return out, err
}

// RenameWebAuthnKey renames one of the account's keys; ErrNotFound when it is not theirs.
func RenameWebAuthnKey(
	ctx context.Context,
	db DBTX,
	accountID, keyID uuid.UUID,
	name string,
) error {
	return expectOne(db.Exec(ctx, `UPDATE meta_webauthn_credentials SET name = $3
		WHERE id = $2 AND user_id = $1`, accountID, keyID, strings.TrimSpace(name)))
}

// DeleteWebAuthnKey removes one of the account's keys (ErrNotFound when it is not theirs) and, when
// that was its last second factor, its recovery codes.
func DeleteWebAuthnKey(ctx context.Context, db DBTX, accountID, keyID uuid.UUID) error {
	if err := expectOne(db.Exec(ctx, `DELETE FROM meta_webauthn_credentials
		WHERE id = $2 AND user_id = $1`, accountID, keyID)); err != nil {
		return err
	}
	return PruneRecoveryCodes(ctx, db, accountID)
}

// SaveCeremony keeps the state of a begun ceremony. An account has at most one of each kind waiting:
// beginning again replaces the earlier one. Expired ceremonies of every account are swept on the way.
func SaveCeremony(
	ctx context.Context,
	db DBTX,
	accountID uuid.UUID,
	kind string,
	session []byte,
	expires, now time.Time,
) error {
	if !json.Valid(session) {
		return errors.New("identity: a ceremony session must be JSON")
	}
	if _, err := db.Exec(ctx, `DELETE FROM meta_webauthn_ceremonies
		WHERE expires_at <= $1 OR (user_id = $2 AND kind = $3)`, now, accountID, kind); err != nil {
		return err
	}
	_, err := db.Exec(ctx, `INSERT INTO meta_webauthn_ceremonies
		(user_id, kind, session_data, expires_at, created_at) VALUES ($1, $2, $3, $4, $5)`,
		accountID, kind, session, expires, now)
	return err
}

// TakeCeremony returns and deletes the account's waiting ceremony of kind: it can be finished once.
// ErrWebAuthnCeremony when there is none or it has expired.
func TakeCeremony(
	ctx context.Context,
	db DBTX,
	accountID uuid.UUID,
	kind string,
	now time.Time,
) ([]byte, error) {
	var (
		session []byte
		expires time.Time
	)
	err := db.QueryRow(ctx, `DELETE FROM meta_webauthn_ceremonies
		WHERE user_id = $1 AND kind = $2 RETURNING session_data, expires_at`, accountID, kind).
		Scan(&session, &expires)
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && !expires.After(now)) {
		return nil, ErrWebAuthnCeremony
	}
	if err != nil {
		return nil, err
	}
	return session, nil
}

// UseWebAuthnKey records a successful sign-in with a key: the signature counter and backup state the
// authenticator reported, and when it was used. The counter must move forward unless the authenticator
// keeps none (it reports 0): checked here in the UPDATE, so two sign-ins racing with the same counter
// cannot both pass. ErrStaleSignCount when it did not; ErrNotFound when the credential is not the
// account's.
func UseWebAuthnKey(
	ctx context.Context,
	db DBTX,
	accountID uuid.UUID,
	credentialID []byte,
	signCount uint32,
	backupState bool,
	now time.Time,
) error {
	tag, err := db.Exec(ctx, `UPDATE meta_webauthn_credentials
		SET sign_count = $3, backup_state = $4, last_used_at = $5
		WHERE user_id = $1 AND credential_id = $2 AND ($3 = 0 OR sign_count < $3)`,
		accountID, credentialID, int64(signCount), backupState, now)
	if err != nil || tag.RowsAffected() > 0 {
		return err
	}
	var exists bool
	if err := db.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM meta_webauthn_credentials
		WHERE user_id = $1 AND credential_id = $2)`, accountID, credentialID).Scan(&exists); err != nil {
		return err
	}
	if exists {
		return ErrStaleSignCount
	}
	return ErrNotFound
}

// NewStepUpProof issues the one-use token a signed-in person earns by answering a security key assertion.
// They give it wherever a second-factor code is asked (VerifyMFA accepts it), within StepUpProofTTL. Only
// its hash is stored, and a person has at most one proof waiting.
func NewStepUpProof(
	ctx context.Context,
	db DBTX,
	accountID uuid.UUID,
	now time.Time,
) (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	token := StepUpProofPrefix + base64.RawURLEncoding.EncodeToString(b)
	session, err := json.Marshal(map[string]string{"h": proofHash(token)})
	if err != nil {
		return "", err
	}
	err = SaveCeremony(ctx, db, accountID, CeremonyProof, session, now.Add(StepUpProofTTL), now)
	return token, err
}

func proofHash(token string) string {
	h := sha256.Sum256([]byte(token))
	return hex.EncodeToString(h[:])
}

// consumeStepUpProof uses the account's proof up when token is it.
func consumeStepUpProof(
	ctx context.Context,
	db DBTX,
	accountID uuid.UUID,
	token string,
	now time.Time,
) (bool, error) {
	tag, err := db.Exec(ctx, `DELETE FROM meta_webauthn_ceremonies
		WHERE user_id = $1 AND kind = $2 AND session_data->>'h' = $3 AND expires_at > $4`,
		accountID, CeremonyProof, proofHash(token), now)
	return err == nil && tag.RowsAffected() > 0, err
}

// SaveAnonymousCeremony keeps the state of a sign-in that begun before anyone is known (a passkey
// sign-in) and returns the id the client hands back. Expired ones are swept on the way, and when
// MaxAnonymousCeremonies are already waiting the oldest go: refusing new ones instead would let anyone who
// can begin sign-ins fast enough shut passkey sign-in for everybody.
func SaveAnonymousCeremony(
	ctx context.Context,
	db DBTX,
	kind string,
	session []byte,
	expires, now time.Time,
) (uuid.UUID, error) {
	if !json.Valid(session) {
		return uuid.Nil, errors.New("identity: a ceremony session must be JSON")
	}
	if _, err := db.Exec(
		ctx,
		`DELETE FROM meta_webauthn_ceremonies WHERE expires_at <= $1`,
		now,
	); err != nil {
		return uuid.Nil, err
	}
	var waiting int
	if err := db.QueryRow(
		ctx,
		`SELECT count(*) FROM meta_webauthn_ceremonies WHERE user_id IS NULL`,
	).Scan(&waiting); err != nil {
		return uuid.Nil, err
	}
	if over := waiting - MaxAnonymousCeremonies + 1; over > 0 {
		if _, err := db.Exec(ctx, `DELETE FROM meta_webauthn_ceremonies WHERE id IN (
			SELECT id FROM meta_webauthn_ceremonies WHERE user_id IS NULL
			ORDER BY created_at, id LIMIT $1)`, over); err != nil {
			return uuid.Nil, err
		}
	}
	var id uuid.UUID
	err := db.QueryRow(ctx, `INSERT INTO meta_webauthn_ceremonies
		(user_id, kind, session_data, expires_at, created_at) VALUES (NULL, $1, $2, $3, $4)
		RETURNING id`, kind, session, expires, now).Scan(&id)
	return id, err
}

// TakeAnonymousCeremony returns and deletes the waiting anonymous ceremony id of kind: it can be
// finished once. ErrWebAuthnCeremony when there is none, it is another kind, or it has expired.
func TakeAnonymousCeremony(
	ctx context.Context,
	db DBTX,
	id uuid.UUID,
	kind string,
	now time.Time,
) ([]byte, error) {
	var (
		session []byte
		expires time.Time
	)
	err := db.QueryRow(ctx, `DELETE FROM meta_webauthn_ceremonies
		WHERE id = $1 AND kind = $2 AND user_id IS NULL RETURNING session_data, expires_at`, id, kind).
		Scan(&session, &expires)
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && !expires.After(now)) {
		return nil, ErrWebAuthnCeremony
	}
	if err != nil {
		return nil, err
	}
	return session, nil
}

// PasskeyOwner finds the passkey a sign-in assertion names: the credential id must be one registered
// as passwordless and belong to the account the user handle (the account id's bytes) names. A key
// registered only as a second factor, an unknown id, and a handle that is not the owner's all answer
// ErrNotFound, so nothing tells them apart.
func PasskeyOwner(
	ctx context.Context,
	db DBTX,
	credentialID, userHandle []byte,
) (uuid.UUID, []WebAuthnKey, error) {
	account, err := uuid.FromBytes(userHandle)
	if err != nil {
		return uuid.Nil, nil, ErrNotFound
	}
	var ok bool
	if err := db.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM meta_webauthn_credentials c
		JOIN meta_users u ON u.id = c.user_id
		WHERE c.credential_id = $1 AND c.user_id = $2 AND c.passwordless
			AND u.deleted_at IS NULL AND u.status <> $3)`, credentialID, account, StatusDisabled).
		Scan(&ok); err != nil {
		return uuid.Nil, nil, err
	}
	if !ok {
		return uuid.Nil, nil, ErrNotFound
	}
	keys, err := WebAuthnKeys(ctx, db, account)
	return account, keys, err
}

// SaveRegistrationCeremony keeps the state of a begun registration, as a passkey or as a plain key. A
// person has at most one registration waiting: beginning again replaces the earlier one whichever kind it was.
func SaveRegistrationCeremony(
	ctx context.Context,
	db DBTX,
	accountID uuid.UUID,
	passkey bool,
	session []byte,
	expires, now time.Time,
) error {
	if _, err := db.Exec(ctx, `DELETE FROM meta_webauthn_ceremonies
		WHERE user_id = $1 AND kind IN ($2, $3)`, accountID, CeremonyRegister, CeremonyPasskey); err != nil {
		return err
	}
	kind := CeremonyRegister
	if passkey {
		kind = CeremonyPasskey
	}
	return SaveCeremony(ctx, db, accountID, kind, session, expires, now)
}

// TakeRegistrationCeremony returns and deletes the person's waiting registration, and whether it was begun
// as a passkey. ErrWebAuthnCeremony when there is none or it has expired.
func TakeRegistrationCeremony(
	ctx context.Context,
	db DBTX,
	accountID uuid.UUID,
	now time.Time,
) (session []byte, passkey bool, err error) {
	var (
		kind    string
		expires time.Time
	)
	err = db.QueryRow(ctx, `DELETE FROM meta_webauthn_ceremonies
		WHERE user_id = $1 AND kind IN ($2, $3) RETURNING session_data, kind, expires_at`,
		accountID, CeremonyRegister, CeremonyPasskey).Scan(&session, &kind, &expires)
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && !expires.After(now)) {
		return nil, false, ErrWebAuthnCeremony
	}
	if err != nil {
		return nil, false, err
	}
	return session, kind == CeremonyPasskey, nil
}
