package outmail_test

import (
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/metap-org/metap/pkg/auth/mail"
	"github.com/metap-org/metap/pkg/messaging/outmail"
)

func TestOffWithoutARelay(t *testing.T) {
	for _, mailer := range []*mail.Mailer{nil, mail.New(mail.Config{Host: "mail"})} {
		sender, err := outmail.New(outmail.Config{}, mailer, nil)
		require.NoError(t, err)
		require.False(t, sender.Configured())
		require.ErrorIs(t, sender.Send(t.Context(), outmail.Message{}), outmail.ErrNotConfigured)
	}
	_, err := outmail.New(outmail.Config{PerDay: -1}, nil, nil)
	require.ErrorContains(t, err, "below 0")
}

func TestWhatCannotBeAMail(t *testing.T) {
	mailer := mail.New(mail.Config{Host: "mail", From: "shop@example.com"})
	sender, err := outmail.New(outmail.Config{}, mailer, nil)
	require.NoError(t, err)
	good := outmail.Message{Tenant: uuid.New(), To: "ann@example.com", Subject: "Hi", Text: "Hi"}
	for name, change := range map[string]func(*outmail.Message){
		"tenant":  func(m *outmail.Message) { m.Tenant = uuid.Nil },
		"subject": func(m *outmail.Message) { m.Subject = " " },
		"text":    func(m *outmail.Message) { m.Text = "" },
	} {
		bad := good
		change(&bad)
		require.ErrorContains(t, sender.Send(t.Context(), bad), name)
	}
	two := good
	two.To = "ann@example.com, bob@example.com"
	require.ErrorIs(t, sender.Send(t.Context(), two), outmail.ErrBadRecipient)
}
