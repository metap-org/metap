//go:build integration

package eventbus

import (
	"context"
	"encoding/json"
	"os"
	"testing"
	"time"

	"github.com/google/uuid"
	amqp "github.com/rabbitmq/amqp091-go"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The broker refuses what a full queue cannot take, and Publish must say so: an outbox row whose
// message the broker did not take has to stay unpublished.
func TestPublishReportsWhatTheBrokerDidNotTake(t *testing.T) {
	url := os.Getenv("RABBITMQ_URL")
	if url == "" {
		url = "amqp://metap:metap@localhost:5672"
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	bus, err := ConnectRabbitEventBus(url)
	require.NoError(t, err, "RabbitMQ is required")
	defer bus.Close()

	name := "test.confirm." + uuid.NewString()
	ch, err := bus.conn.Channel()
	require.NoError(t, err)
	_, err = ch.QueueDeclare(name, true, false, false, false, amqp.Table{
		"x-queue-type": "classic", "x-max-length": 1, "x-overflow": "reject-publish",
	})
	require.NoError(t, err)
	t.Cleanup(func() {
		if conn, err := amqp.Dial(url); err == nil {
			defer conn.Close()
			if ch, err := conn.Channel(); err == nil {
				_, _ = ch.QueueDelete(name, false, false, false)
			}
		}
	})
	require.NoError(t, ch.QueueBind(name, name, exchange, false, nil))

	require.NoError(t, bus.Publish(ctx, name, json.RawMessage(`1`)))
	require.ErrorIs(t, bus.Publish(ctx, name, json.RawMessage(`2`)), errNotConfirmed)

	errs := bus.PublishBatch(ctx, []Outgoing{
		{
			ID:      "a",
			Topic:   name + ".nobody",
			Payload: json.RawMessage(`3`),
		}, // no queue wants it: taken and dropped
		{ID: "b", Topic: name, Payload: json.RawMessage(`4`)},
	})
	require.Len(t, errs, 2)
	assert.NoError(t, errs[0])
	assert.ErrorIs(t, errs[1], errNotConfirmed)

	require.NoError(t, bus.conn.Close())
	assert.Error(t, bus.Publish(ctx, name, json.RawMessage(`5`)))
}
