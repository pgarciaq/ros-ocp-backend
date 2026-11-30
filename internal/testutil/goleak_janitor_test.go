// Copyright 2026 Red Hat Inc.
// SPDX-License-Identifier: Apache-2.0
package testutil

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/hashicorp/golang-lru/v2/expirable"
	"go.uber.org/goleak"
)

// gateFiles is every package-level goleak gate in the repo that has to ignore
// the expirable janitor. Kept explicit so a new gate cannot arrive without the
// ignore, and so a deliberate removal makes this list change too.
var gateFiles = []string{
	"internal/api/testmain_test.go",
	"internal/api/middleware/testmain_test.go",
	"internal/cache/testmain_test.go",
	"internal/clustercache/testmain_test.go",
	"internal/costdata/testmain_test.go",
	"internal/engine/testmain_test.go",
	"internal/engine/gpu/main_test.go",
	"internal/fleetsummary/testmain_test.go",
	"internal/ingestion/pipeline_business_hours_test.go",
	"internal/services/testmain_test.go",
}

var (
	anyFunctionRe = regexp.MustCompile(`goleak\.IgnoreAnyFunction\("([^"]+)"\)`)
	// janitorBody matches the goroutine body frame, e.g.
	// "github.com/hashicorp/golang-lru/v2/expirable.NewLRU[...].func1()".
	janitorBodyRe = regexp.MustCompile(`(?m)^(\S*expirable\S*\.func\d+)\(\)$`)
	// gateScanRoot is the repo root as seen from this package's directory.
	gateScanRoot = filepath.Join("..", "..")
)

// TestExpirableJanitorIgnoredInBothRestingStates pins the reason the gates use
// IgnoreAnyFunction rather than IgnoreTopFunction (#987):
//
//   - a fresh cache leaves the janitor parked on its ticker ("select"), and
//     only its body frame is on the stack there;
//   - once a bucket has to wait for entries to expire the janitor sleeps up to
//     a tick inside deleteExpired, and its top frame is time.Sleep.
//
// An ignore must therefore name a frame that exists in BOTH states. The gate
// options are checked against live stacks captured here, so an upstream rename
// (the name carries Go's "[...]" type arguments) fails this test instead of
// letting the CI flake come back silently.
func TestExpirableJanitorIgnoredInBothRestingStates(t *testing.T) {
	// A 2s TTL keeps this test quick while leaving the sleeping state far
	// longer than goleak's retry window (measured here at ~443ms), which is
	// what makes the "still reported without options" check deterministic
	// rather than a coin flip. The first sleep arrives up to one TTL after the
	// cache is created: the janitor starts at bucket 0 and writes land in the
	// bucket it reaches last.
	l := expirable.NewLRU[string, int](8, nil, 2*time.Second)

	// Pin the ticker state by its name: a goroutine caught between creation and
	// its first run reports the body as "gowrap1" (observed on Go 1.27), which
	// has not entered the cache's loop yet and is not a resting state.
	selectStack := waitForJanitorStack(t, 5*time.Second, "select", func(s string) bool {
		return strings.Contains(s, "[select]:")
	})
	sleepStack, stopWriter := driveJanitorToSleep(t, l)
	defer stopWriter()

	body := janitorBodyRe.FindStringSubmatch(sleepStack)
	if body == nil {
		t.Fatalf("no goroutine body frame in the captured sleep stack:\n%s", sleepStack)
	}
	name := body[1]

	// The sleeping janitor must genuinely be visible to goleak, otherwise the
	// green check below would prove nothing. The writer is still running here,
	// which keeps the janitor in the sleeping state.
	if err := goleak.Find(); err == nil || !strings.Contains(err.Error(), name) {
		t.Fatalf("the sleeping janitor is not reported by goleak without options (err=%v); sleep stack:\n%s", err, sleepStack)
	}

	// A frame present in both states is what makes one ignore enough.
	if !stackHasFunc(selectStack, name) || !stackHasFunc(sleepStack, name) {
		t.Fatalf("frame %q is not in both resting states; select stack:\n%s\nsleep stack:\n%s", name, selectStack, sleepStack)
	}

	// Stop writing before the green check: the remaining sleep is still long
	// enough for the check to run, and returning early keeps it honest about
	// what the option covers rather than about retry timing.
	stopWriter()

	// IgnoreAnyFunction on that frame must silence the janitor while it sleeps.
	err := goleak.Find(goleak.IgnoreAnyFunction(name))
	if err != nil && strings.Contains(err.Error(), name) {
		t.Fatalf("IgnoreAnyFunction(%q) still reports the janitor:\n%v", name, err)
	}

	// And every gate has to configure exactly that kind of ignore.
	for _, rel := range gateFiles {
		gates := readGateOptions(t, filepath.Join(gateScanRoot, rel))
		var covered []string
		for _, g := range gates {
			if stackHasFunc(selectStack, g) && stackHasFunc(sleepStack, g) {
				covered = append(covered, g)
			}
		}
		if len(covered) == 0 {
			t.Fatalf("%s does not ignore the expirable janitor in both resting states\n"+
				"  IgnoreAnyFunction options: %v\n"+
				"  frame to use: %q (present in both states)\n"+
				"  select stack:\n%s\n  sleep stack:\n%s",
				rel, gates, name, selectStack, sleepStack)
		}
	}
}

// readGateOptions returns the function names passed to goleak.IgnoreAnyFunction
// in a gate file.
func readGateOptions(t *testing.T, path string) []string {
	t.Helper()
	src, err := os.ReadFile(filepath.Clean(path))
	if err != nil {
		t.Fatalf("read gate %s: %v", path, err)
	}
	var out []string
	for _, m := range anyFunctionRe.FindAllStringSubmatch(string(src), -1) {
		out = append(out, m[1])
	}
	return out
}

// waitForJanitorStack returns the janitor's stack once want holds, naming the
// state it waited for in the failure.
func waitForJanitorStack(t *testing.T, timeout time.Duration, state string, want func(string) bool) string {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if s := expirableJanitorStack(); s != "" && want(s) {
			return s
		}
		time.Sleep(2 * time.Millisecond)
	}
	t.Fatalf("janitor never observed in the %s state within %v", state, timeout)
	return ""
}

// driveJanitorToSleep keeps writing into the cache until the janitor is caught
// inside deleteExpired's time.Sleep, and returns a stop func that waits for the
// writer to exit.
func driveJanitorToSleep(t *testing.T, l *expirable.LRU[string, int]) (string, func()) {
	t.Helper()
	stop := make(chan struct{})
	exited := make(chan struct{})
	go func() {
		defer close(exited)
		for i := 0; ; i++ {
			select {
			case <-stop:
				return
			default:
				l.Add(strconv.Itoa(i%97), i)
				time.Sleep(5 * time.Millisecond)
			}
		}
	}()
	stack := waitForJanitorStack(t, 10*time.Second, "sleep", func(s string) bool {
		return strings.Contains(s, "deleteExpired") && strings.Contains(s, "time.Sleep")
	})
	var once bool
	return stack, func() {
		if once {
			return
		}
		once = true
		close(stop)
		<-exited
	}
}

// stackHasFunc reports whether the stack contains the named function as a
// frame. Matching the "name(" prefix avoids parsing Go's "[...]" argument
// elision and pointer receivers.
func stackHasFunc(stack, name string) bool {
	for _, line := range strings.Split(stack, "\n") {
		if strings.HasPrefix(line, name+"(") {
			return true
		}
	}
	return false
}

// expirableJanitorStack returns the stack block of the expirable janitor, or ""
// when no janitor goroutine is on the stack.
func expirableJanitorStack() string {
	buf := make([]byte, 1<<20)
	n := runtime.Stack(buf, true)
	for _, g := range strings.Split(string(buf[:n]), "\n\n") {
		if strings.Contains(g, "expirable.NewLRU") && strings.Contains(g, "goroutine ") {
			return g
		}
	}
	return ""
}

// TestGateFilesAreScanned keeps the walk honest: the explicit list and the files
// on disk must agree, so a renamed gate cannot silently drop out of the check.
func TestGateFilesAreScanned(t *testing.T) {
	found := 0
	err := filepath.WalkDir(gateScanRoot, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			switch d.Name() {
			case "vendor", ".git", ".muse", "node_modules":
				return fs.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, "_test.go") {
			return nil
		}
		// This file names the call it looks for, so it must not count itself.
		if filepath.Base(path) == "goleak_janitor_test.go" {
			return nil
		}
		src, err := os.ReadFile(filepath.Clean(path)) //nolint:gosec // G304: repo-local gate files found by the walk above
		if err != nil {
			return err
		}
		if strings.Contains(string(src), "goleak.VerifyTestMain") {
			found++
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk %s: %v", gateScanRoot, err)
	}
	if found != len(gateFiles) {
		t.Fatalf("found %d goleak gates on disk but gateFiles lists %d — update the list so the janitor check covers every gate",
			found, len(gateFiles))
	}
}
