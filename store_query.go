package main

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
)

// SearchOptions is one `diskcat find` invocation.
type SearchOptions struct {
	Pattern   string
	DiskID    int64 // 0 means every disk
	FilesOnly bool
	DirsOnly  bool
	MinSize   int64
	MaxSize   int64
	Sort      string // path, name, size, mtime
	Limit     int
	Offset    int
}

const fileColumns = `f.id, f.disk_id, d.label, f.path, f.parent, f.name, f.size, f.mtime, f.is_dir, coalesce(f.hash, '')`

func scanFileRow(row interface{ Scan(...any) error }) (FileRow, error) {
	var r FileRow
	var isDir int
	err := row.Scan(&r.ID, &r.DiskID, &r.DiskLabel, &r.Path, &r.Parent, &r.Name, &r.Size, &r.MTime, &isDir, &r.Hash)
	r.IsDir = isDir == 1
	return r, err
}

// Search runs a pattern against the catalog and returns the matching rows plus
// the total number of matches before the limit.
func (s *Store) Search(ctx context.Context, opt SearchOptions) ([]FileRow, int64, error) {
	plan, err := parsePattern(opt.Pattern)
	if err != nil {
		return nil, 0, err
	}
	if !plan.HasFilters() {
		return nil, 0, fmt.Errorf("pattern %q has no searchable terms", opt.Pattern)
	}

	from := `FROM files f JOIN disks d ON d.id = f.disk_id`
	var where []string
	var args []any
	if len(plan.FTSTerms) > 0 {
		from = `FROM files_fts JOIN files f ON f.id = files_fts.rowid JOIN disks d ON d.id = f.disk_id`
		where = append(where, `files_fts MATCH ?`)
		args = append(args, plan.FTSQuery())
	}
	if opt.DiskID != 0 {
		where = append(where, `f.disk_id = ?`)
		args = append(args, opt.DiskID)
	}
	if opt.FilesOnly {
		where = append(where, `f.is_dir = 0`)
	}
	if opt.DirsOnly {
		where = append(where, `f.is_dir = 1`)
	}
	if opt.MinSize > 0 {
		where = append(where, `f.size >= ?`)
		args = append(args, opt.MinSize)
	}
	if opt.MaxSize > 0 {
		where = append(where, `f.size <= ?`)
		args = append(args, opt.MaxSize)
	}
	for _, g := range plan.NameGlobs {
		where = append(where, `(f.name GLOB ? OR lower(f.name) GLOB lower(?))`)
		args = append(args, g, g)
	}
	for _, g := range plan.PathGlobs {
		where = append(where, `(f.path GLOB ? OR lower(f.path) GLOB lower(?))`)
		args = append(args, g, g)
	}
	for _, l := range plan.Likes {
		where = append(where, `lower(f.name) LIKE lower(?) ESCAPE '\'`)
		args = append(args, "%"+escapeLike(l)+"%")
	}

	whereSQL := " WHERE " + strings.Join(where, " AND ")

	var total int64
	if err := s.db.QueryRowContext(ctx, `SELECT count(*) `+from+whereSQL, args...).Scan(&total); err != nil {
		return nil, 0, err
	}

	order := `f.path`
	switch opt.Sort {
	case "size":
		order = `f.size DESC, f.path`
	case "mtime":
		order = `f.mtime DESC, f.path`
	case "name":
		order = `f.name COLLATE NOCASE, f.path`
	}
	limit := opt.Limit
	if limit <= 0 {
		limit = 200
	}
	q := `SELECT ` + fileColumns + ` ` + from + whereSQL + ` ORDER BY ` + order + ` LIMIT ? OFFSET ?`
	rows, err := s.db.QueryContext(ctx, q, append(args, limit, opt.Offset)...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	var out []FileRow
	for rows.Next() {
		r, err := scanFileRow(rows)
		if err != nil {
			return nil, 0, err
		}
		out = append(out, r)
	}
	return out, total, rows.Err()
}

func escapeLike(s string) string {
	r := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)
	return r.Replace(s)
}

// Children lists one directory: subdirectories first, then files by name.
func (s *Store) Children(ctx context.Context, diskID int64, parent string, limit int) ([]FileRow, int64, error) {
	var total int64
	if err := s.db.QueryRowContext(ctx,
		`SELECT count(*) FROM files f WHERE f.disk_id = ? AND f.parent = ?`, diskID, parent).Scan(&total); err != nil {
		return nil, 0, err
	}
	if limit <= 0 {
		limit = 500
	}
	rows, err := s.db.QueryContext(ctx,
		`SELECT `+fileColumns+` FROM files f JOIN disks d ON d.id = f.disk_id
		 WHERE f.disk_id = ? AND f.parent = ?
		 ORDER BY f.is_dir DESC, f.name COLLATE NOCASE LIMIT ?`, diskID, parent, limit)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	var out []FileRow
	for rows.Next() {
		r, err := scanFileRow(rows)
		if err != nil {
			return nil, 0, err
		}
		out = append(out, r)
	}
	return out, total, rows.Err()
}

// TreeStats totals one directory subtree.
type TreeStats struct {
	Files int64
	Bytes int64
}

// SubtreeStats sums the files at or below dir.
func (s *Store) SubtreeStats(ctx context.Context, diskID int64, dir string) (TreeStats, error) {
	var st TreeStats
	err := s.db.QueryRowContext(ctx,
		`SELECT count(*), coalesce(sum(size), 0) FROM files
		 WHERE disk_id = ? AND is_dir = 0 AND (path = ? OR path LIKE ? ESCAPE '\')`,
		diskID, dir, likePrefix(dir)).Scan(&st.Files, &st.Bytes)
	return st, err
}

// likePrefix is the LIKE pattern for "everything under dir". The directory
// itself is escaped so a name containing % or _ stays literal, while the
// trailing wildcard is left as a wildcard.
func likePrefix(dir string) string {
	if dir == "/" {
		return "/%"
	}
	return escapeLike(dir) + "/%"
}

// Usage is one node of a `diskcat du` report.
type Usage struct {
	Path     string
	Files    int64
	Bytes    int64
	Children []Usage
}

// Usage sums a directory and breaks the total down `depth` levels deep.
func (s *Store) Usage(ctx context.Context, diskID int64, dir string, depth int) (Usage, error) {
	dir = normalizeDir(dir)
	root := Usage{Path: dir}
	rows, err := s.db.QueryContext(ctx,
		`SELECT path, size, is_dir FROM files
		 WHERE disk_id = ? AND (path = ? OR path LIKE ? ESCAPE '\')`, diskID, dir, likePrefix(dir))
	if err != nil {
		return root, err
	}
	defer rows.Close()
	buckets := map[string]*Usage{}
	var order []string
	for rows.Next() {
		var p string
		var size int64
		var isDir int
		if err := rows.Scan(&p, &size, &isDir); err != nil {
			return root, err
		}
		if p == dir || isDir == 1 {
			continue
		}
		root.Files++
		root.Bytes += size
		key := bucketKey(dir, p, depth)
		b := buckets[key]
		if b == nil {
			b = &Usage{Path: key}
			buckets[key] = b
			order = append(order, key)
		}
		b.Files++
		b.Bytes += size
	}
	if err := rows.Err(); err != nil {
		return root, err
	}
	for _, k := range order {
		root.Children = append(root.Children, *buckets[k])
	}
	sortUsage(root.Children)
	return root, nil
}

func sortUsage(u []Usage) {
	for i := 1; i < len(u); i++ {
		for j := i; j > 0 && u[j].Bytes > u[j-1].Bytes; j-- {
			u[j], u[j-1] = u[j-1], u[j]
		}
	}
}

func normalizeDir(dir string) string {
	if dir == "" {
		return "/"
	}
	dir = strings.ReplaceAll(dir, "\\", "/")
	if !strings.HasPrefix(dir, "/") {
		dir = "/" + dir
	}
	for len(dir) > 1 && strings.HasSuffix(dir, "/") {
		dir = dir[:len(dir)-1]
	}
	return dir
}

// bucketKey is the ancestor of p that sits `depth` levels below dir.
func bucketKey(dir, p string, depth int) string {
	if depth < 1 {
		depth = 1
	}
	rel := strings.TrimPrefix(p, strings.TrimSuffix(dir, "/"))
	rel = strings.TrimPrefix(rel, "/")
	parts := strings.Split(rel, "/")
	if len(parts) > depth {
		parts = parts[:depth]
	}
	base := strings.TrimSuffix(dir, "/")
	return base + "/" + strings.Join(parts, "/")
}

// DupeGroup is a set of files that share a content hash.
type DupeGroup struct {
	Hash  string
	Size  int64
	Count int64
	Paths []string
}

// Duplicates lists hashes that appear on more than one file, largest first.
// Only files hashed with `scan --hash` are considered.
func (s *Store) Duplicates(ctx context.Context, diskID int64, limit int) ([]DupeGroup, error) {
	if limit <= 0 {
		limit = 50
	}
	where := `hash IS NOT NULL AND hash <> ''`
	var args []any
	if diskID != 0 {
		where += ` AND disk_id = ?`
		args = append(args, diskID)
	}
	rows, err := s.db.QueryContext(ctx,
		`SELECT hash, max(size), count(*) FROM files WHERE `+where+
			` GROUP BY hash HAVING count(*) > 1 ORDER BY max(size) * count(*) DESC LIMIT ?`,
		append(args, limit)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var groups []DupeGroup
	for rows.Next() {
		var g DupeGroup
		if err := rows.Scan(&g.Hash, &g.Size, &g.Count); err != nil {
			return nil, err
		}
		groups = append(groups, g)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for i := range groups {
		paths, err := queryStrings(ctx, s.db, `SELECT path FROM files WHERE hash = ? ORDER BY path LIMIT 20`, groups[i].Hash)
		if err != nil {
			return nil, err
		}
		groups[i].Paths = paths
	}
	return groups, nil
}

// ErrNoRows lets callers tell "nothing here" apart from a real failure.
var ErrNoRows = sql.ErrNoRows

// Stat reports whether a path exists in the catalog.
func (s *Store) Stat(ctx context.Context, diskID int64, p string) (FileRow, error) {
	row := s.db.QueryRowContext(ctx,
		`SELECT `+fileColumns+` FROM files f JOIN disks d ON d.id = f.disk_id WHERE f.disk_id = ? AND f.path = ?`, diskID, p)
	r, err := scanFileRow(row)
	if errors.Is(err, sql.ErrNoRows) {
		return FileRow{}, fmt.Errorf("%w: %s", ErrNotFound, p)
	}
	return r, err
}
