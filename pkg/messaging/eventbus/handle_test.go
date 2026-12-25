package eventbus

import (
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestSettleAcksNacksAndDrops(t *testing.T) {
	run := func(err error) (acked bool, requeue *bool) {
		settle(t.Context(), err, "k", func() { acked = true }, func(r bool) { requeue = &r })
		return
	}
	acked, nack := run(nil)
	assert.True(t, acked)
	assert.Nil(t, nack)

	acked, nack = run(errors.New("redis is down"))
	assert.False(t, acked)
	assert.True(t, *nack, "a transient failure goes back to the queue")

	acked, nack = run(Permanent(errors.New("bad payload")))
	assert.False(t, acked)
	assert.False(t, *nack, "a message that can never succeed is not requeued")
}

func TestPermanentSurvivesWrapping(t *testing.T) {
	assert.Nil(t, Permanent(nil))
	assert.True(t, IsPermanent(errors.Join(errors.New("ctx"), Permanent(errors.New("x")))))
	assert.False(t, IsPermanent(errors.New("x")))
}
