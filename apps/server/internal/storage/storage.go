// Package storage keeps preserved files where packages/filesystem does: in
// a local folder (STORAGE_FOLDER) or an S3-compatible bucket (SPACES_*).
// Paths are slash-separated keys like "archives/12/34.pdf" in both.
package storage

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
)

// ErrNotExist is returned by Read for a missing file.
var ErrNotExist = fs.ErrNotExist

// Storage is one place files are kept.
type Storage interface {
	// CreateFolder makes a folder and its parents; S3 needs none.
	CreateFolder(ctx context.Context, path string) error
	// Write creates or replaces a file.
	Write(ctx context.Context, path string, data []byte) error
	// Read opens a file; ErrNotExist when it's missing.
	Read(ctx context.Context, path string) (io.ReadCloser, error)
	Exists(ctx context.Context, path string) (bool, error)
	// Remove deletes a file; a missing one is not an error.
	Remove(ctx context.Context, path string) error
	// Move renames a file; a missing source is not an error.
	Move(ctx context.Context, from, to string) error
	// RemoveFolder deletes a folder and everything in it; a missing one is not an error.
	RemoveFolder(ctx context.Context, path string) error
}

// linkFiles are the files a link's preservation can leave in a collection
// (packages/filesystem/manageFiles.ts).
func linkFiles(collectionID, linkID int) []string {
	return []string{
		fmt.Sprintf("archives/%d/%d.pdf", collectionID, linkID),
		fmt.Sprintf("archives/%d/%d.png", collectionID, linkID),
		fmt.Sprintf("archives/%d/%d.jpeg", collectionID, linkID),
		fmt.Sprintf("archives/%d/%d.jpg", collectionID, linkID),
		fmt.Sprintf("archives/%d/%d.html", collectionID, linkID),
		fmt.Sprintf("archives/preview/%d/%d.jpeg", collectionID, linkID),
		fmt.Sprintf("archives/%d/%d_readability.json", collectionID, linkID),
	}
}

// RemoveLinkFiles deletes every preserved file of a link (removeFiles).
func RemoveLinkFiles(ctx context.Context, s Storage, linkID, collectionID int) error {
	var errs []error
	for _, path := range linkFiles(collectionID, linkID) {
		errs = append(errs, s.Remove(ctx, path))
	}
	return errors.Join(errs...)
}

// MoveLinkFiles moves a link's preserved files to another collection
// (moveFiles).
func MoveLinkFiles(ctx context.Context, s Storage, linkID, from, to int) error {
	src, dst := linkFiles(from, linkID), linkFiles(to, linkID)
	var errs []error
	for i := range src {
		errs = append(errs, s.Move(ctx, src[i], dst[i]))
	}
	return errors.Join(errs...)
}
