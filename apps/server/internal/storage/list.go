package storage

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/minio/minio-go/v7"
)

// FileInfo describes a stored file without reading it, for telling cheaply
// whether it changed since it was last seen.
type FileInfo struct {
	Path string
	Size int64
	// Version changes whenever the content may have: the modification time
	// of a local file, the ETag of an S3 object.
	Version string
}

// lister is the backends' cheap listing.
type lister interface {
	list(ctx context.Context, folder string) ([]FileInfo, error)
	stat(ctx context.Context, key string) (FileInfo, bool, error)
}

// List returns every file under folder ("archives/12") and its subfolders,
// none when the folder doesn't exist.
func List(ctx context.Context, s Storage, folder string) ([]FileInfo, error) {
	l, ok := s.(lister)
	if !ok {
		return nil, fmt.Errorf("storage %T can't list files", s)
	}
	return l.list(ctx, strings.TrimSuffix(folder, "/"))
}

// Stat describes one file; ok is false when it doesn't exist.
func Stat(ctx context.Context, s Storage, key string) (info FileInfo, ok bool, err error) {
	l, isLister := s.(lister)
	if !isLister {
		return FileInfo{}, false, fmt.Errorf("storage %T can't stat files", s)
	}
	return l.stat(ctx, key)
}

func localInfo(key string, info fs.FileInfo) FileInfo {
	return FileInfo{Path: key, Size: info.Size(), Version: strconv.FormatInt(info.ModTime().UnixNano(), 10)}
}

// isTemp is a file Write is still writing.
func isTemp(name string) bool { return strings.HasPrefix(name, ".write-") }

func (l Local) list(_ context.Context, folder string) ([]FileInfo, error) {
	root, err := l.file(folder)
	if err != nil {
		return nil, err
	}
	var files []FileInfo
	err = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			if p == root && errors.Is(err, fs.ErrNotExist) {
				return fs.SkipAll
			}
			// Removed while walked: no longer there to list.
			if errors.Is(err, fs.ErrNotExist) {
				return nil
			}
			return err
		}
		if d.IsDir() || !d.Type().IsRegular() || isTemp(d.Name()) {
			return nil
		}
		info, err := d.Info()
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, p)
		if err != nil {
			return err
		}
		files = append(files, localInfo(path.Join(folder, filepath.ToSlash(rel)), info))
		return nil
	})
	return files, err
}

func (l Local) stat(_ context.Context, key string) (FileInfo, bool, error) {
	p, err := l.file(key)
	if err != nil {
		return FileInfo{}, false, err
	}
	info, err := os.Stat(p)
	if errors.Is(err, fs.ErrNotExist) {
		return FileInfo{}, false, nil
	}
	if err != nil || !info.Mode().IsRegular() {
		return FileInfo{}, false, err
	}
	return localInfo(key, info), true, nil
}

func (s *S3) list(ctx context.Context, folder string) ([]FileInfo, error) {
	var files []FileInfo
	for obj := range s.client.ListObjectsIter(ctx, s.bucket, minio.ListObjectsOptions{Prefix: folder + "/", Recursive: true}) {
		if obj.Err != nil {
			return nil, obj.Err
		}
		files = append(files, FileInfo{Path: obj.Key, Size: obj.Size, Version: obj.ETag})
	}
	return files, nil
}

func (s *S3) stat(ctx context.Context, key string) (FileInfo, bool, error) {
	obj, err := s.client.StatObject(ctx, s.bucket, key, minio.StatObjectOptions{})
	if isNotFound(err) {
		return FileInfo{}, false, nil
	}
	if err != nil {
		return FileInfo{}, false, err
	}
	return FileInfo{Path: key, Size: obj.Size, Version: obj.ETag}, true, nil
}
