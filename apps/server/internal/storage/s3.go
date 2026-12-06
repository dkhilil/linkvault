package storage

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/url"
	"regexp"
	"strings"

	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"

	"github.com/hankeybannister/linkvault/apps/server/internal/config"
)

// S3 keeps files in an S3-compatible bucket, talking to it the way
// packages/filesystem's AWS SDK client does: Content-MD5 on uploads and
// multi-object deletes, and none of the newer x-amz-checksum headers, which
// some S3-compatible services reject. minio-go only adds those when the
// client enables TrailingHeaders or a request asks for a checksum, and this
// backend does neither.
type S3 struct {
	client *minio.Client
	bucket string
}

// virtualHostable is the AWS SDK's rule for buckets it addresses as
// <bucket>.<endpoint host>; it falls back to path style for the rest.
var virtualHostable = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{1,61}[a-z0-9]$`)

func newS3(cfg config.S3Config) (*S3, error) {
	endpoint, err := url.Parse(cfg.Endpoint)
	if err != nil || (endpoint.Scheme != "http" && endpoint.Scheme != "https") || endpoint.Host == "" {
		return nil, fmt.Errorf("SPACES_ENDPOINT must be an http(s) URL, got %q", cfg.Endpoint)
	}
	if cfg.Bucket == "" {
		return nil, errors.New("SPACES_BUCKET_NAME is not set")
	}
	// Like the AWS SDK: virtual-hosted buckets unless SPACES_FORCE_PATH_STYLE,
	// an IP endpoint or a bucket name that isn't a DNS label.
	lookup := minio.BucketLookupDNS
	if cfg.ForcePathStyle || net.ParseIP(endpoint.Hostname()) != nil || !virtualHostable.MatchString(cfg.Bucket) {
		lookup = minio.BucketLookupPath
	}
	client, err := minio.New(endpoint.Host, &minio.Options{
		Creds:        credentials.NewStaticV4(cfg.Key, cfg.Secret, ""),
		Secure:       endpoint.Scheme == "https",
		Region:       cfg.Region,
		BucketLookup: lookup,
		MaxRetries:   10, // the SDK client's maxAttempts
	})
	if err != nil {
		return nil, fmt.Errorf("SPACES_ENDPOINT: %w", err)
	}
	return &S3{client: client, bucket: cfg.Bucket}, nil
}

// isNotFound reports whether S3 answered that the object doesn't exist.
func isNotFound(err error) bool {
	return minio.ToErrorResponse(err).Code == minio.NoSuchKey
}

// CreateFolder does nothing: S3 has no folders, keys just share a prefix.
func (s *S3) CreateFolder(context.Context, string) error { return nil }

func (s *S3) Write(ctx context.Context, key string, data []byte) error {
	_, err := s.client.PutObject(ctx, s.bucket, key, bytes.NewReader(data), int64(len(data)), minio.PutObjectOptions{
		SendContentMd5: true,
		// One PUT whatever the size, like the SDK's PutObject, instead of
		// a multipart upload above 16 MiB.
		DisableMultipart: true,
		// UNSIGNED-PAYLOAD instead of aws-chunked streaming signatures on
		// plain-HTTP endpoints, which not every S3-compatible service takes;
		// Content-MD5 still covers the body.
		DisableContentSha256: true,
	})
	return err
}

func (s *S3) Read(ctx context.Context, key string) (io.ReadCloser, error) {
	obj, err := s.client.GetObject(ctx, s.bucket, key, minio.GetObjectOptions{})
	if err != nil {
		return nil, err
	}
	// GetObject is lazy; Stat sends the GET, so a missing key fails here.
	if _, err := obj.Stat(); err != nil {
		obj.Close()
		if isNotFound(err) {
			return nil, &fs.PathError{Op: "open", Path: key, Err: ErrNotExist}
		}
		return nil, err
	}
	return obj, nil
}

func (s *S3) Exists(ctx context.Context, key string) (bool, error) {
	_, err := s.client.StatObject(ctx, s.bucket, key, minio.StatObjectOptions{})
	if isNotFound(err) {
		return false, nil
	}
	return err == nil, err
}

func (s *S3) Remove(ctx context.Context, key string) error {
	return s.client.RemoveObject(ctx, s.bucket, key, minio.RemoveObjectOptions{})
}

// Move copies, then deletes the source: S3 can't rename.
func (s *S3) Move(ctx context.Context, from, to string) error {
	// Copying a key onto itself is refused, and the delete would then lose it.
	if from == to {
		return nil
	}
	_, err := s.client.CopyObject(ctx,
		minio.CopyDestOptions{Bucket: s.bucket, Object: to},
		minio.CopySrcOptions{Bucket: s.bucket, Object: from},
	)
	if isNotFound(err) {
		return nil
	}
	if err != nil {
		return err
	}
	return s.Remove(ctx, from)
}

// RemoveFolder deletes every key under key + "/", 1000 per request. The
// TypeScript version listed with the bare key as prefix, so removing
// archives/1 also removed archives/10, archives/11/...; the slash keeps it to
// the folder, like the local backend.
func (s *S3) RemoveFolder(ctx context.Context, key string) error {
	prefix := strings.TrimSuffix(key, "/") + "/"
	var listErr error
	objects := func(yield func(minio.ObjectInfo) bool) {
		for obj := range s.client.ListObjectsIter(ctx, s.bucket, minio.ListObjectsOptions{Prefix: prefix, Recursive: true}) {
			if obj.Err != nil {
				listErr = obj.Err
				return
			}
			if !yield(obj) {
				return
			}
		}
	}
	results, err := s.client.RemoveObjectsWithIter(ctx, s.bucket, objects, minio.RemoveObjectsOptions{})
	if err != nil {
		return err
	}
	var removeErr error
	for res := range results {
		if res.Err != nil && removeErr == nil {
			removeErr = fmt.Errorf("remove %s: %w", res.ObjectName, res.Err)
		}
	}
	return errors.Join(listErr, removeErr)
}
