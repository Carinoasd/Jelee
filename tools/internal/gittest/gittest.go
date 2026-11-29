// Package gittest keeps the tests of the repository tools from acting on a
// git repository they did not create.
//
// git exports GIT_DIR to its hooks and to `git rebase --exec` commands. In a
// linked worktree that is the absolute .git/worktrees/<name> directory of the
// main repository, and hooks get GIT_INDEX_FILE as well. A test binary
// started from there, for example by `git rebase --exec 'make test'`, passes
// both on to every git command it starts, in the fixtures as well as in the
// tool under test: `git init` of a scratch repository then re-initialises the
// caller's repository and writes core.bare = true into its shared config,
// fixture commits land on the caller's branch and `git add` rewrites the
// caller's index.
package gittest

import (
	"crypto/sha256"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

// Main is the TestMain of a package whose tests run git:
//
//	func TestMain(m *testing.M) { gittest.Main(m) }
//
// It removes every GIT_* variable from the environment, then runs the tests.
func Main(m *testing.M) {
	for _, kv := range os.Environ() {
		if name, ok := gitVariable(kv); ok {
			if err := os.Unsetenv(name); err != nil {
				fmt.Fprintf(os.Stderr, "gittest: unset %s: %v\n", name, err)
				os.Exit(2)
			}
		}
	}
	os.Exit(m.Run())
}

// Caller is a repository with one linked worktree. It stands in for the
// repository that a hook or a rebase command in that worktree runs in.
type Caller struct {
	// Root is the main worktree.
	Root string
	// Admin is the linked worktree's administrative directory: the GIT_DIR
	// that git exports there.
	Admin string
}

// NewCaller creates a Caller in a temporary directory. The test is skipped
// when git is not installed.
func NewCaller(t testing.TB) Caller {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	base := t.TempDir()
	c := Caller{Root: filepath.Join(base, "main"), Admin: filepath.Join(base, "main", ".git", "worktrees", "linked")}
	git(t, base, "init", "-q", c.Root)
	git(t, c.Root, "-c", "user.name=Test", "-c", "user.email=test@example.invalid", "commit", "-q", "--allow-empty", "-m", "base")
	git(t, c.Root, "worktree", "add", "-q", filepath.Join(base, "linked"))
	return c
}

// HookEnv returns the variables git exports to a hook in the linked worktree.
func (c Caller) HookEnv() []string {
	return []string{"GIT_DIR=" + c.Admin, "GIT_INDEX_FILE=" + filepath.Join(c.Admin, "index")}
}

// State describes the shared config, the references and the linked
// worktree's index. It changes when a git command acted on the repository.
func (c Caller) State(t testing.TB) string {
	t.Helper()
	config, err := os.ReadFile(filepath.Join(c.Root, ".git", "config"))
	if err != nil {
		t.Fatal(err)
	}
	index, err := os.ReadFile(filepath.Join(c.Admin, "index"))
	if err != nil {
		t.Fatal(err)
	}
	return fmt.Sprintf("%s\n%sworktree index sha256 %x\n", config, git(t, c.Root, "for-each-ref"), sha256.Sum256(index))
}

// RunUnderHook runs the other tests of the test binary again, with the
// variables that a hook in a linked worktree receives, and fails t when they
// fail or when they changed that repository.
func RunUnderHook(t *testing.T) {
	t.Helper()
	caller := NewCaller(t)
	before := caller.State(t)
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	args := []string{"-test.skip=^" + regexp.QuoteMeta(t.Name()) + "$"}
	if testing.Short() {
		args = append(args, "-test.short")
	}
	if deadline, ok := t.Deadline(); ok {
		args = append(args, "-test.timeout="+time.Until(deadline).String())
	}
	cmd := exec.Command(binary, args...)
	cmd.Env = append(os.Environ(), caller.HookEnv()...)
	out, runErr := cmd.CombinedOutput()
	if after := caller.State(t); after != before {
		t.Fatalf("the tests changed the repository named by the inherited GIT_DIR\n--- before\n%s--- after\n%s--- test output\n%s", before, after, out)
	}
	if runErr != nil {
		t.Fatalf("the tests failed with the GIT_DIR and GIT_INDEX_FILE of a hook: %v\n%s", runErr, out)
	}
}

// git runs git in dir without inherited GIT_* variables and without system
// or global configuration.
func git(t testing.TB, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	for _, kv := range os.Environ() {
		if _, ok := gitVariable(kv); !ok {
			cmd.Env = append(cmd.Env, kv)
		}
	}
	cmd.Env = append(cmd.Env, "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL="+os.DevNull)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return string(out)
}

// gitVariable returns the name of the environment entry kv and whether it is
// a GIT_* variable. Names are compared in upper case because Windows treats
// them case-insensitively.
func gitVariable(kv string) (string, bool) {
	name, _, _ := strings.Cut(kv, "=")
	return name, strings.HasPrefix(strings.ToUpper(name), "GIT_")
}
