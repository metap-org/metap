package webauthn

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestTheRelyingPartyIsDerivedFromThePublicURL(t *testing.T) {
	t.Setenv("WEBAUTHN_RP_ID", "")
	t.Setenv("WEBAUTHN_ORIGINS", "")
	t.Setenv("WEBAUTHN_RP_NAME", "")
	c, err := ConfigFromEnv("https://App.Acme.Example/some/path")
	require.NoError(t, err)
	assert.Equal(t, "app.acme.example", c.RPID)
	assert.Equal(t, []string{"https://app.acme.example"}, c.Origins)
	assert.Equal(t, "Metap", c.RPDisplayName)
}

func TestTheEnvironmentOverridesTheDerivedValues(t *testing.T) {
	t.Setenv("WEBAUTHN_RP_ID", "acme.example")
	t.Setenv("WEBAUTHN_ORIGINS", "https://a.acme.example, https://b.acme.example")
	t.Setenv("WEBAUTHN_RP_NAME", "Acme")
	c, err := ConfigFromEnv("https://portal.other.test")
	require.NoError(t, err)
	assert.Equal(t, "acme.example", c.RPID)
	assert.Equal(t, []string{"https://a.acme.example", "https://b.acme.example"}, c.Origins)
	assert.Equal(t, "Acme", c.RPDisplayName)
}

func TestNothingToDeriveFromMeansWebAuthnIsOff(t *testing.T) {
	t.Setenv("WEBAUTHN_RP_ID", "")
	t.Setenv("WEBAUTHN_ORIGINS", "")
	_, err := ConfigFromEnv("")
	assert.ErrorIs(t, err, ErrNotConfigured)
}

func TestAConfigurationMustBeCoherent(t *testing.T) {
	ok := Config{RPID: "acme.example", Origins: []string{"https://app.acme.example"}}
	require.NoError(t, ok.Validate())
	require.NoError(t, Config{
		RPID:    "localhost",
		Origins: []string{"http://localhost:5173"},
	}.Validate(), "plain http is for localhost")

	for name, c := range map[string]Config{
		"no origin":          {RPID: "acme.example"},
		"scheme in the id":   {RPID: "https://acme.example", Origins: []string{"https://acme.example"}},
		"port in the id":     {RPID: "acme.example:8443", Origins: []string{"https://acme.example"}},
		"upper case id":      {RPID: "Acme.Example", Origins: []string{"https://acme.example"}},
		"http off localhost": {RPID: "acme.example", Origins: []string{"http://acme.example"}},
		"origin with path":   {RPID: "acme.example", Origins: []string{"https://acme.example/app"}},
		"origin off the id":  {RPID: "acme.example", Origins: []string{"https://evil.example"}},
		"look-alike suffix":  {RPID: "acme.example", Origins: []string{"https://notacme.example"}},
		"not an origin":      {RPID: "acme.example", Origins: []string{"acme.example"}},
	} {
		assert.Error(t, c.Validate(), name)
	}
}

func TestAPublicURLWithoutTLSLeavesThemOff(t *testing.T) {
	t.Setenv("WEBAUTHN_RP_ID", "")
	t.Setenv("WEBAUTHN_ORIGINS", "")
	_, err := ConfigFromEnv("http://staging.example.com")
	require.ErrorIs(t, err, ErrPlainHTTP)

	_, err = ConfigFromEnv("http://app.localhost:8090")
	require.NoError(t, err)

	t.Setenv("WEBAUTHN_RP_ID", "example.com")
	_, err = ConfigFromEnv("http://staging.example.com")
	require.ErrorContains(t, err, "must be https", "who asks for keys hears why there are none")
}
