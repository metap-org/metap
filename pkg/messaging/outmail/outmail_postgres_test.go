//go:build integration

package outmail_test

import (
	"context"
	"errors"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/metap-org/metap/pkg/auth/mail"
	"github.com/metap-org/metap/pkg/messaging/outmail"
	"github.com/metap-org/metap/pkg/testkit"
)

const ann = "ann@example.com"

type relay struct {
	fails error
	took  []string
}

func (r *relay) mailer() *mail.Mailer {
	return mail.New(mail.Config{Host: "mail", From: "shop@example.com"}).WithSender(
		func(_ context.Context, _ mail.Config, to string, _ []byte) error {
			if r.fails == nil {
				r.took = append(r.took, to)
			}
			return r.fails
		})
}

func TestSendOnce(t *testing.T) {
	r := &relay{fails: errors.New("550 <" + ann + "> has no mailbox here")}
	sender, err := outmail.New(outmail.Config{}, r.mailer(), testkit.NewPostgres(t))
	require.NoError(t, err)
	message := outmail.Message{
		Tenant: uuid.New(), To: ann, Subject: "Đơn hàng", Text: "Cảm ơn", Key: "ordered:1",
	}
	err = sender.Send(t.Context(), message)
	require.ErrorContains(t, err, "550")
	require.NotContains(t, err.Error(), ann)

	// Not taken, so the job that tries again sends it, and the next one does not.
	r.fails = nil
	require.NoError(t, sender.Send(t.Context(), message))
	require.NoError(t, sender.Send(t.Context(), message))
	require.Equal(t, []string{ann}, r.took)

	other := message
	other.Tenant = uuid.New()
	require.NoError(t, sender.Send(t.Context(), other))
	require.Len(t, r.took, 2)
}

func TestLimits(t *testing.T) {
	r := &relay{}
	sender, err := outmail.New(
		outmail.Config{PerAddress: 2, PerTenant: 3, PerDay: 4}, r.mailer(), testkit.NewPostgres(t))
	require.NoError(t, err)
	tenant, second := uuid.New(), uuid.New()
	send := func(tenant uuid.UUID, to string) error {
		return sender.Send(
			t.Context(),
			outmail.Message{Tenant: tenant, To: to, Subject: "x", Text: "x"},
		)
	}
	require.NoError(t, send(tenant, ann))
	require.NoError(t, send(tenant, "Ann@Example.com"))
	err = send(second, ann)
	require.ErrorIs(t, err, outmail.ErrLimit)
	require.ErrorContains(t, err, "MAIL_PER_ADDRESS")
	require.NoError(t, send(tenant, "bob@example.com"))
	require.ErrorContains(t, send(tenant, "cat@example.com"), "MAIL_PER_TENANT")
	require.NoError(t, send(second, "cat@example.com"))
	require.ErrorContains(t, send(second, "dan@example.com"), "MAIL_PER_DAY")
	require.Len(t, r.took, 4)
}
