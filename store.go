// store.go owns the catalog: the SQLite schema, disk rows, the scan
// staging table and every query the CLI and the web UI run.
package main

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	_ "modernc.org/sqlite"
)

// ErrNotFound is returned when a disk id or label does not exist.
var ErrNotFound = errors.New("no such disk")

// Store is a handle to one catalog database.
type Store struct {
	db *sql.DB
	// Path is the absolute path of the database file.
	Path string
}

// DefaultPath returns the catalog location used when --db is not given.
func defaultCatalogPath() string {
	if p := os.Getenv("DISKCAT_DB"); p != "" {
		return p
	}
	if dir, err := os.UserConfigDir(); err == nil {
		return filepath.Join(dir, "diskcat", "catalog.db")
	}
	return filepath.Join(".diskcat", "catalog.db")
}

// schema is applied on every open. Statements are idempotent; the files table
// must exist before the FTS index that reads it as external content.
const schema = `
CREATE TABLE IF NOT EXISTS disks (
	id           INTEGER PRIMARY KEY AUTOINCREMENT,
	label        TEXT    NOT NULL UNIQUE,
	last_root    TEXT    NOT NULL DEFAULT '',
	created_at   INTEGER NOT NULL,
	last_scan_at INTEGER NOT NULL DEFAULT 0,
	file_count   INTEGER NOT NULL DEFAULT 0,
	total_bytes  INTEGER NOT NULL DEFAULT 0
);

CREATE TABLE IF NOT EXISTS files (
	id      INTEGER PRIMARY KEY,
	disk_id INTEGER NOT NULL REFERENCES disks(id) ON DELETE CASCADE,
	path    TEXT    NOT NULL,
	parent  TEXT    NOT NULL,
	name    TEXT    NOT NULL,
	size    INTEGER NOT NULL,
	mtime   INTEGER NOT NULL,
	is_dir  INTEGER NOT NULL DEFAULT 0,
	hash    TEXT
);

CREATE UNIQUE INDEX IF NOT EXISTS files_disk_path   ON files(disk_id, path);
CREATE INDEX        IF NOT EXISTS files_disk_parent ON files(disk_id, parent);
CREATE INDEX        IF NOT EXISTS files_disk_size   ON files(disk_id, size);
CREATE INDEX        IF NOT EXISTS files_hash        ON files(hash) WHERE hash IS NOT NULL;

CREATE TABLE IF NOT EXISTS scan_staging (
	path   TEXT PRIMARY KEY,
	parent TEXT NOT NULL,
	name   TEXT NOT NULL,
	size   INTEGER NOT NULL,
	mtime  INTEGER NOT NULL,
	is_dir INTEGER NOT NULL DEFAULT 0,
	hash   TEXT
);

CREATE VIRTUAL TABLE IF NOT EXISTS files_fts USING fts5(
	path,
	content='files',
	content_rowid='id',
	tokenize='trigram'
);
`

// Open opens (and creates if needed) the catalog at path.
func openCatalog(path string) (*Store, error) {
	if strings.TrimSpace(path) == "" {
		return nil, errors.New("empty catalog path")
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
		return nil, fmt.Errorf("create catalog directory: %w", err)
	}
	dsn := "file:" + abs +
		"?_pragma=journal_mode(WAL)" +
		"&_pragma=busy_timeout(10000)" +
		"&_pragma=synchronous(NORMAL)" +
		"&_pragma=foreign_keys(ON)" +
		"&_pragma=temp_store(FILE)"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	// One writer at a time keeps the scan path predictable; WAL still lets the
	// web UI read while a scan commits.
	db.SetMaxOpenConns(1)
	db.SetConnMaxLifetime(0)
	if err := db.Ping(); err != nil {
		db.Close()
		return nil, fmt.Errorf("open catalog %s: %w", abs, err)
	}
	s := &Store{db: db, Path: abs}
	if err := s.migrate(); err != nil {
		db.Close()
		return nil, err
	}
	return s, nil
}

func (s *Store) migrate() error {
	for _, stmt := range strings.Split(schema, ";") {
		stmt = strings.TrimSpace(stmt)
		if stmt == "" {
			continue
		}
		if _, err := s.db.Exec(stmt); err != nil {
			return fmt.Errorf("apply schema: %w", err)
		}
	}
	return nil
}

// Close closes the database.
func (s *Store) Close() error { return s.db.Close() }

// DB exposes the underlying handle for tests.
func (s *Store) DB() *sql.DB { return s.db }

// Disk is one catalogued drive, disc or folder.
type Disk struct {
	ID         int64
	Label      string
	Root       string
	CreatedAt  time.Time
	LastScanAt time.Time
	FileCount  int64
	TotalBytes int64
}

// Entry is one filesystem row, as produced by the walker or an import.
type Entry struct {
	Path   string
	Parent string
	Name   string
	Size   int64
	MTime  int64
	IsDir  bool
	Hash   string
}

// FileRow is one row returned by a query.
type FileRow struct {
	ID        int64
	DiskID    int64
	DiskLabel string
	Path      string
	Parent    string
	Name      string
	Size      int64
	MTime     int64
	IsDir     bool
	Hash      string
}

const diskColumns = `id, label, last_root, created_at, last_scan_at, file_count, total_bytes`

func scanDisk(row interface{ Scan(...any) error }) (*Disk, error) {
	var d Disk
	var created, scanned int64
	if err := row.Scan(&d.ID, &d.Label, &d.Root, &created, &scanned, &d.FileCount, &d.TotalBytes); err != nil {
		return nil, err
	}
	d.CreatedAt = time.Unix(created, 0)
	if scanned > 0 {
		d.LastScanAt = time.Unix(scanned, 0)
	}
	return &d, nil
}

// Disks lists every catalogued disk, oldest first.
func (s *Store) Disks(ctx context.Context) ([]Disk, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+diskColumns+` FROM disks ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Disk
	for rows.Next() {
		d, err := scanDisk(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *d)
	}
	return out, rows.Err()
}

// DiskByID looks a disk up by its numeric id.
func (s *Store) DiskByID(ctx context.Context, id int64) (*Disk, error) {
	d, err := scanDisk(s.db.QueryRowContext(ctx, `SELECT `+diskColumns+` FROM disks WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("%w with id %d", ErrNotFound, id)
	}
	return d, err
}

// DiskByLabel looks a disk up by label, ignoring case.
func (s *Store) DiskByLabel(ctx context.Context, label string) (*Disk, error) {
	d, err := scanDisk(s.db.QueryRowContext(ctx, `SELECT `+diskColumns+` FROM disks WHERE label = ? COLLATE NOCASE`, strings.TrimSpace(label)))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("%w labelled %q", ErrNotFound, label)
	}
	return d, err
}

// ResolveDisk turns a user supplied reference into a disk. A reference is
// either a numeric id ("3") or a label ("WD 4TB #3"), id first.
func (s *Store) ResolveDisk(ctx context.Context, ref string) (*Disk, error) {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return nil, errors.New("empty disk reference")
	}
	if id, err := parseID(ref); err == nil {
		if d, err := s.DiskByID(ctx, id); err == nil {
			return d, nil
		}
	}
	d, err := s.DiskByLabel(ctx, ref)
	if err == nil {
		return d, nil
	}
	known, lerr := s.Disks(ctx)
	if lerr != nil || len(known) == 0 {
		return nil, fmt.Errorf("%w: %q (the catalog is empty, run diskcat scan first)", ErrNotFound, ref)
	}
	var labels []string
	for _, k := range known {
		labels = append(labels, fmt.Sprintf("%d=%s", k.ID, k.Label))
	}
	return nil, fmt.Errorf("%w: %q (known disks: %s)", ErrNotFound, ref, strings.Join(labels, ", "))
}

func parseID(s string) (int64, error) {
	var id int64
	_, err := fmt.Sscanf(strings.TrimSpace(s), "%d", &id)
	if err != nil {
		return 0, err
	}
	return id, nil
}

// EnsureDisk returns the disk with this label, creating it if it is new. The
// root is recorded so a later diff knows where the disk was mounted.
func (s *Store) EnsureDisk(ctx context.Context, label, root string) (*Disk, error) {
	label = strings.TrimSpace(label)
	if label == "" {
		return nil, errors.New("a disk label is required")
	}
	if strings.ContainsAny(label, ":\n\t") {
		return nil, fmt.Errorf("label %q cannot contain a colon or a newline: labels are used as <label>:<path> references", label)
	}
	now := time.Now().Unix()
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO disks(label, last_root, created_at) VALUES(?, ?, ?)
		 ON CONFLICT(label) DO UPDATE SET last_root = excluded.last_root`,
		label, root, now)
	if err != nil {
		return nil, err
	}
	return s.DiskByLabel(ctx, label)
}

// BeginScan clears the staging table for a new walk.
func (s *Store) BeginScan(ctx context.Context) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM scan_staging`)
	return err
}

// StageBatch writes a batch of walked entries into the staging table. The
// walker owns batching; one transaction per batch keeps the write path cheap.
func (s *Store) StageBatch(ctx context.Context, batch []Entry) error {
	if len(batch) == 0 {
		return nil
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	stmt, err := tx.PrepareContext(ctx,
		`INSERT OR REPLACE INTO scan_staging(path, parent, name, size, mtime, is_dir, hash) VALUES(?, ?, ?, ?, ?, ?, ?)`)
	if err != nil {
		return err
	}
	defer stmt.Close()
	for _, e := range batch {
		if _, err := stmt.ExecContext(ctx, e.Path, e.Parent, e.Name, e.Size, e.MTime, boolInt(e.IsDir), e.Hash); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

// Diff is what a rescan found against the previous catalog.
type Diff struct {
	Seen     int64
	Added    int64
	Removed  int64
	Changed  int64
	New      []string
	Missing  []string
	Modified []string
}

// Empty reports whether the catalog already matched the disk.
func (d *Diff) Empty() bool { return d.Added == 0 && d.Removed == 0 && d.Changed == 0 }

const (
	notInFiles = `NOT EXISTS (SELECT 1 FROM files f WHERE f.disk_id = ? AND f.path = s.path)`
	wasChanged = `EXISTS (SELECT 1 FROM files f WHERE f.disk_id = ? AND f.path = s.path AND (f.size <> s.size OR f.mtime <> s.mtime))`
)

// FinishScan compares the staged walk with the stored catalog, then (unless
// dryRun) upserts the staged rows, drops the vanished ones and rebuilds the
// search index. It returns the diff either way.
func (s *Store) FinishScan(ctx context.Context, disk *Disk, root string, dryRun bool, sample int) (*Diff, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()

	d := &Diff{}
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM scan_staging`).Scan(&d.Seen); err != nil {
		return nil, err
	}
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM scan_staging s WHERE `+notInFiles, disk.ID).Scan(&d.Added); err != nil {
		return nil, err
	}
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM scan_staging s WHERE `+wasChanged, disk.ID).Scan(&d.Changed); err != nil {
		return nil, err
	}
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM files f WHERE f.disk_id = ? AND NOT EXISTS (SELECT 1 FROM scan_staging s WHERE s.path = f.path)`, disk.ID).Scan(&d.Removed); err != nil {
		return nil, err
	}

	if sample > 0 {
		if d.New, err = queryStrings(ctx, tx, `SELECT s.path FROM scan_staging s WHERE `+notInFiles+` ORDER BY s.path LIMIT ?`, disk.ID, sample); err != nil {
			return nil, err
		}
		if d.Modified, err = queryStrings(ctx, tx, `SELECT s.path FROM scan_staging s WHERE `+wasChanged+` ORDER BY s.path LIMIT ?`, disk.ID, sample); err != nil {
			return nil, err
		}
		if d.Missing, err = queryStrings(ctx, tx, `SELECT f.path FROM files f WHERE f.disk_id = ? AND NOT EXISTS (SELECT 1 FROM scan_staging s WHERE s.path = f.path) ORDER BY f.path LIMIT ?`, disk.ID, sample); err != nil {
			return nil, err
		}
	}

	if dryRun {
		return d, nil
	}

	// A rescan that found nothing new, gone or changed has nothing to write.
	// Skipping the upsert and the index rebuild is what keeps a routine rescan
	// of a large drive cheap.
	if d.Empty() {
		if _, err := tx.ExecContext(ctx,
			`UPDATE disks SET last_root = ?, last_scan_at = ? WHERE id = ?`,
			root, time.Now().Unix(), disk.ID); err != nil {
			return nil, err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM scan_staging`); err != nil {
			return nil, err
		}
		if err := tx.Commit(); err != nil {
			return nil, err
		}
		if refreshed, err := s.DiskByID(ctx, disk.ID); err == nil {
			*disk = *refreshed
		}
		return d, nil
	}

	const upsert = `INSERT INTO files(disk_id, path, parent, name, size, mtime, is_dir, hash)
		SELECT ?, path, parent, name, size, mtime, is_dir, NULLIF(hash, '') FROM scan_staging WHERE true
		ON CONFLICT(disk_id, path) DO UPDATE SET
			parent   = excluded.parent,
			name     = excluded.name,
			size     = excluded.size,
			mtime    = excluded.mtime,
			is_dir   = excluded.is_dir,
			hash     = CASE
				WHEN excluded.hash IS NOT NULL THEN excluded.hash
				WHEN files.size <> excluded.size OR files.mtime <> excluded.mtime THEN NULL
				ELSE files.hash
			END`
	if _, err := tx.ExecContext(ctx, upsert, disk.ID); err != nil {
		return nil, err
	}
	if _, err := tx.ExecContext(ctx,
		`DELETE FROM files WHERE disk_id = ? AND NOT EXISTS (SELECT 1 FROM scan_staging s WHERE s.path = files.path)`,
		disk.ID); err != nil {
		return nil, err
	}
	if _, err := tx.ExecContext(ctx,
		`UPDATE disks SET last_root = ?, last_scan_at = ?,
			file_count  = (SELECT count(*) FROM files WHERE disk_id = ?),
			total_bytes = (SELECT coalesce(sum(size), 0) FROM files WHERE disk_id = ? AND is_dir = 0)
		 WHERE id = ?`,
		root, time.Now().Unix(), disk.ID, disk.ID, disk.ID); err != nil {
		return nil, err
	}
	// One bulk index build beats maintaining the index row by row during a
	// multi-million file scan.
	if _, err := tx.ExecContext(ctx, `INSERT INTO files_fts(files_fts) VALUES('rebuild')`); err != nil {
		return nil, err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM scan_staging`); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	refreshed, err := s.DiskByID(ctx, disk.ID)
	if err == nil {
		*disk = *refreshed
	}
	return d, nil
}

type querier interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}

func queryStrings(ctx context.Context, q querier, query string, args ...any) ([]string, error) {
	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var v string
		if err := rows.Scan(&v); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

// Forget removes a disk and everything catalogued for it.
func (s *Store) Forget(ctx context.Context, diskID int64) (int64, error) {
	var files int64
	if err := s.db.QueryRowContext(ctx, `SELECT count(*) FROM files WHERE disk_id = ?`, diskID).Scan(&files); err != nil {
		return 0, err
	}
	if _, err := s.db.ExecContext(ctx, `DELETE FROM disks WHERE id = ?`, diskID); err != nil {
		return 0, err
	}
	if _, err := s.db.ExecContext(ctx, `INSERT INTO files_fts(files_fts) VALUES('rebuild')`); err != nil {
		return 0, err
	}
	return files, nil
}
