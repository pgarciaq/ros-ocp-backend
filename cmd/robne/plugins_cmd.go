package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os/exec"
	"sort"
	"strings"
	"text/tabwriter"

	"github.com/spf13/cobra"
)

// pluginsInspect is the stdout shape of `rosocp plugins` (#1239): two sorted
// arrays; unavailable is [] (never null) in a full build.
type pluginsInspect struct {
	CompiledIn  []string `json:"compiled_in"`
	Unavailable []string `json:"unavailable"`
}

// containerRuntime returns the first available container runtime binary
// name. #1261: robne never links the server registry (import-guarded), so
// image inspection EXECUTES the server binary inside the container.
func containerRuntime() (string, error) {
	for _, rt := range []string{"podman", "docker"} {
		if _, err := exec.LookPath(rt); err == nil {
			return rt, nil
		}
	}
	return "", fmt.Errorf(
		"no container runtime found: --image requires podman or docker on PATH; " +
			"install either, or pass --binary pointing at a host-runnable rosocp")
}

// runPluginsInspect executes `plugins` against a server artifact and returns
// its parsed inspection. stdout carries the JSON; stderr is returned for
// error reporting (exec-format errors get the arch explanation).
func runPluginsInspect(argv []string, stderrNote string, stderr io.Writer) (*pluginsInspect, error) {
	cmd := exec.Command(argv[0], argv[1:]...) //nolint:gosec // G204: inspecting a user-named artifact is the command's purpose
	var stdout, stderrBuf bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderrBuf
	if stderrNote != "" {
		// Progress notes ride stderr; stdout stays pure for piping.
		_, _ = fmt.Fprintln(stderr, stderrNote)
	}
	if err := cmd.Run(); err != nil {
		if strings.Contains(strings.ToLower(stderrBuf.String()), "exec format error") {
			return nil, fmt.Errorf(
				"the runtime could not execute the image's binary: architecture mismatch "+
					"(the image's platform does not match what the runtime can execute; e.g. an "+
					"arm64 image on an amd64 host without emulation). Inspect it from a host or "+
					"runtime VM matching its platform, or configure emulation: %v", err)
		}
		return nil, fmt.Errorf("run %v: %v\n%s", argv, err, stderrBuf.String())
	}
	return parsePluginsJSON(stdout.Bytes())
}

func parsePluginsJSON(raw []byte) (*pluginsInspect, error) {
	var insp pluginsInspect
	if err := json.Unmarshal(raw, &insp); err != nil {
		snippet := strings.TrimSpace(string(raw))
		if len(snippet) > 200 {
			snippet = snippet[:200] + "…"
		}
		if snippet == "" {
			snippet = "<empty stdout>"
		}
		return nil, fmt.Errorf(
			"the inspected artifact did not print the rosocp plugins JSON (is it a rosocp "+
				"binary?): stdout was: %s", snippet)
	}
	sort.Strings(insp.CompiledIn)
	sort.Strings(insp.Unavailable)
	return &insp, nil
}

// writePluginsBare prints robne's own envelope capability table plus the
// registry-independence note. robne links zero server registry code
// (#1239 ruling 3): its table is always full and unaffected by build tags.
func writePluginsBare(w io.Writer) error {
	if _, err := fmt.Fprintln(w, "robne's own JSON envelope capabilities (this CLI is"); err != nil {
		return err
	}
	if _, err := fmt.Fprintln(w, "registry-independent by design — always full, unaffected by"); err != nil {
		return err
	}
	if _, err := fmt.Fprintln(w, "plugin build tags). To inspect a server binary or image:"); err != nil {
		return err
	}
	if _, err := fmt.Fprintf(w, "robne plugins --image <ref> | --binary <path>\n\n"); err != nil {
		return err
	}
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	if _, err := fmt.Fprintln(tw, "plugin\tenvelope"); err != nil {
		return err
	}
	for _, row := range envelopeCapability() {
		if _, err := fmt.Fprintf(tw, "%s\t%d\n", row.name, row.v); err != nil {
			return err
		}
	}
	return tw.Flush()
}

func writePluginsInspect(w io.Writer, insp *pluginsInspect, format string) error {
	if format == "json" {
		enc := json.NewEncoder(w)
		enc.SetIndent("", "  ")
		return enc.Encode(insp)
	}
	if _, err := fmt.Fprintln(w, "compiled_in:"); err != nil {
		return err
	}
	for _, name := range insp.CompiledIn {
		if _, err := fmt.Fprintf(w, "  %s\n", name); err != nil {
			return err
		}
	}
	if _, err := fmt.Fprintln(w, "unavailable:"); err != nil {
		return err
	}
	if len(insp.Unavailable) == 0 {
		if _, err := fmt.Fprintln(w, "  (none — full build)"); err != nil {
			return err
		}
	}
	for _, name := range insp.Unavailable {
		if _, err := fmt.Fprintf(w, "  %s\n", name); err != nil {
			return err
		}
	}
	return nil
}

// assertExpected compares a comma-separated expected plugin-name list against
// the inspected compiled_in set. #1261: name-based exact set equality — the
// tag-level semantics (empty=full, minimal base) stay repo-side in
// scripts/expected_plugin_set.sh, which can derive the plugin universe; a
// standalone binary carries no second catalog.
func assertExpected(insp *pluginsInspect, expect string) error {
	want := map[string]bool{}
	for _, name := range strings.Split(expect, ",") {
		name = strings.TrimSpace(name)
		if name != "" {
			want[name] = true
		}
	}
	got := map[string]bool{}
	for _, name := range insp.CompiledIn {
		got[name] = true
	}
	var missing, unexpected []string
	for name := range want {
		if !got[name] {
			missing = append(missing, name)
		}
	}
	for name := range got {
		if !want[name] {
			unexpected = append(unexpected, name)
		}
	}
	sort.Strings(missing)
	sort.Strings(unexpected)
	if len(missing) == 0 && len(unexpected) == 0 {
		return nil
	}
	return fmt.Errorf(
		"compiled_in does not match --expect: missing %v; unexpected %v",
		missing, unexpected)
}

func newPluginsCmd() *cobra.Command {
	var (
		imageRef   string
		binaryPath string
		format     string
		expect     string
	)
	cmd := &cobra.Command{
		Use:   "plugins",
		Short: "Inspect a server binary or image's compiled-in plugin set",
		Long: `Inspect which plugins a rosocp binary or container image has compiled in.

Run bare, this prints robne's own JSON envelope capabilities: robne is
registry-independent by design (#1239 ruling 3) — it links zero server
registry code, its table is always full, and plugin build tags do not
affect it. To read a SERVER's compiled_in/unavailable sets, point at one:

  robne plugins --image quay.io/pgarciaq/ros-ocp-backend:<tag>
  robne plugins --binary /path/to/rosocp

--image requires podman or docker on PATH (podman preferred; on macOS and
Windows that means podman machine / Docker Desktop / WSL2, as with any
container workflow). The image is executed with --entrypoint /rosocp, so
no DB, Kafka, or env is needed — the server's inspection command is
DB-less by construction. First use may pull the image; progress notes go
to stderr, stdout stays parseable.

--binary executes the given binary directly and therefore needs a
host-runnable artifact: realistically a Linux rosocp (the server is
CGO=1/librdkafka; no macOS or Windows server binaries are built).

--expect takes comma-separated plugin NAMES (not build tags) and asserts
exact compiled_in equality — the verify-a-lab-image recipe in the
Enablement Guide in one command. Tag-level assertion (translating
PLUGIN_TAGS to a set) stays repo-side with scripts/expected_plugin_set.sh,
which can derive the plugin universe; a standalone binary carries no
second catalog.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if imageRef != "" && binaryPath != "" {
				return fmt.Errorf("pass only one of --image or --binary")
			}
			var (
				insp *pluginsInspect
				err  error
			)
			switch {
			case imageRef != "":
				rt, rterr := containerRuntime()
				if rterr != nil {
					return rterr
				}
				insp, err = runPluginsInspect(
					[]string{rt, "run", "--rm", "--entrypoint", "/rosocp", imageRef, "plugins"},
					fmt.Sprintf("running %s (pulling %s first if not present)...", rt, imageRef),
					cmd.ErrOrStderr(),
				)
			case binaryPath != "":
				insp, err = runPluginsInspect(
					[]string{binaryPath, "plugins"},
					"",
					cmd.ErrOrStderr(),
				)
			default:
				return writePluginsBare(cmd.OutOrStdout())
			}
			if err != nil {
				return err
			}
			if expect != "" {
				if err := assertExpected(insp, expect); err != nil {
					return err
				}
			}
			return writePluginsInspect(cmd.OutOrStdout(), insp, format)
		},
	}
	cmd.Flags().StringVar(&imageRef, "image", "",
		"container image reference to inspect (requires podman or docker on PATH)")
	cmd.Flags().StringVar(&binaryPath, "binary", "",
		"path to a host-runnable rosocp binary (realistically Linux)")
	cmd.Flags().StringVar(&format, "format", "text", "output format: text or json")
	cmd.Flags().StringVar(&expect, "expect", "",
		"comma-separated plugin names; exit non-zero unless compiled_in matches exactly")
	return cmd
}
