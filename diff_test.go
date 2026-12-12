package main

import (
	"context"
	"testing"
)

func rescan(t *testing.T, st *Store, disk *Disk, entries []Entry, dryRun bool) *Diff {
	t.Helper()
	ctx := context.Background()
	if err := st.BeginScan(ctx); err != nil {
		t.Fatal(err)
	}
	if err := st.StageBatch(ctx, entries); err != nil {
		t.Fatal(err)
	}
	diff, err := st.FinishScan(ctx, disk, testRoot, dryRun, 5)
	if err != nil {
		t.Fatalf("finish scan: %v", err)
	}
	return diff
}

func TestRescanDiff(t *testing.T) {
	st := newStore(t)
	disk := seed(t, st, "WD 4TB #3", []Entry{
		mk("/Movies/a.mkv", 100, false, 1000),
		mk("/Movies/b.mkv", 200, false, 1000),
		mk("/Music/c.flac", 300, false, 1000),
	})

	diff := rescan(t, st, disk, []Entry{
		mk("/Movies/a.mkv", 100, false, 1000),   // unchanged
		mk("/Movies/b.mkv", 250, false, 1000),   // size changed
		mk("/Movies/new.mkv", 400, false, 2000), // new file
	}, false)

	if diff.Added != 1 {
		t.Errorf("Added = %d, want 1", diff.Added)
	}
	if diff.Removed != 1 {
		t.Errorf("Removed = %d, want 1", diff.Removed)
	}
	if diff.Changed != 1 {
		t.Errorf("Changed = %d, want 1", diff.Changed)
	}
	if len(diff.New) != 1 || diff.New[0] != "/mnt/wd/Movies/new.mkv" {
		t.Errorf("New = %v", diff.New)
	}
	if len(diff.Missing) != 1 || diff.Missing[0] != "/mnt/wd/Music/c.flac" {
		t.Errorf("Missing = %v", diff.Missing)
	}
	if len(diff.Modified) != 1 || diff.Modified[0] != "/mnt/wd/Movies/b.mkv" {
		t.Errorf("Modified = %v", diff.Modified)
	}
	if diff.Seen != 3 {
		t.Errorf("Seen = %d, want 3", diff.Seen)
	}
	if diff.Empty() {
		t.Error("a scan with changes should not report itself as empty")
	}

	// The catalog now matches the disk.
	ctx := context.Background()
	rows, total, err := st.Search(ctx, SearchOptions{Pattern: "mkv", DiskID: disk.ID, Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	if total != 3 {
		t.Fatalf("catalog holds %d mkv rows after rescan, want 3 (%v)", total, paths(rows))
	}
	refreshed, err := st.DiskByID(ctx, disk.ID)
	if err != nil {
		t.Fatal(err)
	}
	if refreshed.FileCount != 3 || refreshed.TotalBytes != 100+250+400 {
		t.Errorf("disk totals after rescan = %+v", refreshed)
	}

	// A rescan with nothing changed reports nothing.
	diff = rescan(t, st, disk, []Entry{
		mk("/Movies/a.mkv", 100, false, 1000),
		mk("/Movies/b.mkv", 250, false, 1000),
		mk("/Movies/new.mkv", 400, false, 2000),
	}, false)
	if !diff.Empty() {
		t.Errorf("second rescan should be empty, got %+v", diff)
	}
}

func TestDryRunWritesNothing(t *testing.T) {
	st := newStore(t)
	disk := seed(t, st, "WD 4TB #3", []Entry{
		mk("/Movies/a.mkv", 100, false, 1000),
	})

	diff := rescan(t, st, disk, []Entry{
		mk("/Movies/a.mkv", 100, false, 1000),
		mk("/Movies/extra.mkv", 10, false, 1000),
	}, true)

	if diff.Added != 1 {
		t.Errorf("Added = %d, want 1", diff.Added)
	}
	ctx := context.Background()
	_, total, err := st.Search(ctx, SearchOptions{Pattern: "extra", Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	if total != 0 {
		t.Error("a dry run must not write to the catalog")
	}
}

func TestRescanKeepsOrDropsHashes(t *testing.T) {
	ctx := context.Background()
	st := newStore(t)
	disk := seed(t, st, "WD 4TB #3", []Entry{
		mk("/Movies/a.mkv", 100, false, 1000),
		mk("/Movies/b.mkv", 100, false, 1000),
	})
	// Give the two files the same hash, as a --hash scan would.
	if _, err := st.DB().ExecContext(ctx,
		`UPDATE files SET hash = 'deadbeef' WHERE path IN ('/mnt/wd/Movies/a.mkv', '/mnt/wd/Movies/b.mkv')`); err != nil {
		t.Fatal(err)
	}

	// A plain rescan of unchanged files keeps the hashes.
	rescan(t, st, disk, []Entry{
		mk("/Movies/a.mkv", 100, false, 1000),
		mk("/Movies/b.mkv", 100, false, 1000),
	}, false)
	groups, err := st.Duplicates(ctx, disk.ID, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(groups) != 1 || groups[0].Count != 2 {
		t.Fatalf("duplicates after rescan = %+v", groups)
	}

	// A file that changed without a new hash must lose the stale one.
	rescan(t, st, disk, []Entry{
		mk("/Movies/a.mkv", 100, false, 1000),
		mk("/Movies/b.mkv", 999, false, 3000),
	}, false)
	groups, err = st.Duplicates(ctx, disk.ID, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(groups) != 0 {
		t.Errorf("a changed file kept its stale hash: %+v", groups)
	}
}

func TestRescanMovesFiles(t *testing.T) {
	st := newStore(t)
	disk := seed(t, st, "WD 4TB #3", []Entry{
		mk("/Movies/a.mkv", 100, false, 1000),
	})
	// Same file, new path: one removal and one addition, never a duplicate.
	diff := rescan(t, st, disk, []Entry{
		mk("/Films/a.mkv", 100, false, 1000),
	}, false)
	if diff.Added != 1 || diff.Removed != 1 {
		t.Errorf("move should be one add and one remove, got %+v", diff)
	}
	ctx := context.Background()
	_, total, err := st.Search(ctx, SearchOptions{Pattern: "a.mkv", Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	if total != 1 {
		t.Errorf("catalog holds %d copies after a move, want 1", total)
	}
}
