package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"fmt"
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
