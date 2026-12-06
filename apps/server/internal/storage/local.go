package storage

import (
	"bytes"
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"
)

// Local keeps files under a folder, STORAGE_FOLDER relative to the
// repository root (the server's working directory).
type Local struct {
	Root string
}

// file maps a key to a path under Root, refusing keys that would leave it.
func (l Local) file(key string) (string, error) {
	clean := path.Clean("/" + key)
	if clean == "/" || strings.Contains(key, "\\") {
		return "", &fs.PathError{Op: "open", Path: key, Err: fs.ErrInvalid}
	}
	return filepath.Join(l.Root, filepath.FromSlash(clean[1:])), nil
}

func (l Local) CreateFolder(_ context.Context, key string) error {
	p, err := l.file(key)
	if err != nil {
		return err
	}
	return os.MkdirAll(p, 0o755)
}

func (l Local) Write(_ context.Context, key string, data []byte) error {
	p, err := l.file(key)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return err
	}
	// Written aside and renamed, so a reader never sees half a file.
	tmp, err := os.CreateTemp(filepath.Dir(p), ".write-*")
	if err != nil {
		return err
	}
	if _, err := io.Copy(tmp, bytes.NewReader(data)); err != nil {
		tmp.Close()
		os.Remove(tmp.Name())
		return err
	}
	if err := tmp.Close(); err != nil {
		os.Remove(tmp.Name())
		return err
	}
	if err := os.Chmod(tmp.Name(), 0o644); err != nil {
		os.Remove(tmp.Name())
		return err
	}
	return os.Rename(tmp.Name(), p)
}

func (l Local) Read(_ context.Context, key string) (io.ReadCloser, error) {
	p, err := l.file(key)
	if err != nil {
		return nil, err
	}
	f, err := os.Open(p)
	if err != nil {
		// Not os.Open's *os.File(nil), which is a non-nil io.ReadCloser.
		return nil, err
	}
	return f, nil
}

func (l Local) Exists(_ context.Context, key string) (bool, error) {
	p, err := l.file(key)
	if err != nil {
		return false, err
	}
	_, err = os.Stat(p)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	return err == nil, err
}

func (l Local) Remove(_ context.Context, key string) error {
	p, err := l.file(key)
	if err != nil {
		return err
	}
	if err := os.Remove(p); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

func (l Local) Move(_ context.Context, from, to string) error {
	src, err := l.file(from)
	if err != nil {
		return err
	}
	dst, err := l.file(to)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	if err := os.Rename(src, dst); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

func (l Local) RemoveFolder(_ context.Context, key string) error {
	p, err := l.file(key)
	if err != nil {
		return err
	}
	return os.RemoveAll(p)
}
