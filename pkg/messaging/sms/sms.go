// Package sms sends text messages through a provider that takes them over HTTP. It is off until SMS_URL is set. The product
// owns the wording; this package owns the way out and the limits, since each message costs money and a form that sends one to
// a number somebody typed is a target ("SMS pumping").
//
//	SMS_URL         where the provider takes a message
//	SMS_PAYLOAD     what it wants, with TO and TEXT as whole values: {"to": "TO", "from": "Shop", "body": "TEXT"}, or as a form
//	                To=TO&From=Shop&Body=TEXT, which Twilio wants
//	SMS_TOKEN       sent as "Authorization: Bearer", or SMS_USER with SMS_PASSWORD
//	SMS_COUNTRIES   the beginnings of numbers that may get one, such as +84,+65. Needed, as fraud goes to far countries
//	SMS_PER_NUMBER  how many one number gets in an hour (5)
//	SMS_PER_TENANT  how many one tenant sends in 24 hours (100)
//	SMS_PER_DAY     how many the service sends in 24 hours (1000)
//
// The limits count in the service's own database, so they hold for all its copies. Each service counts for itself.
package sms

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/prometheus/client_golang/prometheus"

	"github.com/metap-org/metap/pkg/kit/env"
	"github.com/metap-org/metap/pkg/kit/standard"
)

const (
	// SendTimeout bounds one message to the provider.
	SendTimeout = 10 * time.Second
	// MaxText is how many characters a message may have. A provider charges for each part of 160, or of 70 when a
	// character is not in its small alphabet, such as most Vietnamese ones with a tone.
	MaxText = 480
	// maxAnswer is how much of a refusal is read, and maxReason how much of it an error has.
	maxAnswer, maxReason = 4096, 200
)

var (
	// ErrNotConfigured: no SMS_URL, so nothing can be sent.
	ErrNotConfigured = errors.New("SMS is not configured (SMS_URL)")
	// ErrBadNumber: not one number as +84901234567.
	ErrBadNumber = errors.New("sms: the number is not of the form +84901234567")
	// ErrCountry: a number that does not begin with one of SMS_COUNTRIES.
	ErrCountry = errors.New("sms: no messages go to numbers of this country")
	// ErrBadText: no text, or more than MaxText characters.
	ErrBadText = fmt.Errorf("sms: a message has 1 to %d characters", MaxText)
	// ErrLimit: too many already. A later try may pass.
	ErrLimit = errors.New("sms: too many messages")
)

var number = regexp.MustCompile(`^\+[1-9][0-9]{6,14}$`)

// Total is metap_sms_total, for GET /metrics: sent, failed (the provider did not take it) or refused (a limit).
var Total = func() *prometheus.CounterVec {
	total := prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "metap_sms_total",
		Help: "SMS by outcome: sent, failed when the provider did not take it, or refused by a limit.",
	}, []string{"outcome"})
	// They show 0 from the start. Otherwise the first failure would be no rise to an alarm.
	for _, outcome := range []string{outcomeSent, outcomeFailed, outcomeRefused} {
		total.WithLabelValues(outcome)
	}
	return total
}()

const outcomeSent, outcomeFailed, outcomeRefused = "sent", "failed", "refused"

// Config is what the head of this package describes. New puts the usual limits in place of 0.
type Config struct {
	URL, Payload, Token, User, Password string
	Countries                           []string
	PerNumber, PerTenant, PerDay        int
}

// Message is one SMS.
type Message struct {
	Tenant uuid.UUID
	// To is a number such as +84901234567.
	To   string
	Text string
	// Key names what the message is about, such as "order-shipped:<id>". The same key of a tenant is sent once within 24
	// hours, so a job that runs again does not send again. Two calls in the same moment may both send. Empty: no such check.
	Key string
}

// Sender sends messages. A nil one sends nothing and reports ErrNotConfigured.
type Sender struct {
	cfg    Config
	pool   *pgxpool.Pool
	client *http.Client
}

// FromEnv is New with the environment.
func FromEnv(pool *pgxpool.Pool) (*Sender, error) {
	return New(Config{
		URL:       env.String("SMS_URL", ""),
		Payload:   env.String("SMS_PAYLOAD", ""),
		Token:     env.String("SMS_TOKEN", ""),
		User:      env.String("SMS_USER", ""),
		Password:  env.String("SMS_PASSWORD", ""),
		Countries: env.List("SMS_COUNTRIES"),
		PerNumber: env.Int("SMS_PER_NUMBER", 0),
		PerTenant: env.Int("SMS_PER_TENANT", 0),
		PerDay:    env.Int("SMS_PER_DAY", 0),
	}, pool)
}

// New returns nil without a URL. Settings that cannot work are an error at the start and not at the first message. pool is the
// service's own database, with the migrations of metap.
func New(cfg Config, pool *pgxpool.Pool) (*Sender, error) {
	if cfg.URL == "" {
		if cfg.Payload != "" || cfg.Token != "" || cfg.User != "" || len(cfg.Countries) > 0 {
			return nil, errors.New("there are settings for SMS, but no SMS_URL")
		}
		return nil, nil //nolint:nilnil // off is no error, and a nil Sender works
	}
	if at, err := url.Parse(
		cfg.URL,
	); err != nil || at.Host == "" ||
		(at.Scheme != "https" && at.Scheme != "http") {
		return nil, errors.New("SMS_URL is not an address such as https://sms.example.com/send")
	}
	if len(cfg.Countries) == 0 {
		return nil, errors.New("SMS_URL needs SMS_COUNTRIES, such as +84")
	}
	for _, country := range cfg.Countries {
		if !strings.HasPrefix(country, "+") || len(country) < 2 ||
			strings.Trim(country[1:], "0123456789") != "" {
			return nil, fmt.Errorf(
				"SMS_COUNTRIES has %q, and wants beginnings such as +84",
				country,
			)
		}
	}
	if cfg.PerNumber < 0 || cfg.PerTenant < 0 || cfg.PerDay < 0 {
		return nil, errors.New("a limit for SMS is below 0")
	}
	cfg.PerNumber, cfg.PerTenant, cfg.PerDay = orDefault(
		cfg.PerNumber,
		5,
	), orDefault(
		cfg.PerTenant,
		100,
	), orDefault(
		cfg.PerDay,
		1000,
	)
	if _, _, err := cfg.body("+1", "text"); err != nil {
		return nil, err
	}
	return &Sender{cfg: cfg, pool: pool, client: &http.Client{
		Timeout: SendTimeout,
		// The login and the number are for this address only.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}, nil
}

func orDefault(value, otherwise int) int {
	if value == 0 {
		return otherwise
	}
	return value
}

// Configured reports whether messages can be sent at all.
func (s *Sender) Configured() bool { return s != nil }

// Send sends m now, and waits for the provider for up to SendTimeout, so a job is a better place for it than a request. Every
// try counts for the limits, also one that failed. An error never has the text or the number in it.
func (s *Sender) Send(ctx context.Context, m Message) error {
	if !s.Configured() {
		return ErrNotConfigured
	}
	if err := s.cfg.check(m); err != nil {
		return err
	}
	id, done, err := s.claim(ctx, m)
	if errors.Is(err, ErrLimit) {
		Total.WithLabelValues(outcomeRefused).Inc()
		slog.WarnContext(
			ctx,
			"an SMS was not sent",
			standard.LogTenantID,
			m.Tenant.String(),
			standard.LogError,
			err,
		)
	}
	if err != nil || done {
		return err
	}
	if err := s.post(ctx, m); err != nil {
		Total.WithLabelValues(outcomeFailed).Inc()
		return err
	}
	Total.WithLabelValues(outcomeSent).Inc()
	// It is out, so whoever waits for it may be gone, and a mark that is missing is no failure.
	ctx = context.WithoutCancel(ctx)
	if _, err := s.pool.Exec(ctx, `UPDATE meta_sms SET sent = true WHERE id = $1`, id); err != nil {
		slog.ErrorContext(ctx, "an SMS was sent, but not marked so", standard.LogError, err)
	}
	return nil
}

func (c Config) check(m Message) error {
	if m.Tenant == uuid.Nil {
		return errors.New("sms: a message needs a tenant")
	}
	if !number.MatchString(m.To) {
		return ErrBadNumber
	}
	if size := utf8.RuneCountInString(m.Text); strings.TrimSpace(m.Text) == "" || size > MaxText {
		return ErrBadText
	}
	for _, country := range c.Countries {
		if strings.HasPrefix(m.To, country) {
			return nil
		}
	}
	return ErrCountry
}

// claim counts m, or says that it was sent before. One lock for all, as two at a time would both see the last free place.
func (s *Sender) claim(ctx context.Context, m Message) (id uuid.UUID, done bool, err error) {
	var key *string
	if m.Key != "" {
		key = &m.Key
	}
	err = pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(
			ctx,
			`SELECT pg_advisory_xact_lock(hashtextextended('meta_sms', 0))`,
		); err != nil {
			return err
		}
		if _, err := tx.Exec(
			ctx,
			`DELETE FROM meta_sms WHERE asked_at < now() - interval '1 day'`,
		); err != nil {
			return err
		}
		var toNumber, ofTenant, all int
		if err := tx.QueryRow(
			ctx,
			`SELECT coalesce(sum(attempts) FILTER (WHERE sent_to = $2 AND asked_at > now() - interval '1 hour'), 0),
				coalesce(sum(attempts) FILTER (WHERE tenant_id = $1), 0), coalesce(sum(attempts), 0),
				coalesce(bool_or(sent) FILTER (WHERE tenant_id = $1 AND key = $3), false)
			FROM meta_sms`,
			m.Tenant,
			m.To,
			key,
		).Scan(&toNumber, &ofTenant, &all, &done); err != nil || done {
			return err
		}
		switch {
		case toNumber >= s.cfg.PerNumber:
			return fmt.Errorf("%w for this number in an hour (SMS_PER_NUMBER)", ErrLimit)
		case ofTenant >= s.cfg.PerTenant:
			return fmt.Errorf("%w of this tenant in a day (SMS_PER_TENANT)", ErrLimit)
		case all >= s.cfg.PerDay:
			return fmt.Errorf("%w of this service in a day (SMS_PER_DAY)", ErrLimit)
		}
		return tx.QueryRow(
			ctx,
			`INSERT INTO meta_sms (tenant_id, sent_to, key) VALUES ($1, $2, $3)
			ON CONFLICT ON CONSTRAINT sms_once DO UPDATE
				SET attempts = meta_sms.attempts + 1, sent_to = excluded.sent_to, asked_at = now()
			RETURNING id`,
			m.Tenant, m.To, key,
		).Scan(&id)
	})
	return id, done, err
}

func (s *Sender) post(ctx context.Context, m Message) error {
	body, kind, err := s.cfg.body(m.To, m.Text)
	if err != nil {
		return err
	}
	request, err := http.NewRequestWithContext(
		ctx,
		http.MethodPost,
		s.cfg.URL,
		bytes.NewReader(body),
	)
	if err != nil {
		return err
	}
	request.Header.Set("Content-Type", kind)
	switch {
	case s.cfg.Token != "":
		request.Header.Set("Authorization", "Bearer "+s.cfg.Token)
	case s.cfg.User != "":
		request.SetBasicAuth(s.cfg.User, s.cfg.Password)
	}
	answer, err := s.client.Do(request)
	if err != nil {
		// Without the address, which may have a key in it.
		if failed := (*url.Error)(nil); errors.As(err, &failed) {
			err = failed.Err
		}
		return fmt.Errorf("sms: the provider does not answer: %w", err)
	}
	defer answer.Body.Close()
	said, _ := io.ReadAll(io.LimitReader(answer.Body, maxAnswer))
	if answer.StatusCode >= 200 && answer.StatusCode < 300 {
		return nil
	}
	reason := strings.NewReplacer(m.To, "TO", m.To[1:], "TO", m.Text, "TEXT").Replace(string(said))
	return fmt.Errorf("sms: the provider answered %d: %.*q", answer.StatusCode, maxReason, reason)
}

// body puts the number and the text into Payload, and says what kind of body that is.
func (c Config) body(to, text string) (body []byte, kind string, err error) {
	seen := map[string]bool{}
	fill := func(value string) string {
		seen[value] = true
		switch value {
		case "TO":
			return to
		case "TEXT":
			return text
		}
		return value
	}
	if strings.HasPrefix(strings.TrimSpace(c.Payload), "{") {
		decoder := json.NewDecoder(strings.NewReader(c.Payload))
		decoder.UseNumber()
		var payload any
		if err := decoder.Decode(&payload); err != nil {
			return nil, "", fmt.Errorf("SMS_PAYLOAD is not JSON: %w", err)
		}
		kind = "application/json"
		body, err = json.Marshal(filled(payload, fill))
	} else {
		var form url.Values
		form, err = url.ParseQuery(strings.TrimSpace(c.Payload))
		for _, values := range form {
			for i := range values {
				values[i] = fill(values[i])
			}
		}
		kind, body = "application/x-www-form-urlencoded", []byte(form.Encode())
	}
	if err == nil && !(seen["TO"] && seen["TEXT"]) {
		err = errors.New(
			`SMS_PAYLOAD needs TO and TEXT as values, such as {"to": "TO", "body": "TEXT"}`,
		)
	}
	return body, kind, err
}

func filled(value any, fill func(string) string) any {
	switch value := value.(type) {
	case string:
		return fill(value)
	case []any:
		for i := range value {
			value[i] = filled(value[i], fill)
		}
	case map[string]any:
		for name := range value {
			value[name] = filled(value[name], fill)
		}
	}
	return value
}
