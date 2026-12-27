package sms

import (
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

const jsonPayload = `{"to": "TO", "from": "Shop", "parts": [{"body": "TEXT"}], "flash": false}`

func TestSettingsThatCannotWorkAreAnErrorAtTheStart(t *testing.T) {
	good := Config{URL: "https://sms.example.com", Payload: jsonPayload, Countries: []string{"+84"}}
	for name, change := range map[string]func(*Config){
		"no URL":              func(c *Config) { c.URL = "" },
		"URL without a host":  func(c *Config) { c.URL = "sms.example.com" },
		"no countries":        func(c *Config) { c.Countries = nil },
		"country without +":   func(c *Config) { c.Countries = []string{"84"} },
		"every country":       func(c *Config) { c.Countries = []string{"+"} },
		"no payload":          func(c *Config) { c.Payload = "" },
		"payload is not JSON": func(c *Config) { c.Payload = `{"to": TO}` },
		"payload without TO":  func(c *Config) { c.Payload = `{"body": "TEXT"}` },
		"form without TEXT":   func(c *Config) { c.Payload = `To=TO` },
		"limit below 0":       func(c *Config) { c.PerDay = -1 },
	} {
		t.Run(name, func(t *testing.T) {
			cfg := good
			change(&cfg)
			_, err := New(cfg, nil)
			require.Error(t, err)
		})
	}
	sender, err := New(good, nil)
	require.NoError(t, err)
	require.True(t, sender.Configured())
}

func TestOffWithoutSettings(t *testing.T) {
	sender, err := FromEnv(nil)
	require.NoError(t, err)
	require.False(t, sender.Configured())
	require.ErrorIs(t, sender.Send(t.Context(), Message{}), ErrNotConfigured)
}

// What a person typed cannot add a field or leave its place.
func TestBody(t *testing.T) {
	text := `TO "}, "to": "+1&To=+1` + "\n"
	body, kind, err := Config{Payload: jsonPayload}.body("+84901234567", text)
	require.NoError(t, err)
	require.Equal(t, "application/json", kind)
	require.JSONEq(
		t,
		`{"to": "+84901234567", "from": "Shop", "parts": [{"body": "TO \"}, \"to\": \"+1&To=+1\n"}], "flash": false}`,
		string(body),
	)

	body, kind, err = Config{Payload: "To=TO&From=Shop&Body=TEXT"}.body("+84901234567", text)
	require.NoError(t, err)
	require.Equal(t, "application/x-www-form-urlencoded", kind)
	require.Equal(
		t,
		"Body=TO+%22%7D%2C+%22to%22%3A+%22%2B1%26To%3D%2B1%0A&From=Shop&To=%2B84901234567",
		string(body),
	)
}

func TestMessagesThatNobodyShouldPayFor(t *testing.T) {
	cfg := Config{Countries: []string{"+84", "+65"}}
	long := make([]rune, MaxText+1)
	for i := range long {
		long[i] = 'ạ'
	}
	for to, want := range map[string]error{
		"+84901234567": nil, "+6581234567": nil, "+8829991234567": ErrCountry, "0901234567": ErrBadNumber, "84901234567": ErrBadNumber,
		"+84901234567,+84901234568": ErrBadNumber, "+84901234567\n": ErrBadNumber, "": ErrBadNumber,
	} {
		require.ErrorIs(t, cfg.check(Message{Tenant: uuid.New(), To: to, Text: "x"}), want, to)
	}
	for _, text := range []string{"", " \n", string(long)} {
		require.ErrorIs(
			t,
			cfg.check(Message{Tenant: uuid.New(), To: "+84901234567", Text: text}),
			ErrBadText,
		)
	}
	require.NoError(
		t,
		cfg.check(Message{Tenant: uuid.New(), To: "+84901234567", Text: string(long[:MaxText])}),
	)
	require.Error(t, cfg.check(Message{To: "+84901234567", Text: "x"}))
}
