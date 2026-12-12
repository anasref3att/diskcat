package main

import (
	"context"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"
)

// CatalogFormat is the format tag written at the top of a JSON export.
const CatalogFormat = "diskcat-catalog/1"

// CatalogFile is one row in an exported catalog.
type CatalogFile struct {
	Path  string `json:"path"`
	Name  string `json:"name"`
	Size  int64  `json:"size"`
	MTime int64  `json:"mtime"`
	IsDir bool   `json:"is_dir"`
	Hash  string `json:"hash,omitempty"`
}

type catalogHeader struct {
	Format     string `json:"format"`
	Label      string `json:"label"`
	Root       string `json:"root"`
	ExportedAt string `json:"exported_at"`
	FileCount  int64  `json:"file_count"`
	TotalBytes int64  `json:"total_bytes"`
}

// ExportJSON streams one disk's catalog as JSON, writing as it reads so a
// million file disk never has to fit in memory.
func (s *Store) ExportJSON(ctx context.Context, disk *Disk, w io.Writer) error {
	hdr := catalogHeader{
		Format:     CatalogFormat,
		Label:      disk.Label,
		Root:       disk.Root,
		ExportedAt: time.Now().UTC().Format(time.RFC3339),
		FileCount:  disk.FileCount,
		TotalBytes: disk.TotalBytes,
	}
	head, err := json.Marshal(hdr)
	if err != nil {
		return err
	}
	if _, err := fmt.Fprintf(w, "%s", strings.TrimSuffix(string(head), "}")+`,"files":[`); err != nil {
		return err
	}
	rows, err := s.db.QueryContext(ctx,
		`SELECT path, name, size, mtime, is_dir, coalesce(hash, '') FROM files WHERE disk_id = ? ORDER BY path`, disk.ID)
	if err != nil {
		return err
	}
	defer rows.Close()
	enc := json.NewEncoder(w)
	first := true
	for rows.Next() {
		var f CatalogFile
		var isDir int
		if err := rows.Scan(&f.Path, &f.Name, &f.Size, &f.MTime, &isDir, &f.Hash); err != nil {
			return err
		}
		f.IsDir = isDir == 1
		if !first {
			if _, err := io.WriteString(w, ","); err != nil {
				return err
			}
		}
		first = false
		if err := enc.Encode(f); err != nil {
			return err
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	_, err = io.WriteString(w, "]}\n")
	return err
}

// ExportCSV streams one disk's catalog as CSV.
func (s *Store) ExportCSV(ctx context.Context, disk *Disk, w io.Writer) error {
	cw := csv.NewWriter(w)
	if err := cw.Write([]string{"path", "name", "size", "mtime", "is_dir", "hash"}); err != nil {
		return err
	}
	rows, err := s.db.QueryContext(ctx,
		`SELECT path, name, size, mtime, is_dir, coalesce(hash, '') FROM files WHERE disk_id = ? ORDER BY path`, disk.ID)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var path, name, hash string
		var size, mtime int64
		var isDir int
		if err := rows.Scan(&path, &name, &size, &mtime, &isDir, &hash); err != nil {
			return err
		}
		if err := cw.Write([]string{
			path, name, strconv.FormatInt(size, 10), strconv.FormatInt(mtime, 10), strconv.Itoa(isDir), hash,
		}); err != nil {
			return err
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	cw.Flush()
	return cw.Error()
}

// ImportResult reports what an import added.
type ImportResult struct {
	Disk *Disk
	Diff *Diff
	Read int64
}

// Import reads a catalog written by ExportJSON or ExportCSV. format is
// "json", "csv" or "auto".
func (s *Store) Import(ctx context.Context, r io.Reader, format, labelOverride, root string) (ImportResult, error) {
	pr := &peekReader{r: r}
	format = strings.ToLower(strings.TrimSpace(format))
	if format == "" || format == "auto" {
		format = "csv"
		if b, err := pr.peek(1); err == nil && strings.TrimSpace(string(b)) == "{" {
			format = "json"
		}
	}
	if err := s.BeginScan(ctx); err != nil {
		return ImportResult{}, err
	}
	var (
		label string
		count int64
		err   error
	)
	switch format {
	case "json":
		label, count, err = s.importJSON(ctx, pr, labelOverride)
	case "csv":
		label, count, err = s.importCSV(ctx, pr, labelOverride)
	default:
		return ImportResult{}, fmt.Errorf("unknown import format %q (use json, csv or auto)", format)
	}
	if err != nil {
		return ImportResult{}, err
	}
	disk, err := s.EnsureDisk(ctx, label, root)
	if err != nil {
		return ImportResult{}, err
	}
	diff, err := s.FinishScan(ctx, disk, root, false, 5)
	if err != nil {
		return ImportResult{}, err
	}
	return ImportResult{Disk: disk, Diff: diff, Read: count}, nil
}

func (s *Store) stage(ctx context.Context, batch *[]Entry, f CatalogFile) error {
	parent := "/"
	if i := strings.LastIndex(f.Path, "/"); i > 0 {
		parent = f.Path[:i]
	}
	name := f.Name
	if name == "" {
		name = f.Path[strings.LastIndex(f.Path, "/")+1:]
	}
	*batch = append(*batch, Entry{
		Path: f.Path, Parent: parent, Name: name,
		Size: f.Size, MTime: f.MTime, IsDir: f.IsDir, Hash: f.Hash,
	})
	if len(*batch) < 2000 {
		return nil
	}
	if err := s.StageBatch(ctx, *batch); err != nil {
		return err
	}
	*batch = (*batch)[:0]
	return nil
}

func (s *Store) importJSON(ctx context.Context, r io.Reader, labelOverride string) (string, int64, error) {
	dec := json.NewDecoder(r)
	tok, err := dec.Token()
	if err != nil {
		return "", 0, fmt.Errorf("read catalog: %w", err)
	}
	if d, ok := tok.(json.Delim); !ok || d != '{' {
		return "", 0, fmt.Errorf("not a diskcat catalog: expected a JSON object")
	}
	label := ""
	var count int64
	var batch []Entry
	for dec.More() {
		keyTok, err := dec.Token()
		if err != nil {
			return "", 0, err
		}
		key, _ := keyTok.(string)
		switch key {
		case "files":
			if _, err := dec.Token(); err != nil { // '['
				return "", 0, err
			}
			for dec.More() {
				var f CatalogFile
				if err := dec.Decode(&f); err != nil {
					return "", 0, err
				}
				if err := s.stage(ctx, &batch, f); err != nil {
					return "", 0, err
				}
				count++
			}
			if _, err := dec.Token(); err != nil { // ']'
				return "", 0, err
			}
		case "label":
			var v string
			if err := dec.Decode(&v); err != nil {
				return "", 0, err
			}
			label = v
		default:
			var skip json.RawMessage
			if err := dec.Decode(&skip); err != nil {
				return "", 0, err
			}
		}
	}
	if err := s.StageBatch(ctx, batch); err != nil {
		return "", 0, err
	}
	if labelOverride != "" {
		label = labelOverride
	}
	if strings.TrimSpace(label) == "" {
		return "", 0, fmt.Errorf("the catalog has no disk label; pass --label")
	}
	return label, count, nil
}

func (s *Store) importCSV(ctx context.Context, r io.Reader, labelOverride string) (string, int64, error) {
	cr := csv.NewReader(r)
	cr.FieldsPerRecord = -1
	head, err := cr.Read()
	if err != nil {
		return "", 0, fmt.Errorf("read CSV header: %w", err)
	}
	idx := map[string]int{}
	for i, h := range head {
		idx[strings.ToLower(strings.TrimSpace(h))] = i
	}
	for _, need := range []string{"path", "size", "mtime"} {
		if _, ok := idx[need]; !ok {
			return "", 0, fmt.Errorf("CSV is missing a %q column (expected path,name,size,mtime,is_dir,hash)", need)
		}
	}
	var count int64
	var batch []Entry
	for {
		rec, err := cr.Read()
		if err == io.EOF {
			break
		}
		if err != nil {
			return "", 0, err
		}
		get := func(col string) string {
			i, ok := idx[col]
			if !ok || i >= len(rec) {
				return ""
			}
			return rec[i]
		}
		size, _ := strconv.ParseInt(strings.TrimSpace(get("size")), 10, 64)
		mtime, _ := strconv.ParseInt(strings.TrimSpace(get("mtime")), 10, 64)
		f := CatalogFile{
			Path:  strings.ReplaceAll(get("path"), "\\", "/"),
			Name:  get("name"),
			Size:  size,
			MTime: mtime,
			IsDir: get("is_dir") == "1" || strings.EqualFold(get("is_dir"), "true"),
			Hash:  get("hash"),
		}
		if f.Path == "" {
			continue
		}
		if err := s.stage(ctx, &batch, f); err != nil {
			return "", 0, err
		}
		count++
	}
	if err := s.StageBatch(ctx, batch); err != nil {
		return "", 0, err
	}
	if labelOverride == "" {
		return "", 0, fmt.Errorf("CSV has no disk label; pass --label \"My disk\"")
	}
	return labelOverride, count, nil
}

// peekReader lets the importer sniff the first byte without losing it.
type peekReader struct {
	r    io.Reader
	buf  []byte
	done bool
}

func (p *peekReader) peek(n int) ([]byte, error) {
	if p.done {
		return p.buf, nil
	}
	b := make([]byte, n)
	m, err := io.ReadFull(p.r, b)
	if err != nil && err != io.ErrUnexpectedEOF && err != io.EOF {
		return nil, err
	}
	p.buf = b[:m]
	p.done = true
	return p.buf, nil
}

func (p *peekReader) Read(b []byte) (int, error) {
	if len(p.buf) > 0 {
		n := copy(b, p.buf)
		p.buf = p.buf[n:]
		return n, nil
	}
	return p.r.Read(b)
}
