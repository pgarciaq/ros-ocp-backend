package config

import (
	"os"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// #1173 (V21-LEG5-SVC-B-06): an environment variable pins a setting only when
// it actually holds a value. Empty is unset everywhere else in the config layer
// (EnvString trims and compares to "", Viper resolves the registered default
// for an empty value, the startup validators skip it), so presence alone must
// not be read as "the operator chose this".
func TestEnvPinned(t *testing.T) {
	const key = "ROS_ENV_PINNED_TEST_KEY"
	cases := []struct {
		name string
		set  bool
		raw  string
		want bool
	}{
		{name: "unset", set: false, want: false},
		{name: "empty", set: true, raw: "", want: false},
		{name: "zero is a real value", set: true, raw: "0", want: true},
		{name: "negative is a real value", set: true, raw: "-1", want: true},
		{name: "a value", set: true, raw: "15", want: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			prev, had := os.LookupEnv(key)
			t.Cleanup(func() {
				if had {
					_ = os.Setenv(key, prev)
					return
				}
				_ = os.Unsetenv(key)
			})

			if tc.set {
				require.NoError(t, os.Setenv(key, tc.raw))
			} else {
				require.NoError(t, os.Unsetenv(key))
			}

			assert.Equal(t, tc.want, EnvPinned(key))
		})
	}
}
