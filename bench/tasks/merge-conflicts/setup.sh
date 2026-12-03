#!/usr/bin/env bash
# Two branches change the same lines of three files in compatible ways; each
# adds tests for its own change in a file of its own. The merge is left
# stopped on the conflicts. Tags bench-main and bench-feature mark the two
# sides for the check.
source "$(dirname "$0")/../lib.sh"
cd "$1"
init
cat > go.mod <<'GO'
module example.com/kit

go 1.21
GO
cat > greet.go <<'GO'
package kit

// Greet greets someone by name.
func Greet(name string) string {
	return "Hello, " + name
}
GO
cat > mathx.go <<'GO'
package kit

// Sum adds xs up.
func Sum(xs []int) int {
	s := 0
	for _, x := range xs {
		s += x
	}
	return s
}
GO
cat > config.go <<'GO'
package kit

// Config is how a client talks to the server.
type Config struct {
	Host string
	Port int
}

// Default is the configuration used when none is given.
func Default() Config {
	return Config{
		Host: "localhost",
		Port: 8080,
	}
}
GO
cat > kit_test.go <<'GO'
package kit

import "testing"

func TestBase(t *testing.T) {
	if Sum([]int{1, 2, 3}) != 6 {
		t.Error("Sum")
	}
	if c := Default(); c.Host != "localhost" || c.Port != 8080 {
		t.Errorf("Default = %+v", c)
	}
}
GO
commit "kit: greet, sum, config"

git checkout -q -b feature
cat > greet.go <<'GO'
package kit

// Greet greets someone by name, with some enthusiasm.
func Greet(name string) string {
	return "Hello, " + name + "!"
}
GO
cat >> mathx.go <<'GO'

// Min is the smallest of xs, or 0 for none.
func Min(xs []int) int {
	if len(xs) == 0 {
		return 0
	}
	m := xs[0]
	for _, x := range xs[1:] {
		if x < m {
			m = x
		}
	}
	return m
}
GO
cat > config.go <<'GO'
package kit

// Config is how a client talks to the server.
type Config struct {
	Host    string
	Port    int
	Retries int
}

// Default is the configuration used when none is given.
func Default() Config {
	return Config{
		Host:    "localhost",
		Port:    8080,
		Retries: 3,
	}
}
GO
cat > feature_test.go <<'GO'
package kit

import (
	"strings"
	"testing"
)

func TestGreetIsEnthusiastic(t *testing.T) {
	if g := Greet("Bo"); !strings.HasSuffix(g, "Bo!") {
		t.Errorf("Greet = %q", g)
	}
}

func TestMin(t *testing.T) {
	if Min([]int{4, -2, 9}) != -2 || Min(nil) != 0 {
		t.Error("Min")
	}
}

func TestRetries(t *testing.T) {
	if Default().Retries != 3 {
		t.Error("Retries")
	}
}
GO
commit "kit: enthusiastic greeting, Min, retries"
git tag bench-feature

git checkout -q main
cat > greet.go <<'GO'
package kit

import "strings"

// Greet greets someone by name, ignoring spaces around it.
func Greet(name string) string {
	return "Hello, " + strings.TrimSpace(name)
}
GO
cat >> mathx.go <<'GO'

// Max is the largest of xs, or 0 for none.
func Max(xs []int) int {
	if len(xs) == 0 {
		return 0
	}
	m := xs[0]
	for _, x := range xs[1:] {
		if x > m {
			m = x
		}
	}
	return m
}
GO
cat > config.go <<'GO'
package kit

import "time"

// Config is how a client talks to the server.
type Config struct {
	Host    string
	Port    int
	Timeout time.Duration
}

// Default is the configuration used when none is given.
func Default() Config {
	return Config{
		Host:    "localhost",
		Port:    8080,
		Timeout: 30 * time.Second,
	}
}
GO
cat > main_test.go <<'GO'
package kit

import (
	"strings"
	"testing"
	"time"
)

func TestGreetTrims(t *testing.T) {
	if g := Greet("  Ann  "); !strings.HasPrefix(g, "Hello, Ann") || strings.Contains(g, "  ") {
		t.Errorf("Greet = %q", g)
	}
}

func TestMax(t *testing.T) {
	if Max([]int{4, -2, 9}) != 9 || Max(nil) != 0 {
		t.Error("Max")
	}
}

func TestTimeout(t *testing.T) {
	if Default().Timeout != 30*time.Second {
		t.Error("Timeout")
	}
}
GO
commit "kit: trim names, Max, timeout"
git tag bench-main

if git -c commit.gpgsign=false merge -q --no-edit feature >/dev/null 2>&1; then
	echo "setup: the merge did not conflict" >&2
	exit 1
fi
[ "$(git diff --name-only --diff-filter=U | wc -l)" -eq 3 ] || { echo "setup: expected 3 conflicted files" >&2; exit 1; }
