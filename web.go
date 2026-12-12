// web.go serves the small embedded UI: one search box, results with the
// disk label, and a click-through folder tree.
package main

import (
	_ "embed"
	"encoding/json"
	"net/http"
	"path"
	"strconv"
	"strings"
	"time"
)

//go:embed index.html
var indexHTML []byte

// webHandler returns the UI and its JSON API.
func webHandler(st *Store) http.Handler {
	mux := http.NewServeMux()

	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-cache")
		w.Write(indexHTML)
	})

	mux.HandleFunc("/healthz", func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte("ok\n"))
	})

	mux.HandleFunc("/api/disks", func(w http.ResponseWriter, r *http.Request) {
		disks, err := st.Disks(r.Context())
		if err != nil {
			writeError(w, err)
			return
		}
		type diskJSON struct {
			ID         int64  `json:"id"`
			Label      string `json:"label"`
			Root       string `json:"root"`
			FileCount  int64  `json:"file_count"`
			TotalBytes int64  `json:"total_bytes"`
			LastScan   string `json:"last_scan"`
		}
		out := struct {
			Disks  []diskJSON `json:"disks"`
			Totals struct {
				Disks int   `json:"disks"`
				Files int64 `json:"files"`
				Bytes int64 `json:"bytes"`
			} `json:"totals"`
		}{Disks: []diskJSON{}}
		for _, d := range disks {
			out.Disks = append(out.Disks, diskJSON{
				ID: d.ID, Label: d.Label, Root: d.Root,
				FileCount: d.FileCount, TotalBytes: d.TotalBytes,
				LastScan: formatTime(d.LastScanAt),
			})
			out.Totals.Disks++
			out.Totals.Files += d.FileCount
			out.Totals.Bytes += d.TotalBytes
		}
		writeJSON(w, out)
	})

	mux.HandleFunc("/api/search", func(w http.ResponseWriter, r *http.Request) {
		q := strings.TrimSpace(r.URL.Query().Get("q"))
		if q == "" {
			writeJSON(w, map[string]any{"pattern": "", "total": 0, "shown": 0, "results": []any{}})
			return
		}
		opt := SearchOptions{
			Pattern: q,
			DiskID:  atoi64(r.URL.Query().Get("disk")),
			Sort:    r.URL.Query().Get("sort"),
			Limit:   clamp(atoi(r.URL.Query().Get("limit")), 1, 1000, 200),
		}
		rows, total, err := st.Search(r.Context(), opt)
		if err != nil {
			writeError(w, err)
			return
		}
		writeJSON(w, map[string]any{
			"pattern": q,
			"total":   total,
			"shown":   len(rows),
			"results": fileRows(rows, ""),
		})
	})

	mux.HandleFunc("/api/browse", func(w http.ResponseWriter, r *http.Request) {
		diskID := atoi64(r.URL.Query().Get("disk"))
		disk, err := st.DiskByID(r.Context(), diskID)
		if err != nil {
			writeError(w, err)
			return
		}
		abs, rel := browsePath(disk.Root, r.URL.Query().Get("path"))
		rows, total, err := st.Children(r.Context(), disk.ID, abs, clamp(atoi(r.URL.Query().Get("limit")), 1, 2000, 500))
		if err != nil {
			writeError(w, err)
			return
		}
		stats, err := st.SubtreeStats(r.Context(), disk.ID, abs)
		if err != nil {
			writeError(w, err)
			return
		}
		writeJSON(w, map[string]any{
			"disk":    map[string]any{"id": disk.ID, "label": disk.Label},
			"path":    rel,
			"crumbs":  crumbs(disk.Label, rel),
			"total":   total,
			"stats":   map[string]any{"files": stats.Files, "bytes": stats.Bytes},
			"entries": fileRows(rows, disk.Root),
		})
	})

	return mux
}

func fileRows(rows []FileRow, root string) []map[string]any {
	out := make([]map[string]any, 0, len(rows))
	root = strings.TrimSuffix(strings.ReplaceAll(root, "\\", "/"), "/")
	for _, r := range rows {
		rel := r.Path
		if root != "" && strings.HasPrefix(r.Path, root) {
			rel = strings.TrimPrefix(r.Path, root)
			if rel == "" {
				rel = "/"
			}
		}
		out = append(out, map[string]any{
			"name":    r.Name,
			"path":    r.Path,
			"rel":     rel,
			"parent":  r.Parent,
			"size":    r.Size,
			"mtime":   r.MTime,
			"is_dir":  r.IsDir,
			"disk":    r.DiskLabel,
			"disk_id": r.DiskID,
			"hash":    r.Hash,
		})
	}
	return out
}

// browsePath accepts either a path inside the disk root or a path relative to
// it, so a folder clicked in search results and a folder walked to from the
// root both work.
func browsePath(root, p string) (abs, rel string) {
	root = strings.TrimSuffix(strings.ReplaceAll(root, "\\", "/"), "/")
	p = strings.TrimSpace(p)
	if p == "" {
		p = "/"
	}
	if root != "" && strings.HasPrefix(p, root) {
		rel = strings.TrimPrefix(p, root)
		if rel == "" {
			rel = "/"
		}
		return p, rel
	}
	if !strings.HasPrefix(p, "/") {
		p = "/" + p
	}
	rel = path.Clean(p)
	return joinRoot(root, rel), rel
}

type crumb struct {
	Name string `json:"name"`
	Path string `json:"path"`
}

func crumbs(label, p string) []crumb {
	out := []crumb{{Name: label, Path: "/"}}
	if p == "/" || p == "" {
		return out
	}
	cur := ""
	for _, part := range strings.Split(strings.Trim(p, "/"), "/") {
		if part == "" {
			continue
		}
		cur += "/" + part
		out = append(out, crumb{Name: part, Path: cur})
	}
	return out
}

func formatTime(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.Format("2006-01-02 15:04")
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	enc.Encode(v)
}

func writeError(w http.ResponseWriter, err error) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(http.StatusBadRequest)
	json.NewEncoder(w).Encode(map[string]string{"error": err.Error()})
}

func atoi(s string) int {
	n, _ := strconv.Atoi(s)
	return n
}

func atoi64(s string) int64 {
	n, _ := strconv.ParseInt(s, 10, 64)
	return n
}

func clamp(v, lo, hi, def int) int {
	if v <= 0 {
		return def
	}
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}
