package agent

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"syscall"
)

// Every write the agent makes in a session directory goes through this file.
// With --sandbox, commands can write to the session directory too, and the
// agent writes outside the box: a command could plant a symlink (or a hard
// link) where the agent is about to write, and the agent would write through
// it to a file the box was meant to keep from the command. So these helpers
// never follow a link and refuse a target that is not a regular file.
//
// A new file is made under a random name with O_EXCL and renamed over the
// entry, which replaces a link instead of following it and fails on a
// directory. An append opens the entry with O_NOFOLLOW and refuses what is not
// a regular file with one name. All paths are relative to a directory the
// caller trusts (base) and are resolved with os.Root, which cannot leave it.
// internal/agent's TestSessionFilesGoThroughSafeFile fails when another writer
// skips them.
//
// Reads follow the same rule (openIn, readFileIn): a link in a session file's
// place, or in any directory of its path, would have the agent read a file from
// outside the session and show it to the model or copy it into a fork. A file
// the agent made itself and still has open (a command's log) is read through
// that handle instead of being opened again.

// openRoot opens base and then each directory of dir below it (a slash path,
// "." for base itself), making the ones that are missing. One that is a link or a
// file is an error.
func openRoot(base, dir string) (*os.Root, error) {
	return walkRoot(base, dir, subRoot)
}

// walkRoot opens base and then each directory of dir below it, with step
// opening one directory in the one above it. Only the last stays open.
func walkRoot(base, dir string, step func(root *os.Root, name string) (*os.Root, error)) (*os.Root, error) {
	root, err := os.OpenRoot(base)
	if err != nil {
		return nil, err
	}
	for _, part := range splitPath(dir) {
		next, err := step(root, part)
		root.Close()
		if err != nil {
			return nil, err
		}
		root = next
	}
	return root, nil
}

func subRoot(root *os.Root, name string) (*os.Root, error) {
	fi, err := root.Lstat(name)
	switch {
	case err == nil && !fi.IsDir():
		return nil, fmt.Errorf("%s in %s is a link or not a directory; not writing there", name, root.Name())
	case errors.Is(err, fs.ErrNotExist):
		if err := root.Mkdir(name, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
			return nil, err
		}
	case err != nil:
		return nil, err
	}
	return root.OpenRoot(name)
}

func splitPath(p string) []string {
	var parts []string
	for p = path.Clean(filepath.ToSlash(p)); p != "." && p != "/"; p = path.Dir(p) {
		parts = append([]string{path.Base(p)}, parts...)
	}
	return parts
}

// regular reports whether f is a regular file with one name. doing is what the
// caller was about to do with it ("writing to it").
func regular(f *os.File, doing string) error {
	fi, err := f.Stat()
	if err != nil {
		return err
	}
	return regularInfo(fi, f.Name(), doing)
}

func regularInfo(fi os.FileInfo, name, doing string) error {
	if !fi.Mode().IsRegular() {
		return fmt.Errorf("%s is not a regular file; not %s", name, doing)
	}
	if st, ok := fi.Sys().(*syscall.Stat_t); ok && st.Nlink > 1 {
		return fmt.Errorf("%s has more than one name; not %s", name, doing)
	}
	return nil
}

// createFile makes base/rel a new empty file, opened for reading and writing (the
// agent reads back what a command wrote to it through this handle), and returns
// it. An entry already there (a file, a link) is replaced, not followed; a
// directory is an error.
func createFile(base, rel string, mode os.FileMode) (*os.File, error) {
	root, err := openRoot(base, path.Dir(filepath.ToSlash(rel)))
	if err != nil {
		return nil, err
	}
	defer root.Close()
	name := path.Base(filepath.ToSlash(rel))
	tmp, f, err := tempInFlag(root, name, mode, os.O_RDWR)
	if err != nil {
		return nil, err
	}
	if err := root.Rename(tmp, name); err != nil {
		f.Close()
		root.Remove(tmp)
		return nil, err
	}
	return f, nil
}

func tempIn(root *os.Root, name string, mode os.FileMode) (string, *os.File, error) {
	return tempInFlag(root, name, mode, os.O_WRONLY)
}

func tempInFlag(root *os.Root, name string, mode os.FileMode, access int) (string, *os.File, error) {
	for range 10 {
		var b [8]byte
		if _, err := rand.Read(b[:]); err != nil {
			return "", nil, err
		}
		tmp := "." + name + "." + hex.EncodeToString(b[:]) + ".tmp"
		f, err := root.OpenFile(tmp, access|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW, mode)
		if errors.Is(err, fs.ErrExist) {
			continue
		}
		return tmp, f, err
	}
	return "", nil, fs.ErrExist
}

// writeFileIn replaces base/rel with data (mode 0o600), through a temporary
// file, so that a reader never sees half of it.
func writeFileIn(base, rel string, data []byte) error {
	root, err := openRoot(base, path.Dir(filepath.ToSlash(rel)))
	if err != nil {
		return err
	}
	defer root.Close()
	name := path.Base(filepath.ToSlash(rel))
	tmp, f, err := tempIn(root, name, 0o600)
	if err != nil {
		return err
	}
	_, err = f.Write(data)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = root.Rename(tmp, name)
	}
	if err != nil {
		root.Remove(tmp)
	}
	return err
}

// appendFileIn appends data to base/rel, which it makes when missing. A link, or
// anything but a regular file, is refused.
func appendFileIn(base, rel string, data []byte) error {
	root, err := openRoot(base, path.Dir(filepath.ToSlash(rel)))
	if err != nil {
		return err
	}
	defer root.Close()
	f, err := root.OpenFile(path.Base(filepath.ToSlash(rel)), os.O_APPEND|os.O_CREATE|os.O_WRONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0o600)
	if err != nil {
		return err
	}
	err = regular(f, "writing to it")
	if err == nil {
		_, err = f.Write(data)
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	return err
}

// openDir opens base and then each directory of dir below it, which must exist
// and must not be a link.
func openDir(base, dir string) (*os.Root, error) {
	return walkRoot(base, dir, subDir)
}

func subDir(root *os.Root, name string) (*os.Root, error) {
	fi, err := root.Lstat(name)
	if err != nil {
		return nil, err
	}
	if !fi.IsDir() {
		return nil, fmt.Errorf("%s in %s is a link or not a directory; not reading there", name, root.Name())
	}
	return root.OpenRoot(name)
}

// openRegular opens name in root for reading, refusing a link and anything but
// a regular file with one name.
func openRegular(root *os.Root, name string) (*os.File, error) {
	f, err := root.OpenFile(name, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	if err := regular(f, "reading it"); err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}

// openIn opens base/rel for reading and returns it; the caller closes it. A link
// in any part of rel, or a file that is not a regular file with one name, is an
// error.
func openIn(base, rel string) (*os.File, error) {
	root, err := openDir(base, path.Dir(filepath.ToSlash(rel)))
	if err != nil {
		return nil, err
	}
	defer root.Close()
	return openRegular(root, path.Base(filepath.ToSlash(rel)))
}

// readFileIn is os.ReadFile for base/rel, by the rules of openIn.
func readFileIn(base, rel string) ([]byte, error) {
	f, err := openIn(base, rel)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return io.ReadAll(f)
}
