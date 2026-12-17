package acpserver

import (
	"os"
	"path/filepath"
	"strings"
)

// withoutInstalledBinary drops from PATH every directory that holds a
// studio-agent executable, so a test that scripts `studio-agent ...` has to
// build or provide its own binary and fails the same way on every machine.
func withoutInstalledBinary() {
	var keep []string
	for _, dir := range filepath.SplitList(os.Getenv("PATH")) {
		if fi, err := os.Stat(filepath.Join(dir, "studio-agent")); err == nil && !fi.IsDir() && fi.Mode()&0o111 != 0 {
			continue
		}
		keep = append(keep, dir)
	}
	os.Setenv("PATH", strings.Join(keep, string(os.PathListSeparator)))
}
