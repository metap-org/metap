// Package webauthntest is a software authenticator for tests: it makes the answers a browser gives
// back from navigator.credentials.create and .get, so the whole registration and sign-in verification
// can be tested without a browser or a key. It builds "none" attestation and ES256 keys, which is what
// the relying party in the parent package asks for. The knobs on Authenticator let a test send the
// wrong origin, RP ID or challenge, break the signature or move the signature counter backwards.
package webauthntest

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"fmt"

	"github.com/fxamacker/cbor/v2"
)

// Authenticator is one software key.
type Authenticator struct {
	// RPID is what the key hashes into the authenticator data; Origin is what the browser reports as the
	// page's origin. A test sets them to something wrong to see the relying party refuse.
	RPID   string
	Origin string
	// CredentialID is the key's id, random at New.
	CredentialID []byte
	// Counter is the signature counter; an assertion adds one unless HoldCounter (a synced passkey keeps 0).
	Counter     uint32
	HoldCounter bool
	// Flags the key reports.
	BackupEligible bool
	BackupState    bool
	UserVerified   bool
	// UserHandle is returned with an assertion (what a passkey stores: the account id's bytes); empty
	// sends none, as a non-discoverable key does.
	UserHandle []byte
	// ChallengeOverride answers a different challenge than the one in the options.
	ChallengeOverride string
	// CorruptSignature flips a bit of the assertion's signature.
	CorruptSignature bool

	key *ecdsa.PrivateKey
}

// New is a key for the relying party rpID, used from a page on origin.
func New(rpID, origin string) *Authenticator {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		panic(err)
	}
	id := make([]byte, 32)
	if _, err := rand.Read(id); err != nil {
		panic(err)
	}
	return &Authenticator{
		RPID:         rpID,
		Origin:       origin,
		CredentialID: id,
		key:          key,
	}
}

const (
	flagUP = 0x01
	flagUV = 0x04
	flagBE = 0x08
	flagBS = 0x10
	flagAT = 0x40
)

var b64 = base64.RawURLEncoding

type options struct {
	PublicKey struct {
		Challenge string `json:"challenge"`
	} `json:"publicKey"`
}

func challengeOf(raw []byte) (string, error) {
	var o options
	if err := json.Unmarshal(raw, &o); err != nil {
		return "", fmt.Errorf("webauthntest: options: %w", err)
	}
	if o.PublicKey.Challenge == "" {
		return "", fmt.Errorf("webauthntest: the options carry no challenge")
	}
	return o.PublicKey.Challenge, nil
}

func (a *Authenticator) flags(attested bool) byte {
	f := byte(flagUP)
	if a.UserVerified {
		f |= flagUV
	}
	if a.BackupEligible {
		f |= flagBE
	}
	if a.BackupState {
		f |= flagBS
	}
	if attested {
		f |= flagAT
	}
	return f
}

func (a *Authenticator) clientData(kind string, optionsJSON []byte) ([]byte, error) {
	challenge, err := challengeOf(optionsJSON)
	if err != nil {
		return nil, err
	}
	if a.ChallengeOverride != "" {
		challenge = a.ChallengeOverride
	}
	return json.Marshal(map[string]any{
		"type":        kind,
		"challenge":   challenge,
		"origin":      a.Origin,
		"crossOrigin": false,
	})
}

func (a *Authenticator) authData(attested bool) ([]byte, error) {
	rpHash := sha256.Sum256([]byte(a.RPID))
	out := append([]byte{}, rpHash[:]...)
	out = append(out, a.flags(attested))
	var count [4]byte
	binary.BigEndian.PutUint32(count[:], a.Counter)
	out = append(out, count[:]...)
	if !attested {
		return out, nil
	}
	out = append(out, make([]byte, 16)...) // AAGUID: none
	var n [2]byte
	binary.BigEndian.PutUint16(n[:], uint16(len(a.CredentialID)))
	out = append(out, n[:]...)
	out = append(out, a.CredentialID...)
	cose, err := cbor.Marshal(map[int]any{
		1:  2,  // kty: EC2
		3:  -7, // alg: ES256
		-1: 1,  // crv: P-256
		-2: a.key.PublicKey.X.FillBytes(make([]byte, 32)),
		-3: a.key.PublicKey.Y.FillBytes(make([]byte, 32)),
	})
	if err != nil {
		return nil, err
	}
	return append(out, cose...), nil
}

// Register answers the creation options (what BeginRegistration returned) the way a browser would:
// the JSON to give to FinishRegistration.
func (a *Authenticator) Register(optionsJSON []byte) ([]byte, error) {
	clientData, err := a.clientData("webauthn.create", optionsJSON)
	if err != nil {
		return nil, err
	}
	authData, err := a.authData(true)
	if err != nil {
		return nil, err
	}
	attestation, err := cbor.Marshal(map[string]any{
		"fmt":      "none",
		"attStmt":  map[string]any{},
		"authData": authData,
	})
	if err != nil {
		return nil, err
	}
	return json.Marshal(map[string]any{
		"id":    b64.EncodeToString(a.CredentialID),
		"rawId": b64.EncodeToString(a.CredentialID),
		"type":  "public-key",
		"response": map[string]any{
			"clientDataJSON":    b64.EncodeToString(clientData),
			"attestationObject": b64.EncodeToString(attestation),
		},
	})
}

// Assert answers the request options (what BeginLogin returned): the JSON to give to FinishLogin.
func (a *Authenticator) Assert(optionsJSON []byte) ([]byte, error) {
	if !a.HoldCounter {
		a.Counter++
	}
	clientData, err := a.clientData("webauthn.get", optionsJSON)
	if err != nil {
		return nil, err
	}
	authData, err := a.authData(false)
	if err != nil {
		return nil, err
	}
	hash := sha256.Sum256(clientData)
	digest := sha256.Sum256(append(append([]byte{}, authData...), hash[:]...))
	sig, err := ecdsa.SignASN1(rand.Reader, a.key, digest[:])
	if err != nil {
		return nil, err
	}
	if a.CorruptSignature {
		sig[len(sig)-1] ^= 0x01
	}
	response := map[string]any{
		"clientDataJSON":    b64.EncodeToString(clientData),
		"authenticatorData": b64.EncodeToString(authData),
		"signature":         b64.EncodeToString(sig),
	}
	if len(a.UserHandle) > 0 {
		response["userHandle"] = b64.EncodeToString(a.UserHandle)
	}
	return json.Marshal(map[string]any{
		"id":       b64.EncodeToString(a.CredentialID),
		"rawId":    b64.EncodeToString(a.CredentialID),
		"type":     "public-key",
		"response": response,
	})
}
