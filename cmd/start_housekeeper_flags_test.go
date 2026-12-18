package cmd

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// #1173 (V21-LEG4-S38-01): the housekeeper flags used to be bound with BoolVar
// into package-level variables that nothing read — Run resolves them through
// GetBool. The dead bindings are gone; this keeps the flags themselves (and the
// one-of/mutually-exclusive contract) from disappearing with them.
func TestHouseKeeperFlagsResolveThroughGetBool(t *testing.T) {
	cases := []struct {
		flag string
		args []string
	}{
		{flag: "sources", args: []string{"--sources"}},
		{flag: "partitions", args: []string{"--partitions"}},
		{flag: "correlate", args: []string{"--correlate"}},
	}

	for _, tc := range cases {
		t.Run(tc.flag, func(t *testing.T) {
			cmd := houseKeeperCmd
			// The command is a package singleton and pflag keeps values between
			// Parse calls, so reset all three before parsing this case.
			for _, flag := range []string{"sources", "partitions", "correlate"} {
				require.NoError(t, cmd.Flags().Set(flag, "false"))
			}
			require.NoError(t, cmd.Flags().Parse(tc.args))

			for _, flag := range []string{"sources", "partitions", "correlate"} {
				got, err := cmd.Flags().GetBool(flag)
				require.NoError(t, err)
				assert.Equal(t, flag == tc.flag, got,
					"only the requested flag may resolve true")
			}
		})
	}
}

// More than one housekeeper action in one invocation is a startup error, not a
// silent choice between them.
func TestHouseKeeperFlagsAreMutuallyExclusive(t *testing.T) {
	cmd := houseKeeperCmd
	for _, flag := range []string{"sources", "partitions", "correlate"} {
		require.NoError(t, cmd.Flags().Set(flag, "false"))
	}
	require.NoError(t, cmd.Flags().Parse([]string{"--sources", "--partitions"}))
	assert.Error(t, cmd.ValidateFlagGroups(),
		"two actions must be rejected")
}
