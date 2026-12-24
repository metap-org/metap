package app

import (
	"testing"

	"github.com/metap-org/metap/pkg/config"
	"github.com/metap-org/metap/pkg/web"

	"github.com/stretchr/testify/require"
)

// The settings of the operator come from the environment, and a wrong one stops the start.
func TestConfigureNetworkReadsTheEnvironment(t *testing.T) {
	t.Setenv("RATE_LIMIT_BURST", "33")
	state := &web.State{Config: config.Unloaded(nil)}
	require.NoError(t, configureNetwork(t.Context(), state, Options{}, &config.App{}))
	require.EqualValues(t, 33, state.Config.Current().GetU64(config.HTTPRateLimitBurst))

	t.Setenv("RATE_LIMIT_BURST", "many")
	err := configureNetwork(t.Context(), state, Options{}, &config.App{})
	require.ErrorContains(t, err, "RATE_LIMIT_BURST")
}
