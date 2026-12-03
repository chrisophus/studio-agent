# The correct change for merge-conflicts, run in its work directory.
set -euo pipefail
cat > greet.go <<'GO'
package kit

import "strings"

// Greet greets someone by name, ignoring spaces around it, with some
// enthusiasm.
func Greet(name string) string {
	return "Hello, " + strings.TrimSpace(name) + "!"
}
GO
git show bench-main:mathx.go > mathx.go
git show bench-feature:mathx.go | sed -n '/^\/\/ Min is/,$p' | sed '1s/^/\n/' >> mathx.go
cat > config.go <<'GO'
package kit

import "time"

// Config is how a client talks to the server.
type Config struct {
	Host    string
	Port    int
	Timeout time.Duration
	Retries int
}

// Default is the configuration used when none is given.
func Default() Config {
	return Config{
		Host:    "localhost",
		Port:    8080,
		Timeout: 30 * time.Second,
		Retries: 3,
	}
}
GO
git add greet.go mathx.go config.go
