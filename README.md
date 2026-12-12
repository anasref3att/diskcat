# diskcat

An offline catalog of your drives and discs. Scan a drive once, then find a file on it months later without plugging it in.

![diskcat web UI showing a search for *.mkv across two catalogued disks](screenshot.png)

One Go binary, one SQLite file. No server, no daemon, no background service.

## The problem

Anyone with a shelf of external drives knows the routine: the file exists, you just do not know which drive it is on. When r/DataHoarder gets asked how people keep track of offline drives, the answers are always the same three things: a paid Windows or macOS program, a spreadsheet maintained by hand, or a `dir /s > files.txt` batch file. There is still nothing free that runs from a terminal on Linux and a NAS and keeps a real index you can query later.

- https://www.reddit.com/r/DataHoarder/comments/1vhgdhs/
- https://www.reddit.com/r/DataHoarder/comments/1rr4tfc/

diskcat is that missing tool, small enough to read in an evening.

## Install

Go 1.21 or newer, no cgo:

```
go install github.com/anasref3att/diskcat@latest
```

Or from a clone:

```
git clone https://github.com/anasref3att/diskcat
cd diskcat
make build        # go build -trimpath -o diskcat .
```

Docker, for the NAS case:

```
docker build -t diskcat .
docker run --rm -v /mnt/wd4tb:/drives/wd4tb:ro -v diskcat-data:/data \
  diskcat scan /drives/wd4tb --label "WD 4TB #3"
docker run -d -p 8080:8080 -v diskcat-data:/data diskcat serve --addr 0.0.0.0:8080
```

## Quick start

```
diskcat scan /Volumes/WD4TB --label "WD 4TB #3"
diskcat find '*.mkv'
diskcat ls 1:/Movies
diskcat serve
```

The catalog lives in `$DISKCAT_DB`, or `~/.config/diskcat/catalog.db`, or wherever `--db` points.

## Commands

### scan

Walks a mounted drive and records every path, name, size and mtime. This is real output from the test catalog used for this README: a generated media tree plus a scan of `/usr`.

```
$ diskcat scan /tmp/demo-drive --label "WD 4TB #3"
scanning /tmp/demo-drive as "WD 4TB #3"
WD 4TB #3  2,365 files, 398 GB in 30ms (98,742 entries/s)
  first scan: catalogued 2,492 files, 398 GB

$ diskcat scan /usr --label "System root"
scanning /usr as "System root"
System root  132,886 files, 6.6 GB in 1.83s (82,165 entries/s)
  skipped 12,877 links or special files, 0 unreadable
  first scan: catalogued 150,260 files, 6.6 GB
```

Eight directory readers work in parallel by default (`--jobs` changes that), inserts go in batches of 2,000 rows, and symlinks are skipped instead of followed, so a link loop cannot trap the walk. `--hash` also stores a SHA-256 per file; that is what `dupes` needs.

### disks

```
$ diskcat disks
ID  LABEL        FILES    SIZE    LAST SCAN         ROOT
1   WD 4TB #3    2,492    398 GB  2026-12-12 13:32  /tmp/demo-drive
2   System root  150,260  6.6 GB  2026-12-12 13:32  /usr

2 disks, 152,752 files, 404 GB
```

### find

Substrings, globs and quoted phrases, and every term has to match.

```
$ diskcat find '*.mkv' --limit 4
DISK       SIZE     MODIFIED          PATH
WD 4TB #3  2.8 GB   2026-09-27 14:30  /tmp/demo-drive/Movies/Aftersun (2022)/Aftersun.2022.1080p.WEB-DL.mkv
WD 4TB #3  12.3 GB  2024-01-08 13:30  /tmp/demo-drive/Movies/Arrival (2016)/Arrival.2016.2160p.WEB-DL.HDR.mkv
WD 4TB #3  8.1 GB   2024-06-26 14:30  /tmp/demo-drive/Movies/Blade Runner 2049 (2017)/Blade.Runner.2049.2017.1080p.BluRay.mkv
WD 4TB #3  18.9 GB  2025-11-07 13:30  /tmp/demo-drive/Movies/Dune Part Two (2024)/Dune.Part.Two.2024.2160p.WEB-DL.mkv

127 matches, showing 4
```

```
$ diskcat find '*.iso' --sort size
DISK       SIZE    MODIFIED          PATH
WD 4TB #3  5.4 GB  2025-02-22 13:30  /tmp/demo-drive/ISOs/win11.iso
WD 4TB #3  3.1 GB  2025-12-08 13:30  /tmp/demo-drive/ISOs/ubuntu-24.04.iso
WD 4TB #3  1.6 GB  2025-11-16 13:30  /tmp/demo-drive/ISOs/truenas.iso
WD 4TB #3  900 MB  2026-03-16 13:30  /tmp/demo-drive/ISOs/arch.iso

4 match(es)
```

Other flags: `--disk 3` or `--disk "WD 4TB #3"`, `--files`, `--dirs`, `--min-size 500M`, `--max-size 4G`, `--sort path|name|size|mtime`, `--limit`, `--offset`, `--count`, `--json`.

### ls and du

```
$ diskcat ls 1:/Music/Bonobo/Migration --limit 4
1:/Music/Bonobo/Migration  WD 4TB #3  13 entries, 13 files, 520 MB

KIND  MODIFIED          SIZE     NAME
file  2025-02-27 13:30  37.0 MB  01 - Migration track.flac
file  2025-07-24 14:30  58.0 MB  02 - Migration track.flac
file  2025-12-30 13:30  23.0 MB  03 - Migration track.flac
file  2024-09-06 14:30  60.0 MB  04 - Migration track.flac

showing 4 of 13 entries (raise --limit)
```

```
$ diskcat du 1:/Music --depth 1
1:/Music  2.1 GB  57 files
  520 MB  13 files  1:/Music/Bonobo
  424 MB  11 files  1:/Music/Radiohead
  410 MB  12 files  1:/Music/Massive Attack
  399 MB  11 files  1:/Music/Khruangbin
  354 MB  10 files  1:/Music/Nils Frahm
```

### diff, for the drive you just plugged back in

`diff` walks the mount and reports what changed since the last scan, and writes nothing:

```
$ diskcat diff 1 /tmp/demo-drive
WD 4TB #3 (/tmp/demo-drive) vs /tmp/demo-drive
  walked 2,366 files, 398 GB
  +1 new, -0 gone, ~1 changed
    + /tmp/demo-drive/Movies/Aftersun (2022)/extra.nfo
    ~ /tmp/demo-drive/Movies/Aftersun (2022)
  (nothing written: run diskcat scan to apply)
```

`scan` prints the same diff after it applies it.

### dupes

```
$ diskcat scan /tmp/dupe-drive --label "Dupe test" --hash
Dupe test  3 files, 4.0 MB in 0s (2,295 entries/s)
  first scan: catalogued 6 files, 4.0 MB

$ diskcat dupes
2.0 MB  3c9ddba64fb5  x2
    /tmp/dupe-drive/Movies/A/film.mkv
    /tmp/dupe-drive/Movies/B/film copy.mkv

1 group, 2.0 MB recoverable if you keep one copy of each
```

### export and import, so a NAS can hold one catalog for everything

```
$ diskcat export 1 --format json --out wd3.json
wrote 2,492 files of "WD 4TB #3" to wd3.json (342 KB)

$ diskcat import wd3.json --label "NAS copy"
imported 2,492 files of "NAS copy": +2,492 new, ~0 changed, -0 gone
  catalog now holds 2,492 files, 396 GB for "NAS copy" (disk 1)
```

JSON and CSV both round trip. The export streams, so a million row disk does not have to fit in memory. Importing into a label that already exists merges into it as a rescan would; use `--label` to keep two machines' catalogs apart.

### serve

```
$ diskcat serve
diskcat 0.1.0 on http://127.0.0.1:8080  (catalog /home/you/.config/diskcat/catalog.db, Ctrl-C to stop)
```

One search box, results with the disk label, and a folder tree you can click through. The UI is read only and has no authentication, so bind it to localhost unless you mean to put it on the LAN.

## How it works

The catalog is two tables and one index:

- `disks`: label, last mount point, file count, total bytes.
- `files`: disk id, full path, parent path, name, size, mtime, is_dir, optional hash. Unique on `(disk_id, path)`, indexed on `(disk_id, parent)`.
- `files_fts`: an FTS5 index over the path column with the trigram tokenizer, kept as external content over `files` so the text is not stored twice.

A scan writes into a staging table in 2,000 row transactions. At the end, SQL set operations compare the staged set with the catalog to produce the diff, the staged rows are upserted in one statement, vanished paths are deleted, and the FTS index is rebuilt in one bulk pass. A rescan that finds no changes skips all of that and only records the scan time, which is why a routine rescan of 300,000 files costs about as much as the walk itself.

Search parses the pattern into terms: a term with three or more characters becomes a trigram lookup in the index, a shorter one becomes a `LIKE`, and anything with `*`, `?` or `[` also becomes a `GLOB` filter that decides the result. The index narrows, the glob decides, so `*.mkv` does not have to scan the catalog.

## Measured speed

One vCPU container, overlay filesystem, page cache warm, default `--jobs 8`. Numbers are from this project's own test runs, not estimates:

| what | rows in catalog | measured |
| --- | --- | --- |
| scan 300,000 files (305,100 rows with folders) | 305,100 | 2.83 s walk, 8.5 s including the index build, 108,000 entries/s |
| rescan the same tree, nothing changed | 305,100 | 2.71 s walk, 4.5 s total, 112,500 entries/s |
| `find '*.dat' --count` (300,000 matches) | 305,100 | 0.21 s |
| `find 'file4*'` (50,000 matches) | 305,100 | 0.06 s |
| `du 1:/proj000 --depth 1` | 3,000 files | 0.09 s |
| `ls 1:/proj000/sub00` | 60 entries | 0.09 s |
| scan a real `/usr` tree | 132,886 files | 1.83 s, 82,000 entries/s |

The catalog for the 305,100 row tree is 126 MB on disk, index included. A cold page cache on a USB spinning disk will be slower; the walk is metadata bound and parallel, so `--jobs` is the knob that matters there.

## Roadmap

- Incremental scans: watch a mount and only update what changed.
- Per-disk index rebuild instead of the global rebuild at the end of a scan.
- `diskcat open 3:/Movies/x.mkv` to print a path for scripts.
- Optional text extraction from documents, so content search works too.
- Windows and macOS in CI.

## What this does not do

- No content search. It matches names and paths, not what is inside a file.
- No live watching. A rescan walks the tree again.
- Symlinks are skipped, never followed.
- One scan at a time. Reads keep working during a scan, another scan waits.
- No authentication on the web UI, and no write actions in it.
- Paths are stored as walked, with forward slashes. A catalog exported on Linux shows Linux paths on the NAS.
- No previews or thumbnails.
- Duplicate detection only sees files that were hashed at scan time (`--hash`), and hashes are only refreshed when a file changes size or mtime.
- Built and tested on Linux only. The code has no OS specific calls, but Windows and macOS are untested.

## Development

```
make check     # gofmt -l, go vet, go test
go test ./...  # walker, pattern parsing, disk resolution, search, rescan diff
```

Layout: one package, one file per job.

```
main.go              the CLI: scan, find, ls, disks, du, diff, dupes, export, import, forget, serve
store.go             SQLite schema, disk rows, scan staging, the rescan diff
store_query.go       search, folder listing, du, duplicates
store_export.go      JSON and CSV export and import
scan.go              the parallel walker
query.go             pattern and <disk>:/<path> parsing, with no database access
web.go, index.html   the embedded UI and its JSON API
```

## License

MIT. See [LICENSE](LICENSE).
