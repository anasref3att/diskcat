package main

import (
	"context"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// tree builds a small directory tree and returns its root.
func tree(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(os.MkdirAll(filepath.Join(root, "Movies", "2024"), 0o755))
	must(os.MkdirAll(filepath.Join(root, "Music"), 0o755))
	must(os.MkdirAll(filepath.Join(root, "empty"), 0o755))
	must(os.WriteFile(filepath.Join(root, "Movies", "film.mkv"), make([]byte, 1500), 0o644))
	must(os.WriteFile(filepath.Join(root, "Movies", "2024", "other.mkv"), make([]byte, 250), 0o644))
	must(os.WriteFile(filepath.Join(root, "Music", "track.flac"), make([]byte, 4096), 0o644))
	must(os.WriteFile(filepath.Join(root, "notes.txt"), []byte("hello"), 0o644))
	return root
}

func collect(t *testing.T, opts WalkOptions) ([]Entry, WalkResult) {
	t.Helper()
	var got []Entry
	opts.Emit = func(ctx context.Context, batch []Entry) error {
		got = append(got, batch...)
		return nil
	}
	res, err := walkTree(context.Background(), opts)
	if err != nil {
		t.Fatalf("Walk: %v", err)
	}
	sort.Slice(got, func(i, j int) bool { return got[i].Path < got[j].Path })
	return got, res
}

func TestWalkRecordsFilesAndDirs(t *testing.T) {
	root := tree(t)
	entries, res := collect(t, WalkOptions{Root: root, Jobs: 2})

	if res.Files != 4 {
		t.Errorf("Files = %d, want 4", res.Files)
	}
	if res.Dirs != 4 {
		t.Errorf("Dirs = %d, want 4 (Movies, Movies/2024, Music, empty)", res.Dirs)
	}
	if want := int64(1500 + 250 + 4096 + 5); res.Bytes != want {
		t.Errorf("Bytes = %d, want %d", res.Bytes, want)
	}
	if len(entries) != 8 {
		t.Fatalf("got %d entries, want 8", len(entries))
	}

	byPath := map[string]Entry{}
	for _, e := range entries {
		byPath[e.Path] = e
		if strings.Contains(e.Path, `\`) {
			t.Errorf("path %q should use forward slashes", e.Path)
		}
	}
	film, ok := byPath[filepath.ToSlash(filepath.Join(root, "Movies", "film.mkv"))]
	if !ok {
		t.Fatalf("film.mkv missing from entries: %v", byPath)
	}
	if film.Size != 1500 || film.IsDir || film.Name != "film.mkv" {
		t.Errorf("film.mkv recorded as %+v", film)
	}
	if film.Parent != filepath.ToSlash(filepath.Join(root, "Movies")) {
		t.Errorf("parent = %q", film.Parent)
	}
	if film.MTime == 0 {
		t.Error("mtime was not recorded")
	}
	if d, ok := byPath[filepath.ToSlash(filepath.Join(root, "empty"))]; !ok || !d.IsDir {
		t.Errorf("empty directory not recorded as a dir: %+v", d)
	}
}

func TestWalkSkipsSymlinks(t *testing.T) {
	root := tree(t)
	// A link back to the root would loop forever if it were followed.
	if err := os.Symlink(root, filepath.Join(root, "loop")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	if err := os.Symlink(filepath.Join(root, "notes.txt"), filepath.Join(root, "notes-link.txt")); err != nil {
		t.Fatal(err)
	}
	entries, res := collect(t, WalkOptions{Root: root, Jobs: 2})
	if res.Skipped != 2 {
		t.Errorf("Skipped = %d, want 2", res.Skipped)
	}
	if res.Files != 4 {
		t.Errorf("Files = %d, want 4 (the link must not be counted as a file)", res.Files)
	}
	for _, e := range entries {
		if strings.Contains(e.Name, "loop") || strings.Contains(e.Name, "notes-link") {
			t.Errorf("symlink %q was catalogued", e.Path)
		}
	}
}

func TestWalkParallelMatchesSerial(t *testing.T) {
	root := t.TempDir()
	for i := 0; i < 12; i++ {
		dir := filepath.Join(root, "d", string(rune('a'+i)), "inner")
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		for j := 0; j < 5; j++ {
			name := filepath.Join(dir, "f"+string(rune('0'+j))+".bin")
			if err := os.WriteFile(name, []byte("x"), 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}
	serial, resSerial := collect(t, WalkOptions{Root: root, Jobs: 1})
	parallel, resParallel := collect(t, WalkOptions{Root: root, Jobs: 8})

	if len(serial) != len(parallel) {
		t.Fatalf("serial found %d entries, parallel found %d", len(serial), len(parallel))
	}
	for i := range serial {
		if serial[i].Path != parallel[i].Path {
			t.Fatalf("entry %d differs: %q vs %q", i, serial[i].Path, parallel[i].Path)
		}
	}
	if resSerial.Files != resParallel.Files || resSerial.Bytes != resParallel.Bytes {
		t.Errorf("counters differ: %+v vs %+v", resSerial, resParallel)
	}
	if resSerial.Files != 60 {
		t.Errorf("Files = %d, want 60", resSerial.Files)
	}
}

func TestWalkHash(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "a.txt"), []byte("same"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "b.txt"), []byte("same"), 0o644); err != nil {
		t.Fatal(err)
	}
	entries, _ := collect(t, WalkOptions{Root: root, Hash: true, Jobs: 2})
	if len(entries) != 2 {
		t.Fatalf("got %d entries", len(entries))
	}
	if entries[0].Hash == "" || entries[0].Hash != entries[1].Hash {
		t.Errorf("identical files should share a hash: %q vs %q", entries[0].Hash, entries[1].Hash)
	}
	if len(entries[0].Hash) != 64 {
		t.Errorf("hash %q is not a sha256 hex digest", entries[0].Hash)
	}
}

func TestWalkMissingRoot(t *testing.T) {
	_, err := walkTree(context.Background(), WalkOptions{
		Root: filepath.Join(t.TempDir(), "nope"),
		Emit: func(context.Context, []Entry) error { return nil },
	})
	if err == nil {
		t.Fatal("walking a missing root should fail")
	}
}
