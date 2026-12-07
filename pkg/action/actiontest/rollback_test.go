package actiontest_test

import (
	"context"
	"errors"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"

	"github.com/metap-org/metap/pkg/action"
	"github.com/metap-org/metap/pkg/action/actiontest"
)

func TestAFailedUnitUndoesItsRecordWrites(t *testing.T) {
	records, kept := &actiontest.Records{}, uuid.New()
	records.Store("x", kept, map[string]any{"n": 1})
	sink := &actiontest.Sink{Records: records}
	undone := errors.New("undone")

	err := sink.Atomic(t.Context(), uuid.Nil, func(ctx context.Context, _ action.Writer) error {
		_, _ = records.Create(ctx, "x", nil, nil, nil)
		_, _ = records.Delete(ctx, "x", kept, 1, nil, nil)
		return undone
	})
	assert.ErrorIs(t, err, undone)
	assert.Len(t, records.Stored, 1)
	assert.Contains(t, records.Stored, kept)
	assert.Empty(t, records.Writes)
}

func TestFailNth(t *testing.T) {
	records := &actiontest.Records{}
	hit := records.FailNth(2)
	_, err := records.Create(t.Context(), "x", nil, nil, nil)
	assert.NoError(t, err)
	assert.False(t, hit())
	_, err = records.Create(t.Context(), "x", nil, nil, nil)
	assert.ErrorIs(t, err, actiontest.ErrDown)
	assert.True(t, hit())
}
