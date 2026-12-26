// Package webauthn is the relying-party side of WebAuthn (security keys and passkeys) as a second
// factor of sign-in (roadmap 130): the options a browser needs to register or use a key, and the
// verification of what the authenticator sends back. It wraps github.com/go-webauthn/webauthn behind
// the small Ceremony interface so the library, which is still v0.x, can change without touching the
// callers; the account storage and the HTTP routes are elsewhere (identity, signin, web).
package webauthn

import (
	"errors"
	"fmt"
	"net/url"
	"strings"

	"github.com/metap-org/metap/pkg/kit/env"
)

// ErrPlainHTTP: the public application URL has no TLS, and nobody asked for security keys.
var ErrPlainHTTP = errors.New("webauthn: the public app URL is http, where browsers offer no keys")

// ErrNotConfigured: neither WEBAUTHN_RP_ID nor a public application URL says where the relying party
// is, so WebAuthn is off for this deployment.
var ErrNotConfigured = errors.New(
	"webauthn: no relying party id: set WEBAUTHN_RP_ID or the public app URL",
)

// Config says who the relying party is. A credential is bound to the RP ID it was registered under:
// changing RPID makes every registered key unusable, so it is an operator decision, set once.
type Config struct {
	// RPID is the registrable domain keys are scoped to, without scheme or port ("acme.example").
	// Every origin below must be that host or one of its subdomains.
	RPID string
	// RPDisplayName is shown by some authenticators.
	RPDisplayName string
	// Origins are the web origins a ceremony may come from ("https://app.acme.example").
	Origins []string
	// Shared: workspaces with an address under RPID use RPID too. Otherwise, and at an address outside
	// it, the host of the address is the RP ID, so a key belongs to one workspace.
	Shared bool
}

// at is the configuration for a workspace at origin.
func (c Config) at(origin string) Config {
	host := hostOf(origin)
	if !c.Shared || !strings.HasSuffix(host, "."+c.RPID) {
		c.RPID = host
	}
	c.Origins = []string{origin}
	return c
}

// ConfigFromEnv reads WEBAUTHN_RP_ID, WEBAUTHN_ORIGINS (comma separated) and WEBAUTHN_RP_NAME. What is
// not set is taken from publicAppURL: its host is the RP ID and its origin the only origin. A product
// whose tenants have their own hostnames sets WEBAUTHN_RP_ID to the parent domain and lists the origins.
// Workspaces that the service finds by their hostname need no entry in WEBAUTHN_ORIGINS: see At. They share
// WEBAUTHN_RP_ID when it is set and is a parent of their address.
// ErrNotConfigured when there is nothing to derive an RP ID from, and ErrPlainHTTP when there is only a public URL
// without TLS, where no browser offers keys.
func ConfigFromEnv(publicAppURL string) (Config, error) {
	c := Config{
		RPID:          strings.ToLower(strings.TrimSpace(env.String("WEBAUTHN_RP_ID", ""))),
		RPDisplayName: env.String("WEBAUTHN_RP_NAME", "Metap"),
		Origins:       env.List("WEBAUTHN_ORIGINS"),
	}
	c.Shared = c.RPID != ""
	asked := c.Shared || len(c.Origins) > 0
	if base, ok := originOf(publicAppURL); ok {
		if c.RPID == "" {
			c.RPID = hostOf(base)
		}
		if len(c.Origins) == 0 {
			c.Origins = []string{base}
		}
	}
	if c.RPID == "" {
		return Config{}, ErrNotConfigured
	}
	if !asked && !secure(c.Origins[0]) {
		return Config{}, ErrPlainHTTP
	}
	return c, c.Validate()
}

// secure says whether browsers offer keys at origin: with https, and at localhost.
func secure(origin string) bool {
	u, err := url.Parse(origin)
	if err != nil {
		return false
	}
	host := u.Hostname()
	return u.Scheme == "https" || host == "localhost" || strings.HasSuffix(host, ".localhost")
}

// Validate checks the configuration is coherent: an RP ID that is a bare domain, at least one origin,
// every origin https (http only for localhost) and on the RP ID.
func (c Config) Validate() error {
	if c.RPID == "" || c.RPID != strings.ToLower(c.RPID) || strings.ContainsAny(c.RPID, "/:@ ") {
		return fmt.Errorf(
			"webauthn: RP ID %q must be a bare lower-case domain without scheme or port",
			c.RPID,
		)
	}
	if len(c.Origins) == 0 {
		return errors.New("webauthn: at least one origin is required")
	}
	for _, o := range c.Origins {
		origin, ok := originOf(o)
		if !ok || origin != o {
			return fmt.Errorf("webauthn: origin %q must be scheme://host[:port] with no path", o)
		}
		u, _ := url.Parse(o)
		host := u.Hostname()
		if !secure(o) {
			return fmt.Errorf("webauthn: origin %q must be https (http is only for localhost)", o)
		}
		if host != c.RPID && !strings.HasSuffix(host, "."+c.RPID) {
			return fmt.Errorf("webauthn: origin %q is not on the RP ID %q", o, c.RPID)
		}
	}
	return nil
}

// originOf is scheme://host[:port] of a URL, false when it has none.
func originOf(raw string) (string, bool) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Scheme == "" || u.Host == "" {
		return "", false
	}
	return strings.ToLower(u.Scheme) + "://" + strings.ToLower(u.Host), true
}

func hostOf(origin string) string {
	u, err := url.Parse(origin)
	if err != nil {
		return ""
	}
	return u.Hostname()
}
