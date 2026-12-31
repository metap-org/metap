package app

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/metap-org/metap/pkg/auth/identity"
)

func TestInviteLimits(t *testing.T) {
	limits, err := inviteLimits()
	require.NoError(t, err)
	assert.Equal(t, identity.InviteLimits{
		PerInviter: 50,
		PerAddress: 5,
	}, limits)

	t.Setenv("INVITES_PER_ADMIN", "7")
	limits, err = inviteLimits()
	require.NoError(t, err)
	assert.Equal(t, 7, limits.PerInviter)

	t.Setenv("INVITES_PER_ADDRESS", "-1")
	_, err = inviteLimits()
	require.Error(t, err)
}
