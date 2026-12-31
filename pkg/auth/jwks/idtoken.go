package jwks

import (
	"errors"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

// IDToken is what an OpenID Connect id_token says about a person. It is no session token: its issuer and its audience
// are others (JWTIssuer, JWTAudience).
type IDToken struct {
	Issuer, ClientID, Subject, Nonce, Email, Name string
	SecondFactor                                  bool
	// SignedIn is when they did that, zero for unknown.
	SignedIn time.Time
}

type idTokenClaims struct {
	jwt.RegisteredClaims
	Nonce         string   `json:"nonce,omitempty"`
	Email         string   `json:"email"`
	EmailVerified bool     `json:"email_verified"`
	Name          string   `json:"name,omitempty"`
	Methods       []string `json:"amr,omitempty"`
	SignedIn      int64    `json:"auth_time,omitempty"`
}

// MintIDToken signs t. It needs an EdDSA key, which whoever checks the token finds at /.well-known/jwks.json.
func (s *TokenSigner) MintIDToken(t IDToken, ttl time.Duration) (string, error) {
	if s == nil || s.Kind == SignerStatic {
		return "", errors.New("an id_token needs a signing key that is published (JWKS)")
	}
	now := time.Now().UTC()
	claims := idTokenClaims{
		RegisteredClaims: jwt.RegisteredClaims{
			Issuer:    t.Issuer,
			Subject:   t.Subject,
			Audience:  jwt.ClaimStrings{t.ClientID},
			IssuedAt:  jwt.NewNumericDate(now),
			ExpiresAt: jwt.NewNumericDate(now.Add(ttl)),
		},
		Nonce:         t.Nonce,
		Email:         t.Email,
		EmailVerified: true,
		Name:          t.Name,
	}
	if t.SecondFactor {
		claims.Methods = []string{"mfa"}
	}
	if !t.SignedIn.IsZero() {
		claims.SignedIn = t.SignedIn.Unix()
	}
	key := s.jwksKey()
	token := jwt.NewWithClaims(jwt.SigningMethodEdDSA, claims)
	token.Header["kid"] = key.Kid
	return token.SignedString(key.privateKey)
}
