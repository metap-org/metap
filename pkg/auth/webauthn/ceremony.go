package webauthn

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"github.com/go-webauthn/webauthn/protocol"
	wa "github.com/go-webauthn/webauthn/webauthn"

	"github.com/metap-org/metap/pkg/kit/standard"
)

// Errors a caller tells apart. Everything the verification refuses (a wrong challenge, origin or RP ID, a
// bad signature, an expired session, malformed data) is ErrVerification: a caller reports one answer, so
// nothing learns which check failed. The wrapped error is only for logs.
var (
	ErrVerification      = errors.New("webauthn: verification failed")
	ErrUnknownCredential = errors.New("webauthn: the credential is not one of the account's")
	ErrCloned            = errors.New(
		"webauthn: the signature counter went backwards, the key may be cloned",
	)
	ErrNoCredentials = errors.New("webauthn: the account has no registered key")
)

// CeremonyTTL is how long a begun registration or sign-in may take to finish.
const CeremonyTTL = 5 * time.Minute

// User is the account a ceremony is for.
type User struct {
	// ID is the opaque user handle (the account id's bytes): never the email, which can change.
	ID          []byte
	Name        string
	DisplayName string
	// Credentials are the keys the account already has.
	Credentials []Credential
}

// Credential is one registered key as the database keeps it.
type Credential struct {
	ID         []byte
	PublicKey  []byte
	SignCount  uint32
	Transports []string
	AAGUID     []byte
	// BackupEligible is fixed at registration; BackupState (the key is synced to a cloud) can change.
	BackupEligible bool
	BackupState    bool
	// UserVerified is whether the authenticator checked the person (a PIN or a biometric) in the
	// ceremony this credential came from.
	UserVerified bool
}

// UserFinder says whose credential an assertion is, from the credential id and the user handle the
// authenticator returned (the account id's bytes, see User.ID). ErrUnknownCredential when it is no
// one's, or the handle does not match the credential's owner.
type UserFinder func(credentialID, userHandle []byte) (User, error)

// Ceremony is what the rest of metap asks of WebAuthn. Options and responses are the WebAuthn JSON forms
// a browser takes from and gives to navigator.credentials; a session is opaque bytes the caller stores
// between Begin and Finish and gives back once.
type Ceremony interface {
	// BeginRegistration returns the creation options, listing the account's keys as excluded so the same
	// key is not registered twice, and the session to keep.
	BeginRegistration(u User) (options, session []byte, err error)
	// FinishRegistration checks the authenticator's answer and returns the new credential to store.
	FinishRegistration(u User, session, response []byte) (Credential, error)
	// BeginLogin returns the request options allowing the account's keys (ErrNoCredentials when it has
	// none) and the session to keep.
	BeginLogin(u User) (options, session []byte, err error)
	// FinishLogin checks the assertion and returns the credential as it must now be stored: the signature
	// counter and the backup state advanced. ErrCloned when the counter did not move forward.
	FinishLogin(u User, session, response []byte) (Credential, error)
	// BeginPasskeyRegistration is BeginRegistration for a passkey: the key must be discoverable
	// (resident) and the authenticator must verify the person.
	BeginPasskeyRegistration(u User) (options, session []byte, err error)
	// BeginPasskeyLogin returns request options for a sign-in that does not know the person yet (no
	// allowed credentials, user verification required) and the session to keep.
	BeginPasskeyLogin() (options, session []byte, err error)
	// FinishPasskeyLogin checks the assertion, asking find whose credential it is. The person must
	// have been verified by the authenticator. It returns that user and the credential as it must now
	// be stored; ErrCloned when the counter did not move forward.
	FinishPasskeyLogin(find UserFinder, session, response []byte) (User, Credential, error)
}

// Ceremonies is the Ceremony over go-webauthn/webauthn.
type Ceremonies struct {
	w   *wa.WebAuthn
	cfg Config
}

var _ Ceremony = (*Ceremonies)(nil)

// New builds the relying party from cfg: no attestation (the key's make is not recorded), user
// verification preferred (the account already gave a password), keys not required to be discoverable.
func New(cfg Config) (*Ceremonies, error) {
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	timeout := wa.TimeoutConfig{
		Enforce:    true,
		Timeout:    CeremonyTTL,
		TimeoutUVD: CeremonyTTL,
	}
	w, err := wa.New(&wa.Config{
		RPID:                  cfg.RPID,
		RPDisplayName:         cfg.RPDisplayName,
		RPOrigins:             cfg.Origins,
		AttestationPreference: protocol.PreferNoAttestation,
		AuthenticatorSelection: protocol.AuthenticatorSelection{
			RequireResidentKey: protocol.ResidentKeyNotRequired(),
			ResidentKey:        protocol.ResidentKeyRequirementDiscouraged,
			UserVerification:   protocol.VerificationPreferred,
		},
		Timeouts: wa.TimeoutsConfig{
			Login:        timeout,
			Registration: timeout,
		},
	})
	if err != nil {
		return nil, fmt.Errorf("webauthn: %w", err)
	}
	return &Ceremonies{w: w, cfg: cfg}, nil
}

// At is c for the web origin of a workspace with an address of its own, which the caller has looked up. "" and
// an origin c already takes give c itself. Config.at says which RP ID its keys get. When no relying party can
// be there (http outside localhost), c stays and refuses the origin.
func At(c Ceremony, origin string) Ceremony {
	own, ok := c.(*Ceremonies)
	if !ok || origin == "" || slices.Contains(own.cfg.Origins, origin) {
		return c
	}
	there, err := New(own.cfg.at(origin))
	if err != nil {
		slog.Warn(
			"webauthn: no relying party at a workspace's address",
			"origin",
			origin,
			standard.LogError,
			err,
		)
		return c
	}
	return there
}

// libUser adapts User to the library's interface.
type libUser struct{ u User }

func (l libUser) WebAuthnID() []byte          { return l.u.ID }
func (l libUser) WebAuthnName() string        { return l.u.Name }
func (l libUser) WebAuthnDisplayName() string { return l.u.DisplayName }
func (l libUser) WebAuthnCredentials() []wa.Credential {
	out := make([]wa.Credential, 0, len(l.u.Credentials))
	for _, c := range l.u.Credentials {
		out = append(out, toLib(c))
	}
	return out
}

func toLib(c Credential) wa.Credential {
	transports := make([]protocol.AuthenticatorTransport, 0, len(c.Transports))
	for _, t := range c.Transports {
		transports = append(transports, protocol.AuthenticatorTransport(t))
	}
	return wa.Credential{
		ID:        c.ID,
		PublicKey: c.PublicKey,
		Transport: transports,
		Flags: wa.CredentialFlags{
			UserPresent:    true,
			BackupEligible: c.BackupEligible,
			BackupState:    c.BackupState,
		},
		Authenticator: wa.Authenticator{
			AAGUID:    c.AAGUID,
			SignCount: c.SignCount,
		},
	}
}

func fromLib(c *wa.Credential) Credential {
	transports := make([]string, 0, len(c.Transport))
	for _, t := range c.Transport {
		transports = append(transports, string(t))
	}
	return Credential{
		ID:             c.ID,
		PublicKey:      c.PublicKey,
		SignCount:      c.Authenticator.SignCount,
		Transports:     transports,
		AAGUID:         c.Authenticator.AAGUID,
		BackupEligible: c.Flags.BackupEligible,
		BackupState:    c.Flags.BackupState,
		UserVerified:   c.Flags.UserVerified,
	}
}

func descriptors(creds []Credential) []protocol.CredentialDescriptor {
	out := make([]protocol.CredentialDescriptor, 0, len(creds))
	for _, c := range creds {
		lib := toLib(c)
		out = append(out, lib.Descriptor())
	}
	return out
}

func (c *Ceremonies) BeginRegistration(u User) (options, session []byte, err error) {
	creation, data, err := c.w.BeginRegistration(
		libUser{u},
		wa.WithExclusions(descriptors(u.Credentials)),
	)
	if err != nil {
		return nil, nil, fmt.Errorf("webauthn: begin registration: %w", err)
	}
	return marshal(creation, data)
}

func (c *Ceremonies) BeginPasskeyRegistration(u User) (options, session []byte, err error) {
	creation, data, err := c.w.BeginRegistration(
		libUser{u},
		wa.WithExclusions(descriptors(u.Credentials)),
		wa.WithResidentKeyRequirement(protocol.ResidentKeyRequirementRequired),
		wa.WithAuthenticatorSelection(protocol.AuthenticatorSelection{
			RequireResidentKey: protocol.ResidentKeyRequired(),
			ResidentKey:        protocol.ResidentKeyRequirementRequired,
			UserVerification:   protocol.VerificationRequired,
		}),
	)
	if err != nil {
		return nil, nil, fmt.Errorf("webauthn: begin passkey registration: %w", err)
	}
	return marshal(creation, data)
}

func (c *Ceremonies) BeginPasskeyLogin() (options, session []byte, err error) {
	assertion, data, err := c.w.BeginDiscoverableLogin(
		wa.WithUserVerification(protocol.VerificationRequired),
	)
	if err != nil {
		return nil, nil, fmt.Errorf("webauthn: begin passkey login: %w", err)
	}
	return marshal(assertion, data)
}

func (c *Ceremonies) FinishPasskeyLogin(
	find UserFinder,
	session, response []byte,
) (User, Credential, error) {
	var data wa.SessionData
	if err := json.Unmarshal(session, &data); err != nil {
		return User{}, Credential{}, fmt.Errorf("%w: session: %v", ErrVerification, err)
	}
	parsed, err := protocol.ParseCredentialRequestResponseBytes(response)
	if err != nil {
		return User{}, Credential{}, fmt.Errorf("%w: %v", ErrVerification, err)
	}
	var (
		found    User
		findErr  error
		handlerd bool
	)
	handler := func(rawID, userHandle []byte) (wa.User, error) {
		handlerd = true
		found, findErr = find(rawID, userHandle)
		if findErr != nil {
			return nil, findErr
		}
		return libUser{found}, nil
	}
	_, cred, err := c.w.ValidatePasskeyLogin(handler, data, parsed)
	if handlerd && findErr != nil {
		if errors.Is(findErr, ErrUnknownCredential) {
			return User{}, Credential{}, ErrUnknownCredential
		}
		return User{}, Credential{}, findErr
	}
	if err != nil {
		return User{}, Credential{}, fmt.Errorf("%w: %v", ErrVerification, err)
	}
	if cred.Authenticator.CloneWarning {
		// found is returned so the caller can say whose key it was.
		return found, Credential{}, ErrCloned
	}
	out := fromLib(cred)
	// The session demanded it and the library checks it; the flag in the answer is checked here too, so
	// a change to either does not quietly let a person through unverified.
	if !parsed.Response.AuthenticatorData.Flags.HasUserVerified() {
		return User{}, Credential{}, fmt.Errorf("%w: the person was not verified", ErrVerification)
	}
	return found, out, nil
}

func (c *Ceremonies) FinishRegistration(u User, session, response []byte) (Credential, error) {
	var data wa.SessionData
	if err := json.Unmarshal(session, &data); err != nil {
		return Credential{}, fmt.Errorf("%w: session: %v", ErrVerification, err)
	}
	parsed, err := protocol.ParseCredentialCreationResponseBytes(response)
	if err != nil {
		return Credential{}, fmt.Errorf("%w: %v", ErrVerification, err)
	}
	cred, err := c.w.CreateCredential(libUser{u}, data, parsed)
	if err != nil {
		return Credential{}, fmt.Errorf("%w: %v", ErrVerification, err)
	}
	return fromLib(cred), nil
}

func (c *Ceremonies) BeginLogin(u User) (options, session []byte, err error) {
	if len(u.Credentials) == 0 {
		return nil, nil, ErrNoCredentials
	}
	assertion, data, err := c.w.BeginLogin(libUser{u})
	if err != nil {
		return nil, nil, fmt.Errorf("webauthn: begin login: %w", err)
	}
	return marshal(assertion, data)
}

func (c *Ceremonies) FinishLogin(u User, session, response []byte) (Credential, error) {
	var data wa.SessionData
	if err := json.Unmarshal(session, &data); err != nil {
		return Credential{}, fmt.Errorf("%w: session: %v", ErrVerification, err)
	}
	parsed, err := protocol.ParseCredentialRequestResponseBytes(response)
	if err != nil {
		return Credential{}, fmt.Errorf("%w: %v", ErrVerification, err)
	}
	cred, err := c.w.ValidateLogin(libUser{u}, data, parsed)
	if err != nil {
		var unknown *protocol.ErrorUnknownCredential
		if errors.As(err, &unknown) {
			return Credential{}, ErrUnknownCredential
		}
		return Credential{}, fmt.Errorf("%w: %v", ErrVerification, err)
	}
	if cred.Authenticator.CloneWarning {
		return Credential{}, ErrCloned
	}
	return fromLib(cred), nil
}

func marshal(options any, session *wa.SessionData) (opts, sess []byte, err error) {
	if opts, err = json.Marshal(options); err != nil {
		return nil, nil, err
	}
	if sess, err = json.Marshal(session); err != nil {
		return nil, nil, err
	}
	return opts, sess, nil
}
