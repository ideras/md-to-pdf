package md2pdf

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math/rand/v2"
	"os"
	"path/filepath"
)

// writeOutput creates or replaces the file at path with what render writes.
//
// The content goes to a temporary file in the same directory that is renamed
// into place only when rendering succeeded, so a failure neither leaves a
// partial PDF nor damages a previous one. A new file gets the usual permissions
// (0666 before umask) and a replaced file keeps its own; a symlink is followed,
// not replaced. Devices and pipes such as /dev/stdout cannot be renamed over and
// are written directly.
func writeOutput(path string, render func(io.Writer) error) error {
	info, err := os.Stat(path)
	switch {
	case err == nil && !info.Mode().IsRegular():
		return writeInPlace(path, render)
	case err == nil:
		if path, err = filepath.EvalSymlinks(path); err != nil {
			return fmt.Errorf("create PDF file: %w", err)
		}
	case !errors.Is(err, fs.ErrNotExist):
		return fmt.Errorf("create PDF file: %w", err)
	default:
		if _, err := os.Lstat(path); err == nil {
			// A symlink whose target does not exist yet: create the target.
			return writeInPlace(path, render)
		}
	}

	tmp, err := createTemp(filepath.Dir(path))
	if err != nil {
		return fmt.Errorf("create PDF file: %w", err)
	}
	// After the rename there is nothing left to remove and this does nothing.
	defer os.Remove(tmp.Name())

	if info != nil {
		if err := tmp.Chmod(info.Mode().Perm()); err != nil {
			_ = tmp.Close()
			return fmt.Errorf("create PDF file: %w", err)
		}
	}
	if err := renderAndClose(tmp, render); err != nil {
		return err
	}
	if err := os.Rename(tmp.Name(), path); err != nil {
		return fmt.Errorf("create PDF file: %w", err)
	}
	return nil
}

func writeInPlace(path string, render func(io.Writer) error) error {
	f, err := os.Create(path)
	if err != nil {
		return fmt.Errorf("create PDF file: %w", err)
	}
	return renderAndClose(f, render)
}

func renderAndClose(f *os.File, render func(io.Writer) error) error {
	if err := render(f); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("close PDF file: %w", err)
	}
	return nil
}

// createTemp creates a new hidden file in dir. Unlike os.CreateTemp, which
// always uses 0600, it applies the permissions an ordinary new file gets.
func createTemp(dir string) (*os.File, error) {
	for attempt := 0; ; attempt++ {
		name := filepath.Join(dir, fmt.Sprintf(".md2pdf-%016x.tmp", rand.Uint64()))
		f, err := os.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o666)
		if errors.Is(err, fs.ErrExist) && attempt < 100 {
			continue
		}
		return f, err
	}
}

// sameFile reports whether two paths refer to the same existing file.
func sameFile(a, b string) bool {
	ia, err := os.Stat(a)
	if err != nil {
		return false
	}
	ib, err := os.Stat(b)
	if err != nil {
		return false
	}
	return os.SameFile(ia, ib)
}
