package storage

import (
	"cmp"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"math/big"
	"os"
	"path"
	"path/filepath"
	"sync"
	"testing"

	"github.com/minio/minio-go/v7"

	"github.com/hankeybannister/linkvault/apps/server/internal/config"
)

func TestLocal(t *testing.T) {
	t.Parallel()
	testStorage(t, Local{Root: t.TempDir()}, "")
}

func TestS3(t *testing.T) {
	t.Parallel()
	s := testS3(t)
	testStorage(t, s, testPrefix(t, s))
}

// testS3 is the bucket S3_TEST_* point at. CI must run these tests, so a
// missing configuration fails there instead of skipping.
func testS3(t *testing.T) *S3 {
	t.Helper()
	cfg := config.S3Config{
		Endpoint:       os.Getenv("S3_TEST_ENDPOINT"),
		Region:         cmp.Or(os.Getenv("S3_TEST_REGION"), "us-east-1"),
		Key:            os.Getenv("S3_TEST_KEY"),
		Secret:         os.Getenv("S3_TEST_SECRET"),
		Bucket:         os.Getenv("S3_TEST_BUCKET"),
		ForcePathStyle: true,
	}
	if cfg.Endpoint == "" || cfg.Key == "" || cfg.Secret == "" || cfg.Bucket == "" {
		const msg = "S3_TEST_ENDPOINT, S3_TEST_KEY, S3_TEST_SECRET and S3_TEST_BUCKET are not all set"
		if os.Getenv("CI") != "" {
			t.Fatal(msg)
		}
		t.Skip(msg)
	}
	s, err := New(config.StorageConfig{Dir: "unused", S3: &cfg})
	if err != nil {
		t.Fatal(err)
	}
	return s.(*S3)
}

// testPrefix is a folder of the shared test bucket that only this test uses.
func testPrefix(t *testing.T, s *S3) string {
	prefix := "gotest-" + rand.Text()
	t.Cleanup(func() {
		if err := s.RemoveFolder(context.Background(), prefix); err != nil {
			t.Error(err)
		}
	})
	return prefix
}

// randomID keeps link and collection ids, whose paths are fixed, apart
// between test runs sharing a bucket.
func randomID(t *testing.T) int {
	n, err := rand.Int(rand.Reader, big.NewInt(1<<30))
	if err != nil {
		t.Fatal(err)
	}
	return int(n.Int64()) + 1<<30
}

func write(t *testing.T, s Storage, key, data string) {
	t.Helper()
	if err := s.Write(t.Context(), key, []byte(data)); err != nil {
		t.Fatalf("write %s: %v", key, err)
	}
}

// read returns a file's content, or "<missing>".
func read(t *testing.T, s Storage, key string) string {
	t.Helper()
	f, err := s.Read(t.Context(), key)
	if errors.Is(err, ErrNotExist) {
		return "<missing>"
	}
	if err != nil {
		t.Fatalf("read %s: %v", key, err)
	}
	defer f.Close()
	data, err := io.ReadAll(f)
	if err != nil {
		t.Fatalf("read %s: %v", key, err)
	}
	return string(data)
}

func exists(t *testing.T, s Storage, key string) bool {
	t.Helper()
	ok, err := s.Exists(t.Context(), key)
	if err != nil {
		t.Fatalf("exists %s: %v", key, err)
	}
	return ok
}

// testStorage checks the behaviour every backend shares, on keys under root.
func testStorage(t *testing.T, s Storage, root string) {
	key := func(elem ...string) string { return path.Join(append([]string{root}, elem...)...) }

	t.Run("write, read, exists", func(t *testing.T) {
		write(t, s, key("rw/a/b/c.html"), "<p>hi</p>")
		write(t, s, key("rw/empty.txt"), "")
		if got := read(t, s, key("rw/a/b/c.html")); got != "<p>hi</p>" {
			t.Errorf("read = %q", got)
		}
		if got := read(t, s, key("rw/empty.txt")); got != "" {
			t.Errorf("read empty = %q", got)
		}
		if !exists(t, s, key("rw/a/b/c.html")) {
			t.Error("written file doesn't exist")
		}
		if exists(t, s, key("rw/a/b/missing.html")) {
			t.Error("missing file exists")
		}
	})

	t.Run("overwrite", func(t *testing.T) {
		write(t, s, key("over/f.json"), `{"long":"content"}`)
		write(t, s, key("over/f.json"), `{}`)
		if got := read(t, s, key("over/f.json")); got != `{}` {
			t.Errorf("read = %q", got)
		}
	})

	t.Run("read missing", func(t *testing.T) {
		f, err := s.Read(t.Context(), key("missing/1.pdf"))
		if !errors.Is(err, ErrNotExist) {
			t.Fatalf("err = %v, want ErrNotExist", err)
		}
		if f != nil {
			t.Error("got a file")
		}
	})

	t.Run("remove", func(t *testing.T) {
		write(t, s, key("rm/1.pdf"), "pdf")
		if err := s.Remove(t.Context(), key("rm/1.pdf")); err != nil {
			t.Fatal(err)
		}
		if exists(t, s, key("rm/1.pdf")) {
			t.Error("removed file exists")
		}
		if err := s.Remove(t.Context(), key("rm/1.pdf")); err != nil {
			t.Errorf("removing a missing file: %v", err)
		}
	})

	t.Run("move", func(t *testing.T) {
		write(t, s, key("mv/1/2.png"), "png")
		if err := s.Move(t.Context(), key("mv/1/2.png"), key("mv/new/deep/2.png")); err != nil {
			t.Fatal(err)
		}
		if got := read(t, s, key("mv/new/deep/2.png")); got != "png" {
			t.Errorf("moved file = %q", got)
		}
		if exists(t, s, key("mv/1/2.png")) {
			t.Error("source still exists")
		}

		write(t, s, key("mv/dst.png"), "old")
		write(t, s, key("mv/src.png"), "new")
		if err := s.Move(t.Context(), key("mv/src.png"), key("mv/dst.png")); err != nil {
			t.Fatal(err)
		}
		if got := read(t, s, key("mv/dst.png")); got != "new" {
			t.Errorf("replaced file = %q", got)
		}

		if err := s.Move(t.Context(), key("mv/dst.png"), key("mv/dst.png")); err != nil {
			t.Fatal(err)
		}
		if got := read(t, s, key("mv/dst.png")); got != "new" {
			t.Errorf("file moved onto itself = %q", got)
		}

		if err := s.Move(t.Context(), key("mv/missing.png"), key("mv/to.png")); err != nil {
			t.Errorf("moving a missing file: %v", err)
		}
		if exists(t, s, key("mv/to.png")) {
			t.Error("moving a missing file created the destination")
		}
	})

	t.Run("folders", func(t *testing.T) {
		if err := s.CreateFolder(t.Context(), key("dir/1")); err != nil {
			t.Fatal(err)
		}
		write(t, s, key("dir/1/a.pdf"), "a")
		write(t, s, key("dir/1/sub/b.pdf"), "b")
		// Same prefix, other folders: must survive.
		write(t, s, key("dir/10/c.pdf"), "c")
		write(t, s, key("dir/1x.pdf"), "d")

		if err := s.RemoveFolder(t.Context(), key("dir/1")); err != nil {
			t.Fatal(err)
		}
		for k, want := range map[string]bool{"dir/1/a.pdf": false, "dir/1/sub/b.pdf": false, "dir/10/c.pdf": true, "dir/1x.pdf": true} {
			if got := exists(t, s, key(k)); got != want {
				t.Errorf("%s exists = %v, want %v", k, got, want)
			}
		}
		if err := s.RemoveFolder(t.Context(), key("dir/1")); err != nil {
			t.Errorf("removing a missing folder: %v", err)
		}
	})

	t.Run("link files", func(t *testing.T) {
		from, to, link, other := randomID(t), randomID(t), randomID(t), randomID(t)
		t.Cleanup(func() {
			for _, c := range []int{from, to} {
				for _, dir := range []string{fmt.Sprintf("archives/%d", c), fmt.Sprintf("archives/preview/%d", c)} {
					if err := s.RemoveFolder(context.Background(), dir); err != nil {
						t.Error(err)
					}
				}
			}
		})
		for _, f := range linkFiles(from, link) {
			write(t, s, f, f)
		}
		otherFile := fmt.Sprintf("archives/%d/%d.pdf", from, other)
		write(t, s, otherFile, "other")

		if err := MoveLinkFiles(t.Context(), s, link, from, to); err != nil {
			t.Fatal(err)
		}
		src, dst := linkFiles(from, link), linkFiles(to, link)
		for i := range src {
			if exists(t, s, src[i]) {
				t.Errorf("%s still exists", src[i])
			}
			if got := read(t, s, dst[i]); got != src[i] {
				t.Errorf("%s = %q, want %q", dst[i], got, src[i])
			}
		}

		if err := RemoveLinkFiles(t.Context(), s, link, to); err != nil {
			t.Fatal(err)
		}
		for _, f := range dst {
			if exists(t, s, f) {
				t.Errorf("%s still exists", f)
			}
		}
		if got := read(t, s, otherFile); got != "other" {
			t.Errorf("another link's file = %q", got)
		}

		// A link that was never preserved has none of its files.
		if err := MoveLinkFiles(t.Context(), s, link, from, to); err != nil {
			t.Errorf("moving missing files: %v", err)
		}
		if err := RemoveLinkFiles(t.Context(), s, link, to); err != nil {
			t.Errorf("removing missing files: %v", err)
		}
	})
}

func TestLocalRefusesPathsOutsideRoot(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	root := filepath.Join(dir, "root")
	s := Local{Root: root}
	outside := filepath.Join(dir, "outside.txt")
	if err := os.WriteFile(outside, []byte("secret"), 0o644); err != nil {
		t.Fatal(err)
	}

	for _, key := range []string{"../outside.txt", "a/../../outside.txt", "/../outside.txt"} {
		if got := read(t, s, key); got != "<missing>" {
			t.Errorf("read %s = %q", key, got)
		}
		write(t, s, key, "overwritten")
		if err := s.Remove(t.Context(), key); err != nil {
			t.Error(err)
		}
		if err := s.Move(t.Context(), key, "moved.txt"); err != nil {
			t.Error(err)
		}
	}
	if data, err := os.ReadFile(outside); err != nil || string(data) != "secret" {
		t.Errorf("file outside the root = %q, %v", data, err)
	}

	for _, key := range []string{"", "/", ".", "..", `a\..\..\outside.txt`} {
		if err := s.Write(t.Context(), key, nil); err == nil {
			t.Errorf("write %q: no error", key)
		}
		if err := s.RemoveFolder(t.Context(), key); err == nil {
			t.Errorf("remove folder %q: no error", key)
		}
	}
	if _, err := os.Stat(outside); err != nil {
		t.Error(err)
	}
}

// S3 lists and deletes at most 1000 keys per request.
func TestS3RemoveFolderPaginates(t *testing.T) {
	t.Parallel()
	s := testS3(t)
	root := testPrefix(t, s)
	const n = 1005

	var wg sync.WaitGroup
	errs := make(chan error, n)
	sem := make(chan struct{}, 32)
	for i := range n {
		wg.Go(func() {
			sem <- struct{}{}
			defer func() { <-sem }()
			errs <- s.Write(t.Context(), fmt.Sprintf("%s/big/%04d.png", root, i), []byte{byte(i)})
		})
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	write(t, s, root+"/big0/keep.png", "keep")

	if err := s.RemoveFolder(t.Context(), root+"/big"); err != nil {
		t.Fatal(err)
	}
	left := 0
	for obj := range s.client.ListObjectsIter(t.Context(), s.bucket, minio.ListObjectsOptions{Prefix: root + "/big/", Recursive: true}) {
		if obj.Err != nil {
			t.Fatal(obj.Err)
		}
		left++
	}
	if left != 0 {
		t.Errorf("%d of %d files left", left, n)
	}
	if !exists(t, s, root+"/big0/keep.png") {
		t.Error("a sibling folder was removed")
	}
}
