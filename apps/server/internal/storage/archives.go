package storage

import (
	"io"
	"os"

	"github.com/minio/minio-go/v7"
)

// Size is the length of a file Read opened, for a Content-Length header
// when the file is streamed; ok is false when the backend can't tell.
func Size(f io.ReadCloser) (size int64, ok bool) {
	switch f := f.(type) {
	case *os.File:
		info, err := f.Stat()
		if err != nil {
			return 0, false
		}
		return info.Size(), true
	case *minio.Object:
		info, err := f.Stat()
		return info.Size, err == nil
	}
	return 0, false
}

// NotFoundStatus is the status readFile (packages/filesystem) gave a
// missing file, which the routes serving files passed on: 404 from the
// local folder, 400 from S3.
func NotFoundStatus(s Storage) int {
	if _, ok := s.(*S3); ok {
		return 400
	}
	return 404
}
