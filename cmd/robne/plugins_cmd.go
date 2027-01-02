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

// universe returns the inspected binary's full plugin catalog: compiled_in
// plus unavailable. Every rosocp binary carries the catalog (#1239's
// KnownPlugins), so the inspected artifact is the oracle — this command
// never ships a second catalog of its own.
func (p *pluginsInspect) universe() []string {
	out := make([]string, 0, len(p.CompiledIn)+len(p.Unavailable))
	out = append(out, p.CompiledIn...)
	out = append(out, p.Unavailable...)
	sort.Strings(out)
	return out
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
// its parsed inspection plus the raw (validated) stdout for --format json
// passthrough. stderr is captured for error reporting; exec-format errors
// get the arch explanation.
func runPluginsInspect(argv []string, stderrNote string, stderr io.Writer) (*pluginsInspect, string, error) {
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
			return nil, "", fmt.Errorf(
				"the runtime could not execute the image's binary: architecture mismatch "+
					"(the image's platform does not match what the runtime can execute; e.g. an "+
					"arm64 image on an amd64 host without emulation). Inspect it from a host or "+
					"runtime VM matching its platform, or configure emulation: %v", err)
		}
		return nil, "", fmt.Errorf("run %v: %v\n%s", argv, err, stderrBuf.String())
	}
	insp, err := parsePluginsJSON(stdout.Bytes())
	if err != nil {
		return nil, "", err
	}
	// Raw stdout, byte-exact, for --format json passthrough — no trailing
	// newline normalization.
	return insp, stdout.String(), nil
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
	// An unrelated artifact can print `{}` or `{"compiled_in":null}` and
	// still Unmarshal. Both arrays must be present and non-null; anything
	// else is not a plugins payload (#1261 review).
	if insp.CompiledIn == nil || insp.Unavailable == nil {
		return nil, fmt.Errorf(
			"the inspected artifact did not print the rosocp plugins JSON (compiled_in and "+
				"unavailable must both be non-null arrays): stdout was: %s",
			strings.TrimSpace(strings.ReplaceAll(string(raw), "\n", " ")))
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

func writePluginsInspect(w io.Writer, insp *pluginsInspect, rawStdout, format string) error {
	if format == "json" {
		// Byte-exact passthrough of the validated server payload: the
		// server's stdout, unmodified — no trailing-newline normalization.
		_, err := io.WriteString(w, rawStdout)
		return err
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

// assertExpected compares a comma-separated expected plugin-NAME list against
// the inspected compiled_in set: exact set equality, order- and
// whitespace-insensitive, reporting sorted missing/unexpected on failure.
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

// expectedSetFromTags translates a PLUGIN_TAGS-style tag string into the
// expected compiled_in set, using the INSPECTED binary's universe as the
// validity oracle (no second catalog ships in this CLI). The grammar mirrors
// scripts/expected_plugin_set.sh exactly: comma/whitespace-separated tokens;
// a plugin tag must EXACTLY equal ros_plugin_<underscore-form> of a universe
// name (a hyphenated form like ros_plugin_cluster-quota is unknown, not an
// alias); duplicates collapse; unknown tokens fail actionably.
//
//   - empty tag string (flag explicitly passed as empty) = full build;
//   - ros_plugins_minimal present = {container, namespace} ∪ additions;
//   - per-plugin tags WITHOUT the minimal base = full build (the #1239
//     design-point-6 footgun, asserted rather than warned);
//   - a tag naming a plugin outside the inspected universe fails actionably.
func expectedSetFromTags(insp *pluginsInspect, tags string) ([]string, error) {
	// The accept-list: canonical tag spellings derived from the oracle.
	canonical := map[string]string{} // tag -> plugin name
	for _, name := range insp.universe() {
		canonical["ros_plugin_"+strings.ReplaceAll(name, "-", "_")] = name
	}
	hasMinimal := false
	want := map[string]bool{}
	// Separators mirror the shell helper exactly: tr ',' ' ' followed by
	// default IFS word-splitting (space/tab/newline). CR is deliberately
	// NOT a separator — the shell's IFS does not split on it, so a
	// CR-joined pair is one unknown token in both implementations.
	for _, tag := range strings.FieldsFunc(tags, func(r rune) bool {
		return r == ',' || r == ' ' || r == '\t' || r == '\n'
	}) {
		switch {
		case tag == "ros_plugins_minimal":
			hasMinimal = true
		case canonical[tag] != "":
			want[canonical[tag]] = true
		default:
			return nil, fmt.Errorf("unknown build tag %q in --expect-tags; expected "+
				"ros_plugins_minimal and/or ros_plugin_<name> tags (underscore spelling: "+
				"ros_plugin_cluster_quota, not ros_plugin_cluster-quota)", tag)
		}
	}
	if !hasMinimal {
		// No minimal base: the build is full, regardless of per-plugin tags.
		return insp.universe(), nil
	}
	want["container"] = true
	want["namespace"] = true
	out := make([]string, 0, len(want))
	for name := range want {
		out = append(out, name)
	}
	sort.Strings(out)
	return out, nil
}

func newPluginsCmd() *cobra.Command {
	var (
		imageRef   string
		binaryPath string
		format     string
		expect     string
		expectTags string
	)
	cmd := &cobra.Command{
		Use:   "plugins",
		Short: "Inspect a server binary or image's compiled-in plugin set",
		Long: `Inspect which plugins a rosocp binary or container image has compiled in.

Run bare, this prints robne's own JSON envelope capabilities: robne is
registry-independent by design (#1239 ruling 3) — it links zero server
registry code, its table is always full, and plugin build tags do not
affect it. To read a SERVER's compiled_in/unavailable sets, point at one:

  robne plugins --image quay.io/pgarciaq/ros-ocp-backend:phase17-20270102-075916-520373e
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

Assertions (require --image or --binary):

  --expect container,namespace,vm
      Exact compiled_in equality against a plugin-NAME list
      (order/whitespace-insensitive).

  --expect-tags "ros_plugins_minimal,ros_plugin_vm"
      PLUGIN_TAGS-style semantics: an explicitly empty value means the
      full build; ros_plugins_minimal means {container, namespace} plus
      additions; per-plugin tags without the minimal base mean the full
      build (the #1239 footgun, asserted); tags naming plugins the
      inspected binary does not know fail actionably. The inspected
      binary is the universe oracle — this CLI carries no second catalog.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			// Flag validation before any execution.
			if format != "text" && format != "json" {
				return fmt.Errorf("--format must be text or json, got %q", format)
			}
			assertions := 0
			if cmd.Flags().Changed("expect") {
				assertions++
			}
			if cmd.Flags().Changed("expect-tags") {
				assertions++
			}
			if assertions > 1 {
				return fmt.Errorf("pass only one of --expect or --expect-tags")
			}
			if imageRef != "" && binaryPath != "" {
				return fmt.Errorf("pass only one of --image or --binary")
			}
			if assertions == 1 && imageRef == "" && binaryPath == "" {
				return fmt.Errorf("--expect/--expect-tags require --image or --binary")
			}
			if imageRef != "" && strings.HasPrefix(imageRef, "-") {
				return fmt.Errorf(
					"--image value %q starts with '-' and could be read as a runtime option; "+
						"pass a real image reference", imageRef)
			}

			var (
				insp    *pluginsInspect
				rawJSON string
				err     error
			)
			switch {
			case imageRef != "":
				rt, rterr := containerRuntime()
				if rterr != nil {
					return rterr
				}
				// The "--" terminates the runtime's option parsing so an
				// image reference can never be read as a podman/docker flag.
				insp, rawJSON, err = runPluginsInspect(
					[]string{rt, "run", "--rm", "--entrypoint", "/rosocp", "--", imageRef, "plugins"},
					fmt.Sprintf("running %s (pulling %s first if not present)...", rt, imageRef),
					cmd.ErrOrStderr(),
				)
			case binaryPath != "":
				insp, rawJSON, err = runPluginsInspect(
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
			if cmd.Flags().Changed("expect") {
				if aerr := assertExpected(insp, expect); aerr != nil {
					return aerr
				}
			}
			if cmd.Flags().Changed("expect-tags") {
				want, terr := expectedSetFromTags(insp, expectTags)
				if terr != nil {
					return terr
				}
				if aerr := assertExpected(insp, strings.Join(want, ",")); aerr != nil {
					return fmt.Errorf("--expect-tags mismatch: %v", aerr)
				}
			}
			return writePluginsInspect(cmd.OutOrStdout(), insp, rawJSON, format)
		},
	}
	cmd.Flags().StringVar(&imageRef, "image", "",
		"container image reference to inspect (requires podman or docker on PATH)")
	cmd.Flags().StringVar(&binaryPath, "binary", "",
		"path to a host-runnable rosocp binary (realistically Linux)")
	cmd.Flags().StringVar(&format, "format", "text", "output format: text or json")
	cmd.Flags().StringVar(&expect, "expect", "",
		"comma-separated plugin names; exit non-zero unless compiled_in matches exactly")
	cmd.Flags().StringVar(&expectTags, "expect-tags", "",
		"PLUGIN_TAGS-style build tags (empty = full build; ros_plugins_minimal = container+namespace+additions); "+
			"the inspected binary is the validity oracle")
	return cmd
}
