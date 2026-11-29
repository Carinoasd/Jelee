package gittest

import (
	"os"
	"os/exec"
	"strings"
	"testing"
)

func TestMain(m *testing.M) { Main(m) }

func TestGitVariable(t *testing.T) {
	for kv, want := range map[string]bool{
		"GIT_DIR=/repo/.git":    true,
		"git_index_file=x":      true, // Windows names are case-insensitive
		"GIT_CONFIG_GLOBAL=":    true,
		"GITHUB_TOKEN=x":        false,
		"PATH=/usr/bin":         false,
		"=C:=C:\\work":          false, // per-drive directory entry on Windows
		"XDG_CONFIG_HOME=/home": false,
	} {
		if _, got := gitVariable(kv); got != want {
			t.Errorf("gitVariable(%q) = %t, want %t", kv, got, want)
		}
	}
}

// State must notice what an unisolated fixture did to the caller: `git init`
// of a scratch directory with the hook's variables re-initialises the
// caller's repository and turns it bare.
func TestStateNoticesHookWrites(t *testing.T) {
	caller := NewCaller(t)
	before := caller.State(t)
	cmd := exec.Command("git", "init", "-q", t.TempDir())
	cmd.Env = append(os.Environ(), caller.HookEnv()...)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git init: %v %s", err, out)
	}
	if after := caller.State(t); after == before || !strings.Contains(after, "bare = true") {
		t.Fatalf("state before and after:\n%s\n%s", before, after)
	}
}
