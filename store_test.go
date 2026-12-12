package main

import (
	"bytes"
	"context"
	"encoding/json"
	"path"
	"path/filepath"
	"strings"
	"testing"
)

const testRoot = "/mnt/wd"

func newStore(t *testing.T) *Store {
	t.Helper()
	st, err := openCatalog(filepath.Join(t.TempDir(), "catalog.db"))
	if err != nil {
		t.Fatalf("open catalog: %v", err)
	}
	t.Cleanup(func() { st.Close() })
	return st
}

// mk builds a catalog entry the way the walker would.
func mk(rel string, size int64, isDir bool, mtime int64) Entry {
	full := testRoot + rel
	return Entry{
		Path:   full,
		Parent: path.Dir(full),
		Name:   path.Base(full),
		Size:   size,
		MTime:  mtime,
		IsDir:  isDir,
	}
}

func seed(t *testing.T, st *Store, label string, entries []Entry) *Disk {
	t.Helper()
	ctx := context.Background()
	disk, err := st.EnsureDisk(ctx, label, testRoot)
	if err != nil {
		t.Fatalf("ensure disk: %v", err)
	}
	if err := st.BeginScan(ctx); err != nil {
		t.Fatal(err)
	}
	if err := st.StageBatch(ctx, entries); err != nil {
		t.Fatal(err)
	}
	if _, err := st.FinishScan(ctx, disk, testRoot, false, 10); err != nil {
		t.Fatalf("finish scan: %v", err)
	}
	return disk
}

func sample(t *testing.T, st *Store) *Disk {
	t.Helper()
	return seed(t, st, "WD 4TB #3", []Entry{
		mk("/", 0, true, 0),
		mk("/Movies", 0, true, 100),
		mk("/Movies/Film.2019.1080p.mkv", 1400, false, 100),
		mk("/Movies/Season 3", 0, true, 100),
		mk("/Movies/Season 3/episode-01.mkv", 300, false, 120),
		mk("/Movies/notes.txt", 5, false, 130),
		mk("/Music", 0, true, 100),
		mk("/Music/track.flac", 50, false, 140),
		mk("/Photos/holiday.jpg", 900, false, 150),
	})
}

func paths(rows []FileRow) []string {
	out := make([]string, len(rows))
	for i, r := range rows {
		out[i] = r.Path
	}
	return out
}

func TestDiskResolution(t *testing.T) {
	ctx := context.Background()
	st := newStore(t)
	disk := sample(t, st)

	byID, err := st.ResolveDisk(ctx, "1")
	if err != nil || byID.ID != disk.ID {
		t.Fatalf("resolve by id: %v (%+v)", err, byID)
	}
	byLabel, err := st.ResolveDisk(ctx, "WD 4TB #3")
	if err != nil || byLabel.ID != disk.ID {
		t.Fatalf("resolve by label: %v", err)
	}
	byCase, err := st.ResolveDisk(ctx, "wd 4tb #3")
	if err != nil || byCase.ID != disk.ID {
		t.Fatalf("resolve by label ignoring case: %v", err)
	}
	if _, err := st.ResolveDisk(ctx, "no such disk"); err == nil {
		t.Fatal("resolving an unknown disk should fail")
	} else if !strings.Contains(err.Error(), "WD 4TB #3") {
		t.Errorf("error should list the known disks, got %q", err)
	}
}

func TestEnsureDiskIsIdempotent(t *testing.T) {
	ctx := context.Background()
	st := newStore(t)
	first, err := st.EnsureDisk(ctx, "WD 4TB #3", "/mnt/wd")
	if err != nil {
		t.Fatal(err)
	}
	second, err := st.EnsureDisk(ctx, "WD 4TB #3", "/mnt/wd2")
	if err != nil {
		t.Fatal(err)
	}
	if first.ID != second.ID {
		t.Fatalf("same label created two disks: %d and %d", first.ID, second.ID)
	}
	if second.Root != "/mnt/wd2" {
		t.Errorf("root = %q, want the newest mount point", second.Root)
	}
	all, err := st.Disks(ctx)
	if err != nil || len(all) != 1 {
		t.Fatalf("disks = %v (%v)", all, err)
	}
	if _, err := st.EnsureDisk(ctx, "bad:label", "/x"); err == nil {
		t.Error("a label with a colon should be rejected: it breaks <label>:<path>")
	}
}

func TestSearch(t *testing.T) {
	ctx := context.Background()
	st := newStore(t)
	sample(t, st)

	cases := []struct {
		name    string
		pattern string
		want    []string
	}{
		{"substring", "film", []string{"/mnt/wd/Movies/Film.2019.1080p.mkv"}},
		{"case insensitive substring", "FILM", []string{"/mnt/wd/Movies/Film.2019.1080p.mkv"}},
		{"glob on name", "*.mkv", []string{
			"/mnt/wd/Movies/Film.2019.1080p.mkv",
			"/mnt/wd/Movies/Season 3/episode-01.mkv",
		}},
		{"uppercase glob", "*.MKV", []string{
			"/mnt/wd/Movies/Film.2019.1080p.mkv",
			"/mnt/wd/Movies/Season 3/episode-01.mkv",
		}},
		{"phrase", `"Season 3"`, []string{
			"/mnt/wd/Movies/Season 3",
			"/mnt/wd/Movies/Season 3/episode-01.mkv",
		}},
		{"path glob", "*/Music/*.flac", []string{"/mnt/wd/Music/track.flac"}},
		{"two terms are ANDed", "season mkv", []string{"/mnt/wd/Movies/Season 3/episode-01.mkv"}},
		{"no match", "nosuchthing", nil},
	}
	for _, c := range cases {
		rows, total, err := st.Search(ctx, SearchOptions{Pattern: c.pattern, Limit: 50})
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if total != int64(len(c.want)) {
			t.Errorf("%s (%q): total = %d, want %d (rows %v)", c.name, c.pattern, total, len(c.want), paths(rows))
		}
		got := paths(rows)
		if len(got) != len(c.want) {
			continue
		}
		for i := range got {
			if got[i] != c.want[i] {
				t.Errorf("%s (%q): row %d = %q, want %q", c.name, c.pattern, i, got[i], c.want[i])
			}
		}
	}
}

func TestSearchFiltersAndSort(t *testing.T) {
	ctx := context.Background()
	st := newStore(t)
	disk := sample(t, st)

	rows, _, err := st.Search(ctx, SearchOptions{Pattern: "mkv", FilesOnly: true, Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range rows {
		if r.IsDir {
			t.Errorf("files-only returned the folder %q", r.Path)
		}
	}

	rows, _, err = st.Search(ctx, SearchOptions{Pattern: "m", DirsOnly: true, Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) == 0 {
		t.Fatal("expected folders matching m")
	}
	for _, r := range rows {
		if !r.IsDir {
			t.Errorf("dirs-only returned the file %q", r.Path)
		}
	}

	// Size filter and descending size order.
	rows, _, err = st.Search(ctx, SearchOptions{Pattern: "m", Sort: "size", MinSize: 100, Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range rows {
		if r.Size < 100 {
			t.Errorf("%q is below the minimum size", r.Path)
		}
	}
	for i := 1; i < len(rows); i++ {
		if rows[i].Size > rows[i-1].Size {
			t.Fatalf("results are not sorted by size: %d then %d", rows[i-1].Size, rows[i].Size)
		}
	}

	// Disk filter: a second disk must not leak into the first one's results.
	other, err := st.EnsureDisk(ctx, "Samsung T7", "/mnt/t7")
	if err != nil {
		t.Fatal(err)
	}
	if err := st.BeginScan(ctx); err != nil {
		t.Fatal(err)
	}
	if err := st.StageBatch(ctx, []Entry{
		{Path: "/mnt/t7/mkv-file.mkv", Parent: "/mnt/t7", Name: "mkv-file.mkv", Size: 10, MTime: 1},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.FinishScan(ctx, other, "/mnt/t7", false, 0); err != nil {
		t.Fatal(err)
	}

	rows, total, err := st.Search(ctx, SearchOptions{Pattern: "mkv", DiskID: other.ID, Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	if total != 1 || len(rows) != 1 || rows[0].DiskLabel != "Samsung T7" {
		t.Fatalf("disk filter returned %v (total %d)", paths(rows), total)
	}

	// The limit must not change the reported total.
	rows, total, err = st.Search(ctx, SearchOptions{Pattern: "mkv", Limit: 1})
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || total != 3 {
		t.Errorf("limit 1 returned %d rows with total %d, want 1 row and total 3", len(rows), total)
	}

	// The disk label travels with every row so a result can say where it lives.
	if rows[0].DiskLabel == "" || rows[0].DiskID != disk.ID && rows[0].DiskID != other.ID {
		t.Errorf("row is missing its disk: %+v", rows[0])
	}
}

func TestChildrenAndStats(t *testing.T) {
	ctx := context.Background()
	st := newStore(t)
	disk := sample(t, st)

	rows, total, err := st.Children(ctx, disk.ID, "/mnt/wd/Movies", 100)
	if err != nil {
		t.Fatal(err)
	}
	if total != 3 {
		t.Fatalf("total = %d, want 3 children of /Movies (Season 3, film, notes)", total)
	}
	if !rows[0].IsDir {
		t.Errorf("folders should sort first, got %q", rows[0].Name)
	}

	stats, err := st.SubtreeStats(ctx, disk.ID, "/mnt/wd/Movies")
	if err != nil {
		t.Fatal(err)
	}
	if stats.Files != 3 || stats.Bytes != 1400+300+5 {
		t.Errorf("stats = %+v, want 3 files and %d bytes", stats, 1400+300+5)
	}

	// The disk root includes everything.
	stats, err = st.SubtreeStats(ctx, disk.ID, "/mnt/wd")
	if err != nil {
		t.Fatal(err)
	}
	if stats.Files != 5 {
		t.Errorf("root stats = %+v, want 5 files", stats)
	}
}

func TestUsage(t *testing.T) {
	ctx := context.Background()
	st := newStore(t)
	disk := sample(t, st)

	u, err := st.Usage(ctx, disk.ID, "/mnt/wd/Movies", 1)
	if err != nil {
		t.Fatal(err)
	}
	if u.Bytes != 1705 || u.Files != 3 {
		t.Fatalf("usage = %+v, want 1705 bytes in 3 files", u)
	}
	if len(u.Children) != 3 {
		t.Fatalf("depth 1 should break the total into 3 children, got %+v", u.Children)
	}
	if u.Children[0].Bytes < u.Children[1].Bytes {
		t.Errorf("children should be sorted by size: %+v", u.Children)
	}
	if got := u.Children[0].Path; got != "/mnt/wd/Movies/Film.2019.1080p.mkv" {
		t.Errorf("largest child = %q", got)
	}

	// Depth 2 splits Season 3 into its own file.
	u, err = st.Usage(ctx, disk.ID, "/mnt/wd/Movies", 2)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, c := range u.Children {
		if c.Path == "/mnt/wd/Movies/Season 3/episode-01.mkv" {
			found = true
		}
	}
	if !found {
		t.Errorf("depth 2 should list the file inside Season 3: %+v", u.Children)
	}

	// The root path works too.
	u, err = st.Usage(ctx, disk.ID, "/", 1)
	if err != nil {
		t.Fatal(err)
	}
	if u.Files != 5 || u.Bytes != 2655 {
		t.Errorf("root usage = %+v", u)
	}
}

func TestExportImportJSONRoundtrip(t *testing.T) {
	ctx := context.Background()
	src := newStore(t)
	sample(t, src)
	disk, err := src.ResolveDisk(ctx, "1")
	if err != nil {
		t.Fatal(err)
	}

	var buf bytes.Buffer
	if err := src.ExportJSON(ctx, disk, &buf); err != nil {
		t.Fatal(err)
	}
	var envelope map[string]any
	if err := json.Unmarshal(buf.Bytes(), &envelope); err != nil {
		t.Fatalf("export is not valid JSON: %v", err)
	}
	if envelope["format"] != CatalogFormat {
		t.Errorf("format = %v", envelope["format"])
	}
	if n, _ := envelope["files"].([]any); len(n) != 9 {
		t.Errorf("exported %d files, want 9", len(n))
	}

	dst := newStore(t)
	res, err := dst.Import(ctx, bytes.NewReader(buf.Bytes()), "auto", "", "")
	if err != nil {
		t.Fatal(err)
	}
	if res.Read != 9 || res.Disk.Label != "WD 4TB #3" {
		t.Fatalf("import read %d files for %q", res.Read, res.Disk.Label)
	}
	if res.Disk.FileCount != 9 {
		t.Errorf("imported disk holds %d files, want 9", res.Disk.FileCount)
	}
	rows, total, err := dst.Search(ctx, SearchOptions{Pattern: "*.mkv", Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	if total != 2 {
		t.Errorf("search after import found %d, want 2 (%v)", total, paths(rows))
	}

	// Importing the same file twice must not duplicate rows.
	res, err = dst.Import(ctx, bytes.NewReader(buf.Bytes()), "json", "", "")
	if err != nil {
		t.Fatal(err)
	}
	if res.Diff.Added != 0 || res.Diff.Changed != 0 {
		t.Errorf("second import changed the catalog: %+v", res.Diff)
	}
	if res.Disk.FileCount != 9 {
		t.Errorf("after a second import the disk holds %d files", res.Disk.FileCount)
	}

	// A label override keeps two machines' catalogs apart.
	res, err = dst.Import(ctx, bytes.NewReader(buf.Bytes()), "json", "NAS copy", "")
	if err != nil {
		t.Fatal(err)
	}
	if res.Disk.Label != "NAS copy" {
		t.Errorf("label override ignored: %q", res.Disk.Label)
	}
}

func TestExportImportCSV(t *testing.T) {
	ctx := context.Background()
	src := newStore(t)
	sample(t, src)
	disk, err := src.ResolveDisk(ctx, "1")
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	if err := src.ExportCSV(ctx, disk, &buf); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(buf.String(), "path,name,size,mtime,is_dir,hash") {
		t.Fatalf("unexpected CSV header: %q", strings.SplitN(buf.String(), "\n", 2)[0])
	}
	if !strings.Contains(buf.String(), "Film.2019.1080p.mkv") {
		t.Error("CSV is missing the film row")
	}

	dst := newStore(t)
	if _, err := dst.Import(ctx, bytes.NewReader(buf.Bytes()), "csv", "", ""); err == nil {
		t.Fatal("CSV import without --label should fail")
	}
	res, err := dst.Import(ctx, bytes.NewReader(buf.Bytes()), "csv", "Imported", "")
	if err != nil {
		t.Fatal(err)
	}
	if res.Disk.FileCount != 9 {
		t.Errorf("CSV import gave %d files, want 9", res.Disk.FileCount)
	}
	if res.Disk.Label != "Imported" {
		t.Errorf("label = %q", res.Disk.Label)
	}
}

func TestForget(t *testing.T) {
	ctx := context.Background()
	st := newStore(t)
	disk := sample(t, st)

	n, err := st.Forget(ctx, disk.ID)
	if err != nil {
		t.Fatal(err)
	}
	if n != 9 {
		t.Errorf("forget removed %d rows, want 9", n)
	}
	disks, err := st.Disks(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(disks) != 0 {
		t.Errorf("disk still listed after forget: %+v", disks)
	}
	rows, total, err := st.Search(ctx, SearchOptions{Pattern: "mkv", Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	if total != 0 || len(rows) != 0 {
		t.Errorf("search after forget returned %v", paths(rows))
	}
}
