package scripts_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The docs targets must inspect the GOFLAGS Go will actually use, not just the
// make variable: command-line --tags=... and go env -w settings both bypass a
// literal "-tags " grep. A fake python3 isolates the guard from the docs
// checker so a false-green guard is observable as the target continuing.
func TestMakefileDocsGuardRejectsEffectiveGoflagsTags(t *testing.T) {
	if _, err := exec.LookPath("make"); err != nil {
		t.Skip("make is required to exercise the docs guard")
	}

	cases := []struct {
		name       string
		goflags    string
		makeArg    bool
		persisted  bool
		wantReject bool
	}{
		{name: "single dash equals", goflags: "-tags=ros_plugins_minimal", makeArg: true, wantReject: true},
		{name: "double dash equals", goflags: "--tags=ros_plugins_minimal", makeArg: true, wantReject: true},
		{name: "environment single dash", goflags: "-tags=ros_plugins_minimal", wantReject: true},
		{name: "environment double dash", goflags: "--tags=ros_plugins_minimal", wantReject: true},
		{name: "double quoted token", goflags: `"-tags=ros_plugins_minimal"`, wantReject: true},
		{name: "single quoted token", goflags: `'-tags=ros_plugins_minimal'`, wantReject: true},
		{name: "separate value", goflags: `-tags ros_plugins_minimal`, wantReject: true},
		{name: "double dash separate value", goflags: `--tags ros_plugins_minimal`, wantReject: true},
		{name: "quoted separate value", goflags: `"-tags" "ros_plugins_minimal"`, wantReject: true},
		{name: "quoted tag value with space", goflags: `"-tags=foo bar"`, wantReject: true},
		{name: "persisted go env", goflags: `-tags=ros_plugins_minimal`, persisted: true, wantReject: true},
		{name: "ordinary build flag is accepted", goflags: `-mod=vendor`, wantReject: false},
		{name: "tag text inside another flag value is accepted", goflags: `-ldflags=-tags=literal`, wantReject: false},
		{name: "no flags is accepted", goflags: ``, wantReject: false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fakeBin := t.TempDir()
			marker := filepath.Join(t.TempDir(), "python-ran")
			writeExecutable(t, filepath.Join(fakeBin, "python3"), "#!/bin/sh\necho ran > \"$PYTHON_MARKER\"\n")

			goenv := filepath.Join(t.TempDir(), "goenv")
			require.NoError(t, os.WriteFile(goenv, nil, 0o600))
			if tc.persisted {
				// Exercise the real persistence path, isolated by GOENV.
				persist := exec.Command("go", "env", "-w", "GOFLAGS="+tc.goflags) //nolint:gosec // G204: fixed go command; GOFLAGS is the case under test.
				persist.Env = append(envWithout(os.Environ(), "GOFLAGS", "GOENV"), "GOENV="+goenv)
				out, err := persist.CombinedOutput()
				require.NoError(t, err, "go env -w failed: %s", out)
			}

			args := []string{"--no-print-directory", "docs-pdf-nav-check"}
			if tc.makeArg {
				args = append(args, "GOFLAGS="+tc.goflags)
			}
			cmd := exec.Command("make", args...) //nolint:gosec // G204: fixed target; flags are the cases under test.
			cmd.Dir = ".."
			cmd.Env = envWithout(os.Environ(), "GOFLAGS", "GOENV")
			cmd.Env = append(cmd.Env,
				"GOENV="+goenv,
				"PATH="+fakeBin+string(os.PathListSeparator)+os.Getenv("PATH"),
				"PYTHON_MARKER="+marker,
			)
			if !tc.makeArg && !tc.persisted {
				cmd.Env = append(cmd.Env, "GOFLAGS="+tc.goflags)
			}

			out, err := cmd.CombinedOutput()
			_, pythonRan := os.Stat(marker)
			if tc.wantReject {
				require.Error(t, err, "guard must reject effective GOFLAGS %q:\n%s", tc.goflags, out)
				assert.Contains(t, string(out), "ERROR: GOFLAGS carries -tags",
					"the failure must be the actionable guard, not a downstream tool")
				assert.ErrorIs(t, pythonRan, os.ErrNotExist,
					"the docs command must not run after the guard rejects GOFLAGS")
			} else {
				require.NoError(t, err, "guard must accept effective GOFLAGS %q:\n%s", tc.goflags, out)
				assert.NoError(t, pythonRan, "the docs command must run after the guard accepts GOFLAGS")
			}
		})
	}
}

func envWithout(env []string, keys ...string) []string {
	drop := make(map[string]bool, len(keys))
	for _, key := range keys {
		drop[key] = true
	}
	out := env[:0]
	for _, entry := range env {
		key, _, _ := strings.Cut(entry, "=")
		if !drop[key] {
			out = append(out, entry)
		}
	}
	return out
}
