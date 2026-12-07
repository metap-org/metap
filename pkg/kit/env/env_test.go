package env_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/metap-org/metap/pkg/kit/env"
)

func TestStringTreatsUnsetAndEmptyAsDefault(t *testing.T) {
	assert.Equal(t, "def", env.String("KIT_TEST_UNSET", "def"))
	t.Setenv("KIT_TEST_EMPTY", "")
	assert.Equal(t, "def", env.String("KIT_TEST_EMPTY", "def"))
	t.Setenv("KIT_TEST_SET", "value")
	assert.Equal(t, "value", env.String("KIT_TEST_SET", "def"))
}

func TestPtrIsNilUnlessNonEmpty(t *testing.T) {
	assert.Nil(t, env.Ptr("KIT_TEST_UNSET"))
	t.Setenv("KIT_TEST_EMPTY", "")
	assert.Nil(t, env.Ptr("KIT_TEST_EMPTY"))
	t.Setenv("KIT_TEST_SET", "x")
	require.NotNil(t, env.Ptr("KIT_TEST_SET"))
	assert.Equal(t, "x", *env.Ptr("KIT_TEST_SET"))
}

func TestIntFallsBackOnUnsetOrUnparseable(t *testing.T) {
	assert.Equal(t, 4000, env.Int("KIT_TEST_UNSET", 4000))
	t.Setenv("KIT_TEST_INT", "8080")
	assert.Equal(t, 8080, env.Int("KIT_TEST_INT", 4000))
	t.Setenv("KIT_TEST_INT", "not-a-number")
	assert.Equal(t, 4000, env.Int("KIT_TEST_INT", 4000))
}

func TestBoolAcceptsOnlyTrueAnd1(t *testing.T) {
	assert.False(t, env.Bool("KIT_TEST_UNSET"))
	for _, v := range []string{"true", "1"} {
		t.Setenv("KIT_TEST_BOOL", v)
		assert.True(t, env.Bool("KIT_TEST_BOOL"), v)
	}
	for _, v := range []string{"TRUE", "yes", "0", "false", ""} {
		t.Setenv("KIT_TEST_BOOL", v)
		assert.False(t, env.Bool("KIT_TEST_BOOL"), v)
	}
}

func TestSecondsAndMillisParseWholeUnits(t *testing.T) {
	assert.Equal(t, 10*time.Second, env.Seconds("KIT_TEST_UNSET", 10*time.Second))
	t.Setenv("KIT_TEST_DUR", "30")
	assert.Equal(t, 30*time.Second, env.Seconds("KIT_TEST_DUR", time.Second))
	assert.Equal(t, 30*time.Millisecond, env.Millis("KIT_TEST_DUR", time.Second))
	t.Setenv("KIT_TEST_DUR", "-5")
	assert.Equal(t, time.Second, env.Seconds("KIT_TEST_DUR", time.Second))
}

func TestDurationParsesGoDurationStrings(t *testing.T) {
	t.Setenv("KIT_TEST_DUR", "1m30s")
	assert.Equal(t, 90*time.Second, env.Duration("KIT_TEST_DUR", time.Second))
	t.Setenv("KIT_TEST_DUR", "90")
	assert.Equal(t, time.Second, env.Duration("KIT_TEST_DUR", time.Second))
}

func TestRequireErrorMessageNamesTheVariable(t *testing.T) {
	_, err := env.Require("KIT_TEST_UNSET")
	require.ErrorContains(t, err, "KIT_TEST_UNSET is required")
}

func TestRequireTreatsEmptyAsMissing(t *testing.T) {
	_, err := env.Require("KIT_TEST_UNSET")
	require.Error(t, err)
	t.Setenv("KIT_TEST_REQ", "")
	_, err = env.Require("KIT_TEST_REQ")
	require.Error(t, err)
	t.Setenv("KIT_TEST_REQ", "v")
	v, err := env.Require("KIT_TEST_REQ")
	require.NoError(t, err)
	assert.Equal(t, "v", v)
}

func TestListSplitsTrimsAndDropsEmpties(t *testing.T) {
	assert.Nil(t, env.List("KIT_TEST_UNSET"))
	t.Setenv("KIT_TEST_LIST", " a, b ,,c ")
	assert.Equal(t, []string{"a", "b", "c"}, env.List("KIT_TEST_LIST"))
}

func TestFallbackIsReadWhenTheEnvironmentHasNoValue(t *testing.T) {
	env.SetFallback(func(name string) (string, bool) {
		return map[string]string{"FB_NAME": "from-file", "FB_BOTH": "from-file", "FB_N": "7", "FB_ON": "true"}[name], true
	})
	t.Cleanup(func() { env.SetFallback(nil) })

	t.Setenv("FB_BOTH", "from-env")
	assert.Equal(t, "from-file", env.String("FB_NAME", "default"))
	assert.Equal(
		t,
		"from-env",
		env.String("FB_BOTH", "default"),
		"the environment wins over the fallback",
	)
	assert.Equal(t, 7, env.Int("FB_N", 1))
	assert.True(t, env.Bool("FB_ON"))
	assert.Equal(t, "default", env.String("FB_MISSING", "default"))

	t.Setenv("FB_NAME", "")
	assert.Equal(
		t,
		"from-file",
		env.String("FB_NAME", "default"),
		"an empty variable counts as unset",
	)
}
