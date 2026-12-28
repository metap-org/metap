//go:build integration

package sms_test

import (
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	"github.com/metap-org/metap/pkg/messaging/sms"
	"github.com/metap-org/metap/pkg/testkit"
)

const phone = "+84901234567"

// provider answers with status, and counts what it took.
type provider struct {
	status atomic.Int64
	took   atomic.Int64
	last   atomic.Value
	*httptest.Server
}

func newProvider(t *testing.T) *provider {
	t.Helper()
	p := &provider{}
	p.status.Store(http.StatusOK)
	p.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		p.last.Store(r.Header.Get("Authorization") + " " + string(body))
		w.Header().Set("Location", "/elsewhere")
		w.WriteHeader(int(p.status.Load()))
		if p.status.Load() == http.StatusOK {
			p.took.Add(1)
			return
		}
		_, _ = w.Write(append([]byte("refused: "), body...))
	}))
	t.Cleanup(p.Close)
	return p
}

func newSender(t *testing.T, pool *pgxpool.Pool, p *provider, limits sms.Config) *sms.Sender {
	t.Helper()
	limits.URL, limits.Payload, limits.Token = p.URL, `{"to": "TO", "body": "TEXT"}`, "secret"
	limits.Countries = []string{"+84"}
	sender, err := sms.New(limits, pool)
	require.NoError(t, err)
	return sender
}

func TestSendOnce(t *testing.T) {
	pool, p := testkit.NewPostgres(t), newProvider(t)
	sender := newSender(t, pool, p, sms.Config{})
	message := sms.Message{Tenant: uuid.New(), To: phone, Text: "Hàng đã gửi", Key: "shipped:1"}

	p.status.Store(http.StatusBadGateway)
	err := sender.Send(t.Context(), message)
	require.ErrorContains(t, err, "502")
	require.ErrorContains(t, err, "refused")
	require.NotContains(t, err.Error(), phone[1:])
	require.NotContains(t, err.Error(), message.Text)

	// Not taken, so the job that tries again sends it, and the next one does not.
	p.status.Store(http.StatusOK)
	require.NoError(t, sender.Send(t.Context(), message))
	require.NoError(t, sender.Send(t.Context(), message))
	require.EqualValues(t, 1, p.took.Load())
	require.Equal(t, `Bearer secret {"body":"Hàng đã gửi","to":"`+phone+`"}`, p.last.Load())

	other := message
	other.Tenant = uuid.New()
	require.NoError(t, sender.Send(t.Context(), other))
	require.EqualValues(t, 2, p.took.Load())
}

func TestARedirectIsARefusal(t *testing.T) {
	pool, p := testkit.NewPostgres(t), newProvider(t)
	p.status.Store(http.StatusTemporaryRedirect)
	err := newSender(
		t,
		pool,
		p,
		sms.Config{},
	).Send(t.Context(), sms.Message{Tenant: uuid.New(), To: phone, Text: "x"})
	require.ErrorContains(t, err, "307")
}

func TestLimits(t *testing.T) {
	pool, p := testkit.NewPostgres(t), newProvider(t)
	sender := newSender(t, pool, p, sms.Config{PerNumber: 2, PerTenant: 3, PerDay: 4})
	tenant, second := uuid.New(), uuid.New()
	send := func(tenant uuid.UUID, to string) error {
		return sender.Send(t.Context(), sms.Message{Tenant: tenant, To: to, Text: "x"})
	}
	// A failed try counts too, or a refusal could be asked for without end.
	p.status.Store(http.StatusBadRequest)
	require.Error(t, send(tenant, phone))
	p.status.Store(http.StatusOK)
	require.NoError(t, send(tenant, phone))
	require.ErrorContains(t, send(second, phone), "SMS_PER_NUMBER")
	require.NoError(t, send(tenant, "+84901234568"))
	require.ErrorContains(t, send(tenant, "+84901234569"), "SMS_PER_TENANT")
	require.NoError(t, send(second, "+84901234569"))
	err := send(second, "+84901234560")
	require.ErrorIs(t, err, sms.ErrLimit)
	require.ErrorContains(t, err, "SMS_PER_DAY")

	_, err = pool.Exec(
		t.Context(),
		`UPDATE meta_sms SET asked_at = asked_at - interval '61 minutes' WHERE sent_to = $1`,
		phone,
	)
	require.NoError(t, err)
	require.ErrorContains(t, send(second, phone), "SMS_PER_DAY")
	_, err = pool.Exec(t.Context(), `UPDATE meta_sms SET asked_at = asked_at - interval '1 day'`)
	require.NoError(t, err)
	require.NoError(t, send(tenant, phone))
	var left int
	require.NoError(t, pool.QueryRow(t.Context(), `SELECT count(*) FROM meta_sms`).Scan(&left))
	require.Equal(t, 1, left)
}

func TestManyAtOnceStayBelowTheLimit(t *testing.T) {
	pool, p := testkit.NewPostgres(t), newProvider(t)
	// Two senders are two copies of a program.
	senders := []*sms.Sender{
		newSender(
			t,
			pool,
			p,
			sms.Config{PerNumber: 7},
		),
		newSender(t, pool, p, sms.Config{PerNumber: 7}),
	}
	var wait sync.WaitGroup
	for i := range 40 {
		wait.Go(func() {
			err := senders[i%2].Send(
				t.Context(),
				sms.Message{Tenant: uuid.New(), To: phone, Text: "x"},
			)
			if err != nil {
				require.ErrorIs(t, err, sms.ErrLimit)
			}
		})
	}
	wait.Wait()
	require.EqualValues(t, 7, p.took.Load())
}

// A job waits for a provider that is away, for longer than the limits have tries.
func TestAProviderThatIsAwayUsesNoLimit(t *testing.T) {
	pool, p := testkit.NewPostgres(t), newProvider(t)
	sender := newSender(t, pool, p, sms.Config{PerNumber: 1})
	p.Close()
	message := sms.Message{Tenant: uuid.New(), To: phone, Text: "x", Key: "a"}
	for range 3 {
		err := sender.Send(t.Context(), message)
		require.NotErrorIs(t, err, sms.ErrLimit)
		_, network := errors.AsType[net.Error](err)
		require.True(t, network, "queue.WaitIfAway looks for this")
	}
	require.NoError(
		t,
		newSender(t, pool, newProvider(t), sms.Config{PerNumber: 1}).Send(t.Context(), message),
	)
}
