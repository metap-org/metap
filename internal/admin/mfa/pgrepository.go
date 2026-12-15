package mfa

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/metap-org/metap/pkg/auth/identity"
	"github.com/metap-org/metap/pkg/auth/webauthn"
)

// DB is what PgMFARepository needs: queries, and transactions for the two checks that act on a code.
type DB interface {
	identity.DBTX
	Begin(ctx context.Context) (pgx.Tx, error)
}

// PgMFARepository keeps the factor in the shared identity database.
type PgMFARepository struct{ db DB }

// PgMFARepository is checked against the interface at compile time.
var _ MFARepository = (*PgMFARepository)(nil)

func NewPgMFARepository(db DB) *PgMFARepository { return &PgMFARepository{db: db} }

func (s *PgMFARepository) AccountOf(
	ctx context.Context,
	tenant, member uuid.UUID,
) (uuid.UUID, error) {
	return identity.AccountOf(ctx, s.db, tenant, member)
}

func (s *PgMFARepository) Email(ctx context.Context, id uuid.UUID) (string, error) {
	ident, err := identity.FindAccountByID(ctx, s.db, id)
	if err != nil {
		return "", err
	}
	return ident.Email, nil
}

func (s *PgMFARepository) Status(ctx context.Context, id uuid.UUID) (bool, int, error) {
	on, err := identity.MFAEnabled(ctx, s.db, id)
	if err != nil || !on {
		return false, 0, err
	}
	left, err := identity.RecoveryCodesLeft(ctx, s.db, id)
	return true, left, err
}

func (s *PgMFARepository) HasTOTP(ctx context.Context, id uuid.UUID) (bool, error) {
	f, err := identity.SecondFactorsOf(ctx, s.db, id)
	return f.TOTP, err
}

func (s *PgMFARepository) Begin(
	ctx context.Context,
	id uuid.UUID,
	account string,
	now time.Time,
) (string, string, error) {
	return identity.BeginMFAEnrollment(ctx, s.db, id, account, now)
}

func (s *PgMFARepository) Confirm(
	ctx context.Context,
	id uuid.UUID,
	code string,
	now time.Time,
) ([]string, error) {
	var codes []string
	err := s.inTx(ctx, func(db identity.DBTX) error {
		var err error
		codes, err = identity.ConfirmMFAEnrollment(ctx, db, id, code, now)
		return err
	})
	return codes, err
}

func (s *PgMFARepository) Disable(
	ctx context.Context,
	id uuid.UUID,
	code string,
	now time.Time,
) error {
	return s.inTx(ctx, func(db identity.DBTX) error {
		if err := identity.VerifyMFA(ctx, db, id, code, now); err != nil {
			return err
		}
		return identity.DisableMFA(ctx, db, id)
	})
}

func (s *PgMFARepository) Regenerate(
	ctx context.Context,
	id uuid.UUID,
	code string,
	now time.Time,
) ([]string, error) {
	var codes []string
	err := s.inTx(ctx, func(db identity.DBTX) error {
		if err := identity.VerifyMFA(ctx, db, id, code, now); err != nil {
			return err
		}
		var err error
		codes, err = identity.RegenerateRecoveryCodes(ctx, db, id)
		return err
	})
	return codes, err
}

// inTx runs fn in one transaction on the shared database. A wrong code is committed with its count:
// rolling it back would undo the very counter that stops guessing.
func (s *PgMFARepository) inTx(ctx context.Context, fn func(db identity.DBTX) error) error {
	tx, err := s.db.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if err := fn(tx); err != nil {
		if attemptCounts(err) {
			_ = tx.Commit(ctx)
		}
		return err
	}
	return tx.Commit(ctx)
}

// attemptCounts is whether a refused proof must still be committed: a wrong password, a wrong code
// and a lockout all move a counter that stops guessing.
func attemptCounts(err error) bool {
	return identity.MFAAttemptCounts(err) ||
		errors.Is(err, identity.ErrInvalidCredentials) ||
		errors.Is(err, identity.ErrLocked)
}

func (s *PgMFARepository) Keys(ctx context.Context, id uuid.UUID) ([]identity.WebAuthnKey, error) {
	return identity.WebAuthnKeys(ctx, s.db, id)
}

func (s *PgMFARepository) SaveRegistration(
	ctx context.Context,
	id uuid.UUID,
	passkey bool,
	session []byte,
	now time.Time,
) error {
	return identity.SaveRegistrationCeremony(
		ctx, s.db, id, passkey, session, now.Add(webauthn.CeremonyTTL), now,
	)
}

// prove checks the password and, when the account has a second factor, a code.
func prove(
	ctx context.Context,
	db identity.DBTX,
	id uuid.UUID,
	proof Proof,
	now time.Time,
) error {
	// An account that signs in only through SSO has no password to give: the second factor, when it
	// has one, is then the whole proof.
	has, err := identity.HasPassword(ctx, db, id)
	if err != nil {
		return err
	}
	if has {
		if err := identity.VerifyCurrentPassword(ctx, db, id, proof.Password, now); err != nil {
			return err
		}
	}
	on, err := identity.MFAEnabled(ctx, db, id)
	if err != nil || !on {
		return err
	}
	return identity.VerifyMFA(ctx, db, id, proof.Code, now)
}

func (s *PgMFARepository) AddKey(
	ctx context.Context,
	id uuid.UUID,
	proof Proof,
	name string,
	verify Verifier,
	now time.Time,
) (identity.WebAuthnKey, []string, error) {
	var (
		key      identity.WebAuthnKey
		recovery []string
	)
	err := s.inTx(ctx, func(db identity.DBTX) error {
		if err := prove(ctx, db, id, proof, now); err != nil {
			return err
		}
		session, passkey, err := identity.TakeRegistrationCeremony(ctx, db, id, now)
		if err != nil {
			return err
		}
		existing, err := identity.WebAuthnKeys(ctx, db, id)
		if err != nil {
			return err
		}
		creds := make([]webauthn.Credential, 0, len(existing))
		for _, k := range existing {
			creds = append(creds, webauthn.Credential{
				ID:             k.CredentialID,
				PublicKey:      k.PublicKey,
				SignCount:      k.SignCount,
				Transports:     k.Transports,
				AAGUID:         k.AAGUID,
				BackupEligible: k.BackupEligible,
				BackupState:    k.BackupState,
			})
		}
		c, err := verify(session, creds)
		if err != nil {
			return err
		}
		key, err = identity.AddWebAuthnKey(ctx, db, id, identity.WebAuthnKey{
			Name:           name,
			CredentialID:   c.ID,
			PublicKey:      c.PublicKey,
			SignCount:      c.SignCount,
			Transports:     c.Transports,
			AAGUID:         c.AAGUID,
			BackupEligible: c.BackupEligible,
			BackupState:    c.BackupState,
			// A passkey is one only if the authenticator also verified the person.
			Passwordless: passkey && c.UserVerified,
		}, now)
		if err != nil {
			return err
		}
		recovery, err = identity.EnsureRecoveryCodes(ctx, db, id)
		return err
	})
	return key, recovery, err
}

func (s *PgMFARepository) RenameKey(ctx context.Context, id, key uuid.UUID, name string) error {
	return identity.RenameWebAuthnKey(ctx, s.db, id, key, name)
}

func (s *PgMFARepository) RemoveKey(
	ctx context.Context,
	id, key uuid.UUID,
	proof Proof,
	now time.Time,
) error {
	return s.inTx(ctx, func(db identity.DBTX) error {
		if err := prove(ctx, db, id, proof, now); err != nil {
			return err
		}
		return identity.DeleteWebAuthnKey(ctx, db, id, key)
	})
}

func (s *PgMFARepository) SaveStepUp(
	ctx context.Context,
	id uuid.UUID,
	session []byte,
	now time.Time,
) error {
	return identity.SaveCeremony(
		ctx, s.db, id, identity.CeremonyStepUp, session, now.Add(webauthn.CeremonyTTL), now,
	)
}

func (s *PgMFARepository) FinishStepUp(
	ctx context.Context,
	id uuid.UUID,
	verify AssertionVerifier,
	now time.Time,
) (string, error) {
	var token string
	err := s.inTx(ctx, func(db identity.DBTX) error {
		session, err := identity.TakeCeremony(ctx, db, id, identity.CeremonyStepUp, now)
		if err != nil {
			return err
		}
		keys, err := identity.WebAuthnKeys(ctx, db, id)
		if err != nil {
			return err
		}
		used, err := verify(session, credentialsOf(keys))
		if err != nil {
			return err
		}
		err = identity.UseWebAuthnKey(ctx, db, id, used.ID, used.SignCount, used.BackupState, now)
		if errors.Is(err, identity.ErrStaleSignCount) {
			return webauthn.ErrCloned
		}
		if err != nil {
			return err
		}
		token, err = identity.NewStepUpProof(ctx, db, id, now)
		return err
	})
	return token, err
}
