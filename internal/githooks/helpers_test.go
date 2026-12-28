package githooks

import (
	"os"
	"os/exec"
	"strings"
	"testing"
)

// cleanEnv is the environment without GIT_* variables. Variables that point git at another
// repository would make git, or a hook, run in a temporary directory act on that repository.
func cleanEnv() []string {
	var env []string
	for _, kv := range os.Environ() {
		if k, _, _ := strings.Cut(kv, "="); !strings.HasPrefix(k, "GIT_") {
			env = append(env, kv)
		}
	}
	return env
}

// runIn runs a command in dir with cleanEnv and returns its exit code and combined output.
func runIn(t *testing.T, dir string, stdin string, name string, args ...string) (int, string) {
	t.Helper()
	cmd := exec.Command(name, args...)
	cmd.Dir = dir
	cmd.Env = cleanEnv()
	cmd.Stdin = strings.NewReader(stdin)
	out, err := cmd.CombinedOutput()
	if err == nil {
		return 0, string(out)
	}
	ee, ok := err.(*exec.ExitError)
	if !ok {
		t.Fatal(err)
	}
	return ee.ExitCode(), string(out)
}

// mustRun is runIn that fails the test on a non-zero exit.
func mustRun(t *testing.T, dir string, name string, args ...string) {
	t.Helper()
	if code, out := runIn(t, dir, "", name, args...); code != 0 {
		t.Fatalf("%s %v: exit %d\n%s", name, args, code, out)
	}
}
