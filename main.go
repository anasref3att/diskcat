// Command diskcat keeps a searchable catalog of drives and discs you are not
// currently plugged in.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"text/tabwriter"
	"time"
)

// version is stamped into builds by the linker: -X main.version=...
var version = "0.1.0"

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	if len(os.Args) < 2 {
		usage(os.Stdout)
		return
	}
	var err error
	switch os.Args[1] {
	case "scan":
		err = cmdScan(ctx, os.Args[2:])
	case "diff":
		err = cmdDiff(ctx, os.Args[2:])
	case "find":
		err = cmdFind(ctx, os.Args[2:])
	case "ls":
		err = cmdLs(ctx, os.Args[2:])
	case "disks":
		err = cmdDisks(ctx, os.Args[2:])
	case "du":
		err = cmdDu(ctx, os.Args[2:])
	case "dupes":
		err = cmdDupes(ctx, os.Args[2:])
	case "export":
		err = cmdExport(ctx, os.Args[2:])
	case "import":
		err = cmdImport(ctx, os.Args[2:])
	case "forget":
		err = cmdForget(ctx, os.Args[2:])
	case "serve":
		err = cmdServe(ctx, os.Args[2:])
	case "version", "-v", "--version":
		fmt.Printf("diskcat %s\n", version)
	case "help", "-h", "--help":
		usage(os.Stdout)
	default:
		fmt.Fprintf(os.Stderr, "diskcat: unknown command %q\n\n", os.Args[1])
		usage(os.Stderr)
		os.Exit(2)
	}
	if err != nil {
		if errors.Is(err, context.Canceled) {
			fmt.Fprintln(os.Stderr, "diskcat: interrupted")
			os.Exit(130)
		}
		fmt.Fprintf(os.Stderr, "diskcat: %v\n", err)
		os.Exit(1)
	}
}

func usage(w io.Writer) {
	fmt.Fprint(w, `diskcat - a searchable offline catalog of your drives and discs

  diskcat scan <path> --label "WD 4TB #3"   walk a mounted drive into the catalog
  diskcat find '*.mkv' --disk 3             search without the drive plugged in
  diskcat ls 3:/Movies                      list a folder
  diskcat du 3:/Movies --depth 2            size of a folder and its children
  diskcat diff 3 /mnt/wd4tb                 what changed on the drive since the scan
  diskcat disks                             every catalogued disk
  diskcat dupes --disk 3                    identical files across disks (needs --hash)
  diskcat export 3 --format json > wd3.json save a catalog, import it elsewhere
  diskcat import wd3.json                   load a catalog from another machine
  diskcat serve                             web UI on http://127.0.0.1:8080
  diskcat forget 3                          drop a disk from the catalog

Patterns: 'holiday' is a substring, '*.mkv' is a glob, '"season 3"' is a phrase.
Every command takes --db to point at another catalog (default: `+defaultCatalogPath()+`).
`)
}

// ---------------------------------------------------------------- helpers

func openStore(path string) (*Store, error) { return openCatalog(path) }

func commas(n int64) string {
	s := strconv.FormatInt(n, 10)
	neg := strings.HasPrefix(s, "-")
	if neg {
		s = s[1:]
	}
	var out []byte
	for i, c := range []byte(s) {
		if i > 0 && (len(s)-i)%3 == 0 {
			out = append(out, ',')
		}
		out = append(out, c)
	}
	if neg {
		return "-" + string(out)
	}
	return string(out)
}

// humanBytes prints decimal units, the way drive vendors sell them.
func humanBytes(n int64) string {
	if n < 0 {
		return "-"
	}
	const unit = 1000
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	units := []string{"KB", "MB", "GB", "TB", "PB", "EB"}
	v := float64(n)
	i := -1
	for v >= unit && i < len(units)-1 {
		v /= unit
		i++
	}
	if v >= 100 {
		return fmt.Sprintf("%.0f %s", v, units[i])
	}
	return fmt.Sprintf("%.1f %s", v, units[i])
}

// plural picks the singular or plural word for n.
func plural(n int64, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}

func humanTime(unix int64) string {
	if unix <= 0 {
		return "-"
	}
	return time.Unix(unix, 0).Format("2006-01-02 15:04")
}

// parseSize accepts 1024, 10K, 1.5M, 2G, 4TB. Bare numbers are bytes.
func parseSize(s string) (int64, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0, nil
	}
	mult := int64(1)
	last := s[len(s)-1]
	if last < '0' || last > '9' {
		switch last {
		case 'k', 'K':
			mult = 1000
		case 'm', 'M':
			mult = 1000 * 1000
		case 'g', 'G':
			mult = 1000 * 1000 * 1000
		case 't', 'T':
			mult = 1000 * 1000 * 1000 * 1000
		default:
			return 0, fmt.Errorf("cannot read size %q (use 1024, 10K, 1.5M, 2G, 4TB)", s)
		}
		s = s[:len(s)-1]
	}
	v, err := strconv.ParseFloat(strings.TrimSpace(s), 64)
	if err != nil {
		return 0, fmt.Errorf("cannot read size %q (use 1024, 10K, 1.5M, 2G, 4TB)", s)
	}
	return int64(v * float64(mult)), nil
}

// parseArgs reads flags and positional arguments in any order, so the natural
// `diskcat scan /Volumes/WD4TB --label "WD 4TB #3"` works as well as the
// flags-first spelling. It returns the positional arguments.
func parseArgs(fs *flag.FlagSet, args []string) []string {
	var flags, positional []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			positional = append(positional, args[i+1:]...)
			break
		}
		if len(a) > 1 && a[0] == '-' {
			flags = append(flags, a)
			name := strings.TrimLeft(a, "-")
			if strings.Contains(name, "=") {
				continue
			}
			f := fs.Lookup(name)
			if f == nil {
				continue // let Parse report the unknown flag
			}
			if bf, ok := f.Value.(interface{ IsBoolFlag() bool }); ok && bf.IsBoolFlag() {
				continue
			}
			if i+1 < len(args) {
				flags = append(flags, args[i+1])
				i++
			}
			continue
		}
		positional = append(positional, a)
	}
	if err := fs.Parse(flags); err != nil {
		os.Exit(2)
	}
	return positional
}

func isTerminal(f *os.File) bool {
	fi, err := f.Stat()
	if err != nil {
		return false
	}
	return fi.Mode()&os.ModeCharDevice != 0
}

func newTabWriter(w io.Writer) *tabwriter.Writer {
	return tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
}

// ---------------------------------------------------------------- scan

func cmdScan(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("scan", flag.ExitOnError)
	label := fs.String("label", "", `label for the disk, for example "WD 4TB #3"`)
	dbPath := fs.String("db", defaultCatalogPath(), "catalog database")
	hash := fs.Bool("hash", false, "record a SHA-256 per file (slower; enables `diskcat dupes`)")
	jobs := fs.Int("jobs", 0, "parallel directory readers (default: 8, or twice the CPU count)")
	quiet := fs.Bool("quiet", false, "no progress output")
	asJSON := fs.Bool("json", false, "print a machine readable summary")
	samples := fs.Int("samples", 10, "how many new, changed and missing paths to print")
	fs.Usage = func() {
		fmt.Fprint(os.Stderr, "usage: diskcat scan <path> --label \"My drive\" [--hash] [--jobs N] [--db path]\n\n")
		fs.PrintDefaults()
	}
	rest := parseArgs(fs, args)
	if len(rest) != 1 {
		return errors.New(`scan takes exactly one path, for example: diskcat scan /Volumes/WD4TB --label "WD 4TB #3"`)
	}
	if strings.TrimSpace(*label) == "" {
		return errors.New(`--label is required: it is how you refer to this disk later, for example --label "WD 4TB #3"`)
	}
	root, err := filepath.Abs(rest[0])
	if err != nil {
		return err
	}

	st, err := openStore(*dbPath)
	if err != nil {
		return err
	}
	defer st.Close()

	disk, err := st.EnsureDisk(ctx, *label, root)
	if err != nil {
		return err
	}
	first := disk.FileCount == 0 && disk.LastScanAt.IsZero()

	if !*quiet && !*asJSON {
		fmt.Fprintf(os.Stderr, "scanning %s as %q\n", root, disk.Label)
	}
	res, diff, err := runScan(ctx, st, disk, root, *hash, *jobs, *quiet, false)
	if err != nil {
		return err
	}
	if *asJSON {
		return printJSON(os.Stdout, map[string]any{
			"disk": map[string]any{
				"id": disk.ID, "label": disk.Label, "root": disk.Root,
				"files": disk.FileCount, "bytes": disk.TotalBytes,
			},
			"scan": map[string]any{
				"files": res.Files, "dirs": res.Dirs, "bytes": res.Bytes,
				"skipped": res.Skipped, "errors": res.Errors,
				"seconds":       round2(res.Duration.Seconds()),
				"entries_per_s": round0(res.EntriesPerSecond()),
				"hashed":        *hash,
			},
			"diff": map[string]any{
				"first_scan": first, "added": diff.Added, "removed": diff.Removed,
				"changed": diff.Changed, "new": diff.New, "missing": diff.Missing, "modified": diff.Modified,
			},
		})
	}

	fmt.Printf("%s  %s files, %s in %s (%s entries/s)\n",
		disk.Label, commas(res.Files), humanBytes(res.Bytes),
		res.Duration.Round(10*time.Millisecond), commas(int64(round0(res.EntriesPerSecond()))))
	if res.Skipped > 0 || res.Errors > 0 {
		fmt.Printf("  skipped %s links or special files, %s unreadable\n", commas(res.Skipped), commas(res.Errors))
	}
	if first {
		fmt.Printf("  first scan: catalogued %s files, %s\n", commas(disk.FileCount), humanBytes(disk.TotalBytes))
		return nil
	}
	if diff.Empty() {
		fmt.Printf("  no changes: %s files, %s\n", commas(disk.FileCount), humanBytes(disk.TotalBytes))
		return nil
	}
	fmt.Printf("  changes: +%s new, -%s gone, ~%s changed\n", commas(diff.Added), commas(diff.Removed), commas(diff.Changed))
	printSamples("+", diff.New, *samples)
	printSamples("-", diff.Missing, *samples)
	printSamples("~", diff.Modified, *samples)
	fmt.Printf("  catalog now %s files, %s\n", commas(disk.FileCount), humanBytes(disk.TotalBytes))
	return nil
}

func printSamples(prefix string, paths []string, limit int) {
	if limit <= 0 || len(paths) == 0 {
		return
	}
	if len(paths) > limit {
		paths = paths[:limit]
	}
	for _, p := range paths {
		fmt.Printf("    %s %s\n", prefix, p)
	}
}

func runScan(ctx context.Context, st *Store, disk *Disk, root string, hash bool, jobs int, quiet, dryRun bool) (WalkResult, *Diff, error) {
	if err := st.BeginScan(ctx); err != nil {
		return WalkResult{}, nil, err
	}
	tty := isTerminal(os.Stderr)
	last := time.Now()
	progress := func(files, bytes, dirs int64) {
		if quiet {
			return
		}
		if tty {
			fmt.Fprintf(os.Stderr, "\r  %s files, %s walked ", commas(files), humanBytes(bytes))
			return
		}
		if time.Since(last) < 5*time.Second {
			return
		}
		last = time.Now()
		fmt.Fprintf(os.Stderr, "  %s files, %s walked\n", commas(files), humanBytes(bytes))
	}
	res, err := walkTree(ctx, WalkOptions{
		Root:          root,
		Hash:          hash,
		Jobs:          jobs,
		BatchSize:     2000,
		Emit:          func(ctx context.Context, batch []Entry) error { return st.StageBatch(ctx, batch) },
		Progress:      progress,
		ProgressEvery: 500 * time.Millisecond,
		Log: func(format string, a ...any) {
			if !quiet {
				fmt.Fprintf(os.Stderr, "\r  warning: "+format+"\n", a...)
			}
		},
	})
	if tty && !quiet {
		fmt.Fprint(os.Stderr, "\r\033[K")
	}
	if err != nil {
		return res, nil, err
	}
	diff, err := st.FinishScan(ctx, disk, root, dryRun, 200)
	if err != nil {
		return res, nil, err
	}
	return res, diff, nil
}

func cmdDiff(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("diff", flag.ExitOnError)
	dbPath := fs.String("db", defaultCatalogPath(), "catalog database")
	asJSON := fs.Bool("json", false, "print a machine readable diff")
	samples := fs.Int("samples", 20, "how many paths to print per group")
	quiet := fs.Bool("quiet", false, "no progress output")
	fs.Usage = func() {
		fmt.Fprint(os.Stderr, "usage: diskcat diff <disk> <mounted path>\n\nReports what is new, gone or changed since the last scan. Writes nothing.\n\n")
		fs.PrintDefaults()
	}
	rest := parseArgs(fs, args)
	if len(rest) != 2 {
		return errors.New("diff takes a disk and a mounted path, for example: diskcat diff 3 /mnt/wd4tb")
	}
	st, err := openStore(*dbPath)
	if err != nil {
		return err
	}
	defer st.Close()
	disk, err := st.ResolveDisk(ctx, rest[0])
	if err != nil {
		return err
	}
	root, err := filepath.Abs(rest[1])
	if err != nil {
		return err
	}
	res, diff, err := runScan(ctx, st, disk, root, false, 0, *quiet, true)
	if err != nil {
		return err
	}
	if *asJSON {
		return printJSON(os.Stdout, map[string]any{
			"disk":  map[string]any{"id": disk.ID, "label": disk.Label},
			"path":  root,
			"seen":  res.Files,
			"added": diff.Added, "removed": diff.Removed, "changed": diff.Changed,
			"new": diff.New, "missing": diff.Missing, "modified": diff.Modified,
		})
	}
	fmt.Printf("%s (%s) vs %s\n", disk.Label, root, disk.Root)
	fmt.Printf("  walked %s files, %s\n", commas(res.Files), humanBytes(res.Bytes))
	if diff.Empty() {
		fmt.Println("  nothing changed since the last scan")
		return nil
	}
	fmt.Printf("  +%s new, -%s gone, ~%s changed\n", commas(diff.Added), commas(diff.Removed), commas(diff.Changed))
	printSamples("+", diff.New, *samples)
	printSamples("-", diff.Missing, *samples)
	printSamples("~", diff.Modified, *samples)
	fmt.Println("  (nothing written: run diskcat scan to apply)")
	return nil
}

// ---------------------------------------------------------------- find

func cmdFind(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("find", flag.ExitOnError)
	dbPath := fs.String("db", defaultCatalogPath(), "catalog database")
	diskRef := fs.String("disk", "", "only this disk (id or label)")
	limit := fs.Int("limit", 200, "how many results to print")
	offset := fs.Int("offset", 0, "skip this many results")
	sortBy := fs.String("sort", "path", "path, name, size or mtime")
	filesOnly := fs.Bool("files", false, "files only")
	dirsOnly := fs.Bool("dirs", false, "folders only")
	minSize := fs.String("min-size", "", "smallest size, for example 500M")
	maxSize := fs.String("max-size", "", "largest size, for example 4G")
	asJSON := fs.Bool("json", false, "print JSON")
	countOnly := fs.Bool("count", false, "print only the number of matches")
	fs.Usage = func() {
		fmt.Fprint(os.Stderr, `usage: diskcat find <pattern> [--disk 3] [--limit 200]

  diskcat find '*.mkv'
  diskcat find '"season 3"' --disk 3
  diskcat find *.iso --min-size 4G --sort size

`)
		fs.PrintDefaults()
	}
	rest := parseArgs(fs, args)
	if len(rest) < 1 {
		return errors.New(`find needs a pattern, for example: diskcat find '*.mkv'`)
	}
	pattern := strings.Join(rest, " ")
	minBytes, err := parseSize(*minSize)
	if err != nil {
		return err
	}
	maxBytes, err := parseSize(*maxSize)
	if err != nil {
		return err
	}

	st, err := openStore(*dbPath)
	if err != nil {
		return err
	}
	defer st.Close()

	opt := SearchOptions{
		Pattern: pattern, FilesOnly: *filesOnly, DirsOnly: *dirsOnly,
		MinSize: minBytes, MaxSize: maxBytes, Sort: *sortBy, Limit: *limit, Offset: *offset,
	}
	if *diskRef != "" {
		disk, err := st.ResolveDisk(ctx, *diskRef)
		if err != nil {
			return err
		}
		opt.DiskID = disk.ID
	}
	rows, total, err := st.Search(ctx, opt)
	if err != nil {
		return err
	}
	if *countOnly {
		fmt.Println(commas(total))
		return nil
	}
	if *asJSON {
		return printJSON(os.Stdout, map[string]any{
			"pattern": pattern, "total": total, "shown": len(rows), "results": rows,
		})
	}
	if len(rows) == 0 {
		fmt.Printf("no matches for %q\n", pattern)
		return nil
	}
	tw := newTabWriter(os.Stdout)
	fmt.Fprintln(tw, "DISK\tSIZE\tMODIFIED\tPATH")
	for _, r := range rows {
		size := humanBytes(r.Size)
		if r.IsDir {
			size = "-"
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\n", r.DiskLabel, size, humanTime(r.MTime), r.Path)
	}
	if err := tw.Flush(); err != nil {
		return err
	}
	if total > int64(len(rows)) {
		fmt.Printf("\n%s matches, showing %s\n", commas(total), commas(int64(len(rows))))
	} else {
		fmt.Printf("\n%s match(es)\n", commas(total))
	}
	return nil
}

// ---------------------------------------------------------------- ls

func cmdLs(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("ls", flag.ExitOnError)
	dbPath := fs.String("db", defaultCatalogPath(), "catalog database")
	limit := fs.Int("limit", 500, "how many entries to print")
	asJSON := fs.Bool("json", false, "print JSON")
	fs.Usage = func() {
		fmt.Fprint(os.Stderr, "usage: diskcat ls <disk>:/<path>\n\nexample: diskcat ls 3:/Movies\n\n")
		fs.PrintDefaults()
	}
	rest := parseArgs(fs, args)
	if len(rest) != 1 {
		return errors.New("ls needs a <disk>:/<path> reference, for example: diskcat ls 3:/Movies")
	}
	ref, err := parsePathRef(rest[0])
	if err != nil {
		return err
	}
	st, err := openStore(*dbPath)
	if err != nil {
		return err
	}
	defer st.Close()
	disk, err := st.ResolveDisk(ctx, ref.Disk)
	if err != nil {
		return err
	}
	abs := joinRoot(disk.Root, ref.Path)
	if _, err := st.Stat(ctx, disk.ID, abs); err != nil && ref.Path != "/" {
		return fmt.Errorf("%s is not in the catalog for %q (check `diskcat find` or `diskcat ls %d:/`)", ref.Path, disk.Label, disk.ID)
	}
	rows, total, err := st.Children(ctx, disk.ID, abs, *limit)
	if err != nil {
		return err
	}
	stats, err := st.SubtreeStats(ctx, disk.ID, abs)
	if err != nil {
		return err
	}
	if *asJSON {
		return printJSON(os.Stdout, map[string]any{
			"disk": map[string]any{"id": disk.ID, "label": disk.Label},
			"path": ref.Path, "total": total, "entries": rows,
			"files": stats.Files, "bytes": stats.Bytes,
		})
	}
	fmt.Printf("%d:%s  %s  %s entries, %s files, %s\n\n",
		disk.ID, ref.Path, disk.Label, commas(total), commas(stats.Files), humanBytes(stats.Bytes))
	if total == 0 {
		fmt.Println("  (empty)")
		return nil
	}
	tw := newTabWriter(os.Stdout)
	fmt.Fprintln(tw, "KIND\tMODIFIED\tSIZE\tNAME")
	for _, r := range rows {
		kind, size := "file", humanBytes(r.Size)
		name := r.Name
		if r.IsDir {
			kind, size, name = "dir", "-", r.Name+"/"
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\n", kind, humanTime(r.MTime), size, name)
	}
	if err := tw.Flush(); err != nil {
		return err
	}
	if total > int64(len(rows)) {
		fmt.Printf("\nshowing %s of %s entries (raise --limit)\n", commas(int64(len(rows))), commas(total))
	}
	return nil
}

// ---------------------------------------------------------------- disks

func cmdDisks(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("disks", flag.ExitOnError)
	dbPath := fs.String("db", defaultCatalogPath(), "catalog database")
	asJSON := fs.Bool("json", false, "print JSON")
	parseArgs(fs, args)
	st, err := openStore(*dbPath)
	if err != nil {
		return err
	}
	defer st.Close()
	disks, err := st.Disks(ctx)
	if err != nil {
		return err
	}
	if *asJSON {
		return printJSON(os.Stdout, map[string]any{"disks": disks, "count": len(disks)})
	}
	if len(disks) == 0 {
		fmt.Println("no disks catalogued yet: diskcat scan /path/to/drive --label \"My drive\"")
		return nil
	}
	tw := newTabWriter(os.Stdout)
	fmt.Fprintln(tw, "ID\tLABEL\tFILES\tSIZE\tLAST SCAN\tROOT")
	var files, bytes int64
	for _, d := range disks {
		last := "-"
		if !d.LastScanAt.IsZero() {
			last = d.LastScanAt.Format("2006-01-02 15:04")
		}
		fmt.Fprintf(tw, "%d\t%s\t%s\t%s\t%s\t%s\n", d.ID, d.Label, commas(d.FileCount), humanBytes(d.TotalBytes), last, d.Root)
		files += d.FileCount
		bytes += d.TotalBytes
	}
	if err := tw.Flush(); err != nil {
		return err
	}
	fmt.Printf("\n%s disks, %s files, %s\n", commas(int64(len(disks))), commas(files), humanBytes(bytes))
	return nil
}

// ---------------------------------------------------------------- du

func cmdDu(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("du", flag.ExitOnError)
	dbPath := fs.String("db", defaultCatalogPath(), "catalog database")
	depth := fs.Int("depth", 1, "how many levels to break down")
	asJSON := fs.Bool("json", false, "print JSON")
	fs.Usage = func() {
		fmt.Fprint(os.Stderr, "usage: diskcat du <disk>:/<path> [--depth 2]\n\nexample: diskcat du 3:/Movies\n\n")
		fs.PrintDefaults()
	}
	rest := parseArgs(fs, args)
	if len(rest) != 1 {
		return errors.New("du needs a <disk>:/<path> reference, for example: diskcat du 3:/Movies")
	}
	ref, err := parsePathRef(rest[0])
	if err != nil {
		return err
	}
	st, err := openStore(*dbPath)
	if err != nil {
		return err
	}
	defer st.Close()
	disk, err := st.ResolveDisk(ctx, ref.Disk)
	if err != nil {
		return err
	}
	abs := joinRoot(disk.Root, ref.Path)
	usage, err := st.Usage(ctx, disk.ID, abs, *depth)
	if err != nil {
		return err
	}
	if *asJSON {
		return printJSON(os.Stdout, map[string]any{
			"disk":  map[string]any{"id": disk.ID, "label": disk.Label},
			"usage": usage,
		})
	}
	fmt.Printf("%d:%s  %s  %s files\n", disk.ID, ref.Path, humanBytes(usage.Bytes), commas(usage.Files))
	if len(usage.Children) == 0 {
		return nil
	}
	tw := newTabWriter(os.Stdout)
	for _, c := range usage.Children {
		fmt.Fprintf(tw, "  %s\t%s files\t%d:%s\n", humanBytes(c.Bytes), commas(c.Files), disk.ID, strings.TrimPrefix(c.Path, disk.Root))
	}
	return tw.Flush()
}

// ---------------------------------------------------------------- dupes

func cmdDupes(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("dupes", flag.ExitOnError)
	dbPath := fs.String("db", defaultCatalogPath(), "catalog database")
	diskRef := fs.String("disk", "", "only this disk")
	limit := fs.Int("limit", 50, "how many duplicate groups to print")
	asJSON := fs.Bool("json", false, "print JSON")
	fs.Usage = func() {
		fmt.Fprint(os.Stderr, "usage: diskcat dupes [--disk 3]\n\nNeeds a scan with --hash.\n\n")
		fs.PrintDefaults()
	}
	parseArgs(fs, args)
	st, err := openStore(*dbPath)
	if err != nil {
		return err
	}
	defer st.Close()
	var diskID int64
	if *diskRef != "" {
		disk, err := st.ResolveDisk(ctx, *diskRef)
		if err != nil {
			return err
		}
		diskID = disk.ID
	}
	groups, err := st.Duplicates(ctx, diskID, *limit)
	if err != nil {
		return err
	}
	if *asJSON {
		return printJSON(os.Stdout, map[string]any{"groups": groups, "count": len(groups)})
	}
	if len(groups) == 0 {
		fmt.Println("no duplicates found (files are only compared when the scan used --hash)")
		return nil
	}
	var wasted int64
	for _, g := range groups {
		wasted += g.Size * (g.Count - 1)
		short := g.Hash
		if len(short) > 12 {
			short = short[:12]
		}
		fmt.Printf("%s  %s  x%d\n", humanBytes(g.Size), short, g.Count)
		for _, p := range g.Paths {
			fmt.Printf("    %s\n", p)
		}
	}
	fmt.Printf("\n%s %s, %s recoverable if you keep one copy of each\n", commas(int64(len(groups))), plural(int64(len(groups)), "group", "groups"), humanBytes(wasted))
	return nil
}

// ---------------------------------------------------------------- export / import

func cmdExport(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("export", flag.ExitOnError)
	dbPath := fs.String("db", defaultCatalogPath(), "catalog database")
	format := fs.String("format", "json", "json or csv")
	out := fs.String("out", "", "write to this file instead of stdout")
	fs.Usage = func() {
		fmt.Fprint(os.Stderr, "usage: diskcat export <disk> [--format json|csv] [--out file]\n\n")
		fs.PrintDefaults()
	}
	rest := parseArgs(fs, args)
	if len(rest) != 1 {
		return errors.New("export needs a disk, for example: diskcat export 3 --out wd3.json")
	}
	st, err := openStore(*dbPath)
	if err != nil {
		return err
	}
	defer st.Close()
	disk, err := st.ResolveDisk(ctx, rest[0])
	if err != nil {
		return err
	}
	var w io.Writer = os.Stdout
	var f *os.File
	if *out != "" {
		f, err = os.Create(*out)
		if err != nil {
			return err
		}
		defer f.Close()
		w = f
	}
	switch strings.ToLower(*format) {
	case "json":
		err = st.ExportJSON(ctx, disk, w)
	case "csv":
		err = st.ExportCSV(ctx, disk, w)
	default:
		return fmt.Errorf("unknown format %q (use json or csv)", *format)
	}
	if err != nil {
		return err
	}
	if f != nil {
		fi, _ := f.Stat()
		fmt.Fprintf(os.Stderr, "wrote %s files of %q to %s (%s)\n", commas(disk.FileCount), disk.Label, *out, humanBytes(fi.Size()))
	}
	return nil
}

func cmdImport(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("import", flag.ExitOnError)
	dbPath := fs.String("db", defaultCatalogPath(), "catalog database")
	format := fs.String("format", "auto", "json, csv or auto")
	label := fs.String("label", "", "label for the imported disk (required for CSV)")
	root := fs.String("root", "", "where this disk is mounted here (optional)")
	fs.Usage = func() {
		fmt.Fprint(os.Stderr, "usage: diskcat import <file> [--label \"NAS\"] [--format auto]\n\n")
		fs.PrintDefaults()
	}
	rest := parseArgs(fs, args)
	if len(rest) != 1 {
		return errors.New("import needs a file, for example: diskcat import wd3.json")
	}
	path := rest[0]
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	if *format == "auto" {
		switch strings.ToLower(filepath.Ext(path)) {
		case ".csv":
			*format = "csv"
		case ".json":
			*format = "json"
		}
	}
	st, err := openStore(*dbPath)
	if err != nil {
		return err
	}
	defer st.Close()
	res, err := st.Import(ctx, f, *format, *label, *root)
	if err != nil {
		return err
	}
	fmt.Printf("imported %s files of %q: +%s new, ~%s changed, -%s gone\n",
		commas(res.Read), res.Disk.Label, commas(res.Diff.Added), commas(res.Diff.Changed), commas(res.Diff.Removed))
	fmt.Printf("  catalog now holds %s files, %s for %q (disk %d)\n",
		commas(res.Disk.FileCount), humanBytes(res.Disk.TotalBytes), res.Disk.Label, res.Disk.ID)
	return nil
}

// ---------------------------------------------------------------- forget

func cmdForget(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("forget", flag.ExitOnError)
	dbPath := fs.String("db", defaultCatalogPath(), "catalog database")
	fs.Usage = func() {
		fmt.Fprint(os.Stderr, "usage: diskcat forget <disk>\n\nDrops a disk and its file rows from the catalog. The drive itself is not touched.\n\n")
		fs.PrintDefaults()
	}
	rest := parseArgs(fs, args)
	if len(rest) != 1 {
		return errors.New("forget needs a disk, for example: diskcat forget 3")
	}
	st, err := openStore(*dbPath)
	if err != nil {
		return err
	}
	defer st.Close()
	disk, err := st.ResolveDisk(ctx, rest[0])
	if err != nil {
		return err
	}
	n, err := st.Forget(ctx, disk.ID)
	if err != nil {
		return err
	}
	fmt.Printf("forgot %q: removed %s file rows (the drive itself was not touched)\n", disk.Label, commas(n))
	return nil
}

// ---------------------------------------------------------------- serve

func cmdServe(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("serve", flag.ExitOnError)
	dbPath := fs.String("db", defaultCatalogPath(), "catalog database")
	addr := fs.String("addr", "127.0.0.1:8080", "listen address")
	fs.Usage = func() {
		fmt.Fprint(os.Stderr, "usage: diskcat serve [--addr 0.0.0.0:8080]\n\n")
		fs.PrintDefaults()
	}
	parseArgs(fs, args)
	st, err := openStore(*dbPath)
	if err != nil {
		return err
	}
	defer st.Close()
	srv := &http.Server{
		Addr:              *addr,
		Handler:           webHandler(st),
		ReadHeaderTimeout: 10 * time.Second,
	}
	go func() {
		<-ctx.Done()
		shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		srv.Shutdown(shutdown)
	}()
	fmt.Printf("diskcat %s on http://%s  (catalog %s, Ctrl-C to stop)\n", version, *addr, st.Path)
	if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

// ---------------------------------------------------------------- output

func printJSON(w io.Writer, v any) error {
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}

func round2(f float64) float64 { return float64(int64(f*100+0.5)) / 100 }
func round0(f float64) float64 { return float64(int64(f + 0.5)) }
