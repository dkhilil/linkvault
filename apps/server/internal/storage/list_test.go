package storage

import (
	"path"
	"slices"
	"strings"
	"testing"
)

func TestLocalList(t *testing.T) {
	t.Parallel()
	testList(t, Local{Root: t.TempDir()}, "root")
}

func TestS3List(t *testing.T) {
	t.Parallel()
	s := testS3(t)
	testList(t, s, testPrefix(t, s))
}

func testList(t *testing.T, s Storage, root string) {
	key := func(elem ...string) string { return path.Join(append([]string{root}, elem...)...) }
	ctx := t.Context()
	list := func(folder string) map[string]FileInfo {
		t.Helper()
		files, err := List(ctx, s, folder)
		if err != nil {
			t.Fatal(err)
		}
		m := map[string]FileInfo{}
		for _, f := range files {
			m[f.Path] = f
		}
		return m
	}

	write(t, s, key("a/1.pdf"), "pdf")
	write(t, s, key("a/sub/2.png"), "png!")
	write(t, s, key("ab/3.pdf"), "other folder")

	got := list(key("a"))
	paths := make([]string, 0, len(got))
	for p := range got {
		paths = append(paths, p)
	}
	slices.Sort(paths)
	if want := []string{key("a/1.pdf"), key("a/sub/2.png")}; !slices.Equal(paths, want) {
		t.Fatalf("list = %v, want %v", paths, want)
	}
	if f := got[key("a/sub/2.png")]; f.Size != 4 || f.Version == "" {
		t.Errorf("info = %+v", f)
	}
	if again := list(key("a") + "/"); len(again) != 2 {
		t.Errorf("list with a trailing slash = %v", again)
	}
	if missing := list(key("missing")); len(missing) != 0 {
		t.Errorf("missing folder = %v", missing)
	}

	info, ok, err := Stat(ctx, s, key("a/1.pdf"))
	if err != nil || !ok || info != got[key("a/1.pdf")] {
		t.Errorf("stat = %+v, %v, %v; listed %+v", info, ok, err, got[key("a/1.pdf")])
	}
	if _, ok, err := Stat(ctx, s, key("a/none.pdf")); ok || err != nil {
		t.Errorf("stat missing = %v, %v", ok, err)
	}

	// A different content changes the version, so a backup sees the change
	// even when the size stays the same.
	write(t, s, key("a/1.pdf"), strings.ToUpper("pdf"))
	if changed := list(key("a"))[key("a/1.pdf")]; changed.Version == info.Version {
		t.Errorf("version unchanged after a write: %+v", changed)
	}
}
