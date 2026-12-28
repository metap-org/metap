// Package outmail sends the mails of a product to people outside, such as its customers, over the SMTP_* relay that the
// account mails use (pkg/auth/mail). It is off without SMTP_HOST and SMTP_FROM. The product owns the wording; this package
// owns the limits, since a form that sends a mail to an address somebody typed is a target.
//
//	MAIL_PER_ADDRESS  how many one address gets in an hour (10)
//	MAIL_PER_TENANT   how many one tenant sends in 24 hours (1000)
//	MAIL_PER_DAY      how many the service sends in 24 hours (10000)
//
// The limits count in the service's own database, so they hold for all its copies. Each service counts for itself, and the
// account mails do not count.
package outmail

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/prometheus/client_golang/prometheus"

	"github.com/metap-org/metap/pkg/auth/mail"
	"github.com/metap-org/metap/pkg/kit/env"
	"github.com/metap-org/metap/pkg/kit/standard"
	"github.com/metap-org/metap/pkg/messaging/allowance"
)

var (
	// ErrNotConfigured: no relay, so nothing can be sent.
	ErrNotConfigured = mail.ErrNotConfigured
	// ErrBadRecipient: not one plain address.
	ErrBadRecipient = mail.ErrBadRecipient
	// ErrLimit: too many already. A later try may pass.
	ErrLimit = errors.New("outmail: too many mails")
)

// Total is metap_mail_total, for GET /metrics: sent, failed (the relay did not take it) or refused (a limit).
var Total = func() *prometheus.CounterVec {
	total := prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "metap_mail_total",
		Help: "Mails to people outside by outcome: sent, failed when the relay did not take it, or refused by a limit.",
	}, []string{"outcome"})
	// They show 0 from the start. Otherwise the first failure would be no rise to an alarm.
	for _, outcome := range []string{outcomeSent, outcomeFailed, outcomeRefused} {
		total.WithLabelValues(outcome)
	}
	return total
}()

const outcomeSent, outcomeFailed, outcomeRefused = "sent", "failed", "refused"

// Config has the limits. New puts the usual ones in place of 0.
type Config struct{ PerAddress, PerTenant, PerDay int }

// Message is one mail, as plain text.
type Message struct {
	Tenant        uuid.UUID
	To            string
	Subject, Text string
	// Key names what the mail is about, such as "ordered:<id>". The same key of a tenant is sent once within 24 hours, so a
	// job that runs again does not send again. Two calls in the same moment may both send. Empty: no such check.
	Key string
}

// Sender sends mails. A nil one sends nothing and reports ErrNotConfigured.
type Sender struct {
	mailer *mail.Mailer
	book   allowance.Book
}

// FromEnv is New with the environment.
func FromEnv(mailer *mail.Mailer, pool *pgxpool.Pool) (*Sender, error) {
	return New(Config{
		PerAddress: env.Int("MAIL_PER_ADDRESS", 0),
		PerTenant:  env.Int("MAIL_PER_TENANT", 0),
		PerDay:     env.Int("MAIL_PER_DAY", 0),
	}, mailer, pool)
}

// New returns nil when mailer has no relay. pool is the service's own database, with the migrations of metap.
func New(cfg Config, mailer *mail.Mailer, pool *pgxpool.Pool) (*Sender, error) {
	if cfg.PerAddress < 0 || cfg.PerTenant < 0 || cfg.PerDay < 0 {
		return nil, errors.New("a limit for mails (MAIL_PER_...) is below 0")
	}
	if !mailer.Configured() {
		return nil, nil //nolint:nilnil // off is no error, and a nil Sender works
	}
	limits := allowance.Limits{PerReceiver: 10, PerTenant: 1000, PerDay: 10000}
	if cfg.PerAddress > 0 {
		limits.PerReceiver = cfg.PerAddress
	}
	if cfg.PerTenant > 0 {
		limits.PerTenant = cfg.PerTenant
	}
	if cfg.PerDay > 0 {
		limits.PerDay = cfg.PerDay
	}
	return &Sender{
		mailer: mailer,
		book:   allowance.Book{Pool: pool, Table: "meta_mail", Limits: limits},
	}, nil
}

// Configured reports whether mails can be sent at all.
func (s *Sender) Configured() bool { return s != nil }

// Send sends m now, and waits for the relay for up to mail.SendTimeout, so a job is a better place for it than a request.
// A try that reached the relay counts for the limits, also when it failed. Without a connection it does not, and the error is
// one that queue.WaitIfAway knows. An error never has the address in it.
func (s *Sender) Send(ctx context.Context, m Message) error {
	if !s.Configured() {
		return ErrNotConfigured
	}
	if m.Tenant == uuid.Nil {
		return errors.New("outmail: a mail needs a tenant")
	}
	if strings.TrimSpace(m.Subject) == "" || strings.TrimSpace(m.Text) == "" {
		return errors.New("outmail: a mail needs a subject and a text")
	}
	if !mail.OneAddress(m.To) {
		return ErrBadRecipient
	}
	id, done, err := s.claim(ctx, m)
	if errors.Is(err, ErrLimit) {
		Total.WithLabelValues(outcomeRefused).Inc()
		slog.WarnContext(
			ctx,
			"a mail was not sent",
			standard.LogTenantID,
			m.Tenant.String(),
			standard.LogError,
			err,
		)
	}
	if err != nil || done {
		return err
	}
	if err := s.mailer.Send(ctx, m.To, m.Subject, m.Text); err != nil {
		Total.WithLabelValues(outcomeFailed).Inc()
		if away, ok := allowance.AwayFrom(err); ok {
			if err := s.book.Undo(ctx, id); err != nil {
				slog.ErrorContext(
					ctx,
					"a mail was not sent, but counts for the limits",
					standard.LogError,
					err,
				)
			}
			return fmt.Errorf("outmail: the relay does not answer: %w", away)
		}
		// Relays repeat the address when they refuse it.
		return fmt.Errorf("outmail: the relay: %s", strings.ReplaceAll(err.Error(), m.To, "TO"))
	}
	Total.WithLabelValues(outcomeSent).Inc()
	// It is out, so a mark that is missing is no failure.
	if err := s.book.Sent(ctx, id); err != nil {
		slog.ErrorContext(ctx, "a mail was sent, but not marked so", standard.LogError, err)
	}
	return nil
}

// claim counts m, or says that it was sent before. An error names the setting to raise.
func (s *Sender) claim(ctx context.Context, m Message) (uuid.UUID, bool, error) {
	id, done, err := s.book.Claim(ctx, m.Tenant, strings.ToLower(m.To), m.Key)
	switch {
	case errors.Is(err, allowance.ErrReceiver):
		err = fmt.Errorf("%w for this address in an hour (MAIL_PER_ADDRESS)", ErrLimit)
	case errors.Is(err, allowance.ErrTenant):
		err = fmt.Errorf("%w of this tenant in a day (MAIL_PER_TENANT)", ErrLimit)
	case errors.Is(err, allowance.ErrDay):
		err = fmt.Errorf("%w of this service in a day (MAIL_PER_DAY)", ErrLimit)
	}
	return id, done, err
}
