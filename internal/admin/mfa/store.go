package mfa

import (
	"context"
	"time"

	"github.com/google/uuid"

	"github.com/metap-org/metap/pkg/auth/identity"
	"github.com/metap-org/metap/pkg/auth/webauthn"
)

// Proof is how a caller shows it is the account owner before a key is added or removed.
type Proof struct {
	Password string
	// Code is a current or recovery code; checked when the account already has a second factor.
	Code string
}

// Verifier turns the authenticator's answer into the credential to store, from the ceremony session
// kept at begin and the keys the account already has.
type Verifier func(session []byte, existing []webauthn.Credential) (webauthn.Credential, error)

// Store is where a person's second factor lives. It belongs to the person's identity (one factor for
// someone in several tenants), not to one membership. Every error is pkg/auth/identity's
// (ErrNotFound, ErrMFAAlreadyOn, ErrMFAEnrollNotRun, ErrMFANotEnrolled, ErrMFAInvalidCode,
// ErrMFALocked), which kernel.IdentityErr maps onto the platform envelope.
//
// Disable and Regenerate check a code and then act in ONE unit of work, and a wrong code must still
// be counted (it is what stops guessing): how that is done is the store's business, not the
// service's.
type Store interface {
	// AccountOf is the person behind a membership; identity.ErrNotFound when there is none.
	AccountOf(ctx context.Context, tenant, member uuid.UUID) (uuid.UUID, error)
	// Email is the person's address, the account label an authenticator app shows.
	Email(ctx context.Context, id uuid.UUID) (string, error)
	// Status says whether a confirmed factor exists and how many recovery codes are unused (0 when off).
	Status(ctx context.Context, id uuid.UUID) (on bool, codesLeft int, err error)
	// Begin starts (or restarts) enrolment and returns the secret and the otpauth URI the app scans.
	Begin(
		ctx context.Context,
		id uuid.UUID,
		account string,
		now time.Time,
	) (secret, uri string, err error)
	// Confirm checks the first code from the app, turns the factor on and returns the recovery codes.
	Confirm(ctx context.Context, id uuid.UUID, code string, now time.Time) ([]string, error)
	// Disable checks a current or recovery code and turns the factor off.
	Disable(ctx context.Context, id uuid.UUID, code string, now time.Time) error
	// Regenerate checks a current or recovery code and replaces every recovery code.
	Regenerate(ctx context.Context, id uuid.UUID, code string, now time.Time) ([]string, error)

	// Keys lists the person's security keys and passkeys.
	Keys(ctx context.Context, id uuid.UUID) ([]identity.WebAuthnKey, error)
	// SaveRegistration keeps the state of a begun registration, replacing an earlier one.
	SaveRegistration(ctx context.Context, id uuid.UUID, session []byte, now time.Time) error
	// AddKey checks proof, takes the begun registration, lets verify judge the answer and stores the
	// key, in ONE unit of work. A wrong password or code is counted. recovery holds the recovery codes
	// when this is the account's first second factor, nil otherwise.
	AddKey(
		ctx context.Context,
		id uuid.UUID,
		proof Proof,
		name string,
		verify Verifier,
		now time.Time,
	) (key identity.WebAuthnKey, recovery []string, err error)
	// RenameKey renames one of the person's keys (identity.ErrNotFound when it is not theirs).
	RenameKey(ctx context.Context, id, key uuid.UUID, name string) error
	// RemoveKey checks proof and deletes the key (and the recovery codes if no factor is left).
	RemoveKey(ctx context.Context, id, key uuid.UUID, proof Proof, now time.Time) error
}
