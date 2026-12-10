//go:build windows

// Package confine opens files that must lie inside a user's profile
// directory.
//
// In svc mode the process runs as LocalSystem while the files in the profile
// are controlled by an ordinary user, who could use a path, a junction or a
// symbolic link to make the process read or write files on his behalf that
// he has no access to himself.
//
// Files are opened through os.Root, which resolves the path one component at
// a time without ever following a link out of the profile. This matters
// because merely opening a path can do harm: a UNC path makes LocalSystem
// authenticate to a server of the user's choice. The final path of the open
// handle is checked as well, and only that handle is used afterwards.
package confine

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/windows"
)

// ErrOutside is returned for a file that is not inside the home directory.
var ErrOutside = errors.New("outside the user's profile")

// maxSize limits ReadFile; the files are keys and configuration files.
const maxSize = 16 << 20

// ReadFile reads the file path, which must be inside home.
func ReadFile(home, path string) ([]byte, error) {
	f, err := open(home, path, os.O_RDONLY, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, maxSize+1))
	if err == nil && len(data) > maxSize {
		err = fmt.Errorf("%s: file too large", path)
	}
	if err != nil {
		return nil, err
	}
	return data, nil
}

// OpenAppend opens the file path, which must be inside home, for reading and
// appending. The file and its directory are created if necessary.
func OpenAppend(home, path string) (*os.File, error) {
	return open(home, path, os.O_RDWR|os.O_CREATE|os.O_APPEND, 0o600)
}

// Exists reports whether path is an existing regular file inside home.
func Exists(home, path string) bool {
	rel, err := relative(home, path)
	if err != nil {
		return false
	}
	root, err := os.OpenRoot(home)
	if err != nil {
		return false
	}
	defer root.Close()
	st, err := root.Stat(rel)
	return err == nil && st.Mode().IsRegular()
}

// relative returns path relative to home. It looks at the names only.
func relative(home, path string) (string, error) {
	if !filepath.IsAbs(home) {
		return "", fmt.Errorf("home directory %q is not absolute", home)
	}
	if !filepath.IsAbs(path) {
		return "", ErrOutside
	}
	rel, err := filepath.Rel(home, path)
	if err != nil || !filepath.IsLocal(rel) || rel == "." {
		return "", ErrOutside
	}
	return rel, nil
}

func open(home, path string, flag int, perm os.FileMode) (*os.File, error) {
	rel, err := relative(home, path)
	if err != nil {
		return nil, err
	}
	root, err := os.OpenRoot(home)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	if flag&os.O_CREATE != 0 {
		// an error shows up again when the file is opened
		root.MkdirAll(filepath.Dir(rel), 0o700)
	}
	f, err := root.OpenFile(rel, flag, perm)
	if err != nil {
		// package os does not export this error
		if strings.Contains(err.Error(), "path escapes from parent") {
			return nil, ErrOutside
		}
		return nil, err
	}
	if err := verify(root, f); err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}

// verify checks that the open file f is a regular file below root.
func verify(root *os.Root, f *os.File) error {
	st, err := f.Stat()
	if err != nil {
		return err
	}
	if !st.Mode().IsRegular() {
		return errors.New("not a regular file")
	}
	dir, err := root.Open(".")
	if err != nil {
		return err
	}
	defer dir.Close()
	dirPath, err := finalPath(dir)
	if err != nil {
		return err
	}
	filePath, err := finalPath(f)
	if err != nil {
		return err
	}
	if !below(dirPath, filePath) {
		return ErrOutside
	}
	return nil
}

// below reports whether path is below dir, ignoring case.
func below(dir, path string) bool {
	dir = strings.TrimRight(dir, `\`)
	return len(path) > len(dir) && path[len(dir)] == '\\' && strings.EqualFold(path[:len(dir)], dir)
}

func finalPath(f *os.File) (string, error) {
	buf := make([]uint16, 512)
	for {
		n, err := windows.GetFinalPathNameByHandle(windows.Handle(f.Fd()), &buf[0], uint32(len(buf)), 0)
		if err != nil {
			return "", err
		}
		if int(n) < len(buf) {
			return windows.UTF16ToString(buf[:n]), nil
		}
		buf = make([]uint16, n+1)
	}
}
