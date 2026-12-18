package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// fakeRelease writes a release directory the way install.sh expects it, with a
// "studio-agent" that is a shell script, and returns its file:// URL.
func fakeRelease(t *testing.T, name string) string {
	t.Helper()
	dir := t.TempDir()
	script := []byte("#!/bin/sh\necho 'studio-agent fake-1.2.3'\n")
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	if err := tw.WriteHeader(&tar.Header{Name: "studio-agent", Mode: 0o755, Size: int64(len(script))}); err != nil {
		t.Fatal(err)
	}
	tw.Write(script)
	tw.Close()
	gz.Close()
	if err := os.WriteFile(filepath.Join(dir, name), buf.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(buf.Bytes())
	sums := fmt.Sprintf("%x  %s\n%x  other.tar.gz\n", sum, name, sum)
	if err := os.WriteFile(filepath.Join(dir, "checksums.txt"), []byte(sums), 0o644); err != nil {
		t.Fatal(err)
	}
	return dir
}

// addTUI adds a studio-agent-tui archive to a fake release and lists it in
// checksums.txt, with the checksum "sum" when given.
func addTUI(t *testing.T, release, sum string) {
	t.Helper()
	const name = "studio-agent-tui_1.2.3_linux_amd64.tar.gz"
	script := []byte("#!/bin/sh\necho 'studio-agent-tui fake'\n")
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	if err := tw.WriteHeader(&tar.Header{Name: "studio-agent-tui", Mode: 0o755, Size: int64(len(script))}); err != nil {
		t.Fatal(err)
	}
	tw.Write(script)
	tw.Close()
	gz.Close()
	if err := os.WriteFile(filepath.Join(release, name), buf.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	if sum == "" {
		sum = fmt.Sprintf("%x", sha256.Sum256(buf.Bytes()))
	}
	f, err := os.OpenFile(filepath.Join(release, "checksums.txt"), os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	fmt.Fprintf(f, "%s  %s\n", sum, name)
}

func runInstall(t *testing.T, release, installDir string, env ...string) (string, error) {
	t.Helper()
	cmd := exec.Command("sh", "../../install.sh")
	cmd.Env = append(os.Environ(),
		"STUDIO_AGENT_BASE_URL=file://"+release,
		"STUDIO_AGENT_VERSION=v1.2.3",
		"INSTALL_DIR="+installDir,
		"STUDIO_AGENT_OS=linux",
		"STUDIO_AGENT_ARCH=x86_64",
	)
	cmd.Env = append(cmd.Env, env...)
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func TestInstallScript(t *testing.T) {
	if _, err := exec.LookPath("curl"); err != nil {
		t.Fatal("the install script test needs curl (file:// downloads)")
	}
	const archive = "studio-agent_1.2.3_linux_amd64.tar.gz"

	t.Run("installs", func(t *testing.T) {
		release := fakeRelease(t, archive)
		dest := filepath.Join(t.TempDir(), "bin")
		out, err := runInstall(t, release, dest)
		if err != nil {
			t.Fatalf("install failed: %v\n%s", err, out)
		}
		if !strings.Contains(out, "studio-agent fake-1.2.3") {
			t.Errorf("version not printed:\n%s", out)
		}
		if !strings.Contains(out, "not on your PATH") {
			t.Errorf("no PATH hint:\n%s", out)
		}
		info, err := os.Stat(filepath.Join(dest, "studio-agent"))
		if err != nil || info.Mode()&0o111 == 0 {
			t.Errorf("binary not installed and executable: %v", err)
		}
	})

	t.Run("installs the terminal client too", func(t *testing.T) {
		release := fakeRelease(t, archive)
		addTUI(t, release, "")
		dest := filepath.Join(t.TempDir(), "bin")
		out, err := runInstall(t, release, dest)
		if err != nil {
			t.Fatalf("install failed: %v\n%s", err, out)
		}
		for _, n := range []string{"studio-agent", "studio-agent-tui"} {
			info, err := os.Stat(filepath.Join(dest, n))
			if err != nil || info.Mode()&0o111 == 0 {
				t.Errorf("%s not installed and executable: %v\n%s", n, err, out)
			}
		}
	})

	t.Run("STUDIO_AGENT_TUI=0 skips the terminal client", func(t *testing.T) {
		release := fakeRelease(t, archive)
		addTUI(t, release, "")
		dest := filepath.Join(t.TempDir(), "bin")
		out, err := runInstall(t, release, dest, "STUDIO_AGENT_TUI=0")
		if err != nil {
			t.Fatalf("install failed: %v\n%s", err, out)
		}
		if _, err := os.Stat(filepath.Join(dest, "studio-agent-tui")); err == nil {
			t.Error("studio-agent-tui installed despite STUDIO_AGENT_TUI=0")
		}
		if _, err := os.Stat(filepath.Join(dest, "studio-agent")); err != nil {
			t.Errorf("studio-agent not installed: %v", err)
		}
	})

	t.Run("a release without the terminal client installs the agent", func(t *testing.T) {
		release := fakeRelease(t, archive)
		dest := filepath.Join(t.TempDir(), "bin")
		out, err := runInstall(t, release, dest)
		if err != nil || !strings.Contains(out, "has no studio-agent-tui") {
			t.Fatalf("want a note and success, got err=%v\n%s", err, out)
		}
		if _, err := os.Stat(filepath.Join(dest, "studio-agent")); err != nil {
			t.Errorf("studio-agent not installed: %v", err)
		}
	})

	t.Run("a bad terminal client checksum installs nothing", func(t *testing.T) {
		release := fakeRelease(t, archive)
		addTUI(t, release, strings.Repeat("0", 64))
		dest := filepath.Join(t.TempDir(), "bin")
		out, err := runInstall(t, release, dest)
		if err == nil || !strings.Contains(out, "checksum mismatch for studio-agent-tui") {
			t.Fatalf("want a checksum failure, got err=%v\n%s", err, out)
		}
		for _, n := range []string{"studio-agent", "studio-agent-tui"} {
			if _, err := os.Stat(filepath.Join(dest, n)); err == nil {
				t.Errorf("%s installed despite the mismatch", n)
			}
		}
	})

	t.Run("bad checksum", func(t *testing.T) {
		release := fakeRelease(t, archive)
		bad := strings.Repeat("0", 64) + "  " + archive + "\n"
		if err := os.WriteFile(filepath.Join(release, "checksums.txt"), []byte(bad), 0o644); err != nil {
			t.Fatal(err)
		}
		dest := filepath.Join(t.TempDir(), "bin")
		out, err := runInstall(t, release, dest)
		if err == nil || !strings.Contains(out, "checksum mismatch") {
			t.Fatalf("want a checksum failure, got err=%v\n%s", err, out)
		}
		if _, err := os.Stat(filepath.Join(dest, "studio-agent")); err == nil {
			t.Error("binary installed despite the mismatch")
		}
	})

	t.Run("unknown architecture", func(t *testing.T) {
		release := fakeRelease(t, archive)
		dest := filepath.Join(t.TempDir(), "bin")
		out, err := runInstall(t, release, dest, "STUDIO_AGENT_ARCH=riscv64")
		if err == nil || !strings.Contains(out, "no build for architecture 'riscv64'") {
			t.Fatalf("want an architecture refusal, got err=%v\n%s", err, out)
		}
		if _, err := os.Stat(filepath.Join(dest, "studio-agent")); err == nil {
			t.Error("binary installed for an unknown architecture")
		}
	})

	t.Run("unknown OS", func(t *testing.T) {
		release := fakeRelease(t, archive)
		out, err := runInstall(t, release, t.TempDir(), "STUDIO_AGENT_OS=windows")
		if err == nil || !strings.Contains(out, "no build for operating system 'windows'") {
			t.Fatalf("want an OS refusal, got err=%v\n%s", err, out)
		}
	})
}

// toolsWithout returns a PATH directory holding the tools the script needs,
// except those named in skip.
func toolsWithout(t *testing.T, skip ...string) string {
	t.Helper()
	dir := t.TempDir()
	for _, n := range []string{"sh", "sed", "tr", "head", "awk", "tar", "mktemp", "rm", "cp", "chmod", "mv", "mkdir", "uname", "sha256sum", "shasum", "curl", "wget", "cat", "dirname"} {
		skipped := false
		for _, s := range skip {
			skipped = skipped || s == n
		}
		if p, err := exec.LookPath(n); err == nil && !skipped {
			os.Symlink(p, filepath.Join(dir, n))
		}
	}
	return dir
}

func TestInstallLatestLookup(t *testing.T) {
	const archive = "studio-agent_1.2.3_linux_amd64.tar.gz"
	mux := http.NewServeMux()
	mux.HandleFunc("/releases/latest", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/releases/tag/v1.2.3", http.StatusFound)
	})
	mux.HandleFunc("/releases/tag/", func(w http.ResponseWriter, r *http.Request) {})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	dead := httptest.NewServer(http.NotFoundHandler())
	defer dead.Close()

	t.Run("curl", func(t *testing.T) {
		path := toolsWithout(t, "wget")
		release := fakeRelease(t, archive)
		out, _ := runInstall(t, release, filepath.Join(t.TempDir(), "bin"),
			"STUDIO_AGENT_VERSION=", "STUDIO_AGENT_BASE_URL=",
			"STUDIO_AGENT_RELEASES_URL="+srv.URL+"/releases", "PATH="+path)
		if !strings.Contains(out, "Downloading studio-agent v1.2.3 for") {
			t.Errorf("tag not taken from the redirect:\n%s", out)
		}
	})

	// wget may not be installed, so a stand-in prints the server response the
	// way "wget --max-redirect=0 --server-response" does (on stderr, exit 8).
	t.Run("wget", func(t *testing.T) {
		curl, err := exec.LookPath("curl")
		if err != nil {
			t.Fatal("needs curl")
		}
		path := toolsWithout(t, "curl", "wget")
		fake := "#!/bin/sh\nfor a; do url=$a; done\n" +
			curl + " -s -D - -o /dev/null \"$url\" | sed 's/^/  /' >&2\nexit 8\n"
		if err := os.WriteFile(filepath.Join(path, "wget"), []byte(fake), 0o755); err != nil {
			t.Fatal(err)
		}
		release := fakeRelease(t, archive)
		out, _ := runInstall(t, release, filepath.Join(t.TempDir(), "bin"),
			"STUDIO_AGENT_VERSION=", "STUDIO_AGENT_BASE_URL=",
			"STUDIO_AGENT_RELEASES_URL="+srv.URL+"/releases", "PATH="+path)
		if !strings.Contains(out, "Downloading studio-agent v1.2.3 for") {
			t.Errorf("tag not taken from the Location header:\n%s", out)
		}
	})

	t.Run("failure", func(t *testing.T) {
		release := fakeRelease(t, archive)
		out, err := runInstall(t, release, t.TempDir(),
			"STUDIO_AGENT_VERSION=", "STUDIO_AGENT_BASE_URL=",
			"STUDIO_AGENT_RELEASES_URL="+dead.URL+"/releases")
		want := "set STUDIO_AGENT_VERSION to a release from https://github.com/chrisophus/studio-agent/releases"
		if err == nil || !strings.Contains(out, want) {
			t.Fatalf("want the new message, got err=%v\n%s", err, out)
		}
	})
}
