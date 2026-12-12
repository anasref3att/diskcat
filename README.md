<div align="center">
  <img src="assets/logo.svg" width="88" height="88" alt="diskcat logo">
</div>

<h1 align="center">diskcat</h1>

<p align="center"><b>An offline catalog of your drives and discs.</b><br>
Scan a drive once, then find a file on it months later without plugging it in.</p>

<p align="center">
  <a href="https://github.com/anasref3att/diskcat/actions/workflows/ci.yml"><img src="https://github.com/anasref3att/diskcat/actions/workflows/ci.yml/badge.svg" alt="ci"></a>
  <a href="https://github.com/anasref3att/diskcat/releases"><img src="https://img.shields.io/github/v/release/anasref3att/diskcat?color=4ec9a8" alt="release"></a>
  <a href="https://github.com/anasref3att/diskcat/blob/main/LICENSE"><img src="https://img.shields.io/github/license/anasref3att/diskcat" alt="license"></a>
  <img src="https://img.shields.io/badge/platform-linux%20%7C%20macOS%20%7C%20windows-4ec9a8" alt="platforms">
</p>

![diskcat web UI showing a search for *.mkv across two catalogued disks](screenshot.png)

One Go binary, one SQLite file. No daemon, no background service, no account.

[Install](#install) • [Quick start](#quick-start) • [Commands](#commands) • [How it works](#how-it-works) • [Measured speed](#measured-speed) • [What it does not do](#what-it-does-not-do) • [License](#license)

## Why

Anyone with a shelf of external drives knows the routine: the file exists, you just do not know which drive it is on. When r/DataHoarder gets asked how people keep track of offline drives, the answers are always the same three things: a paid Windows or macOS program, a spreadsheet maintained by hand, or a `dir /s > files.txt` batch file. There is still nothing free that runs from a terminal on Linux and a NAS and keeps a real index you can query later.

- https://www.reddit.com/r/DataHoarder/comments/1vhgdhs/
- https://www.reddit.com/r/DataHoarder/comments/1rr4tfc/

diskcat is that missing tool, small enough to read in an evening.

## Install

### Prebuilt binaries

Every release carries binaries for Linux, macOS and Windows, built by [the release workflow](.github/workflows/release.yml) with `CGO_ENABLED=0`, plus a `SHA256SUMS` file. No Go toolchain needed.

| platform | download | one line |
| --- | --- | --- |
| Linux x86-64 | [diskcat_linux_amd64.tar.gz](https://github.com/anasref3att/diskcat/releases/latest/download/diskcat_linux_amd64.tar.gz) | `curl -sSL https://github.com/anasref3att/diskcat/releases/latest/download/diskcat_linux_amd64.tar.gz \| tar xz` |
| Linux arm64 | [diskcat_linux_arm64.tar.gz](https://github.com/anasref3att/diskcat/releases/latest/download/diskcat_linux_arm64.tar.gz) | `curl -sSL https://github.com/anasref3att/diskcat/releases/latest/download/diskcat_linux_arm64.tar.gz \| tar xz` |
| macOS Apple Silicon | [diskcat_darwin_arm64.tar.gz](https://github.com/anasref3att/diskcat/releases/latest/download/diskcat_darwin_arm64.tar.gz) | `curl -sSL https://github.com/anasref3att/diskcat/releases/latest/download/diskcat_darwin_arm64.tar.gz \| tar xz` |
| macOS Intel | [diskcat_darwin_amd64.tar.gz](https://github.com/anasref3att/diskcat/releases/latest/download/diskcat_darwin_amd64.tar.gz) | `curl -sSL https://github.com/anasref3att/diskcat/releases/latest/download/diskcat_darwin_amd64.tar.gz \| tar xz` |
| Windows x86-64 | [diskcat_windows_amd64.zip](https://github.com/anasref3att/diskcat/releases/latest/download/diskcat_windows_amd64.zip) | `unzip diskcat_windows_amd64.zip` |

Each archive holds the binary, this README and the LICENSE. To check what you downloaded:

```
curl -sSLO https://github.com/anasref3att/diskcat/releases/latest/download/SHA256SUMS
sha256sum -c SHA256SUMS          # shasum -a 256 -c SHA256SUMS on macOS
```

### go install

Go 1.21 or newer, no cgo:

```
go install github.com/anasref3att/diskcat@latest
```

### From source

```
git clone https://github.com/anasref3att/diskcat
cd diskcat
make build        # go build -trimpath -o diskcat .
```

### Docker, for the NAS case

```
docker build -t diskcat .
docker run --rm -v /mnt/wd4tb:/drives/wd4tb:ro -v diskcat-data:/data \
  diskcat scan /drives/wd4tb --label "WD 4TB #3"
docker run -d -p 8080:8080 -v diskcat-data:/data diskcat serve --addr 0.0.0.0:8080
```

## Quick start

```
diskcat scan /Volumes/WD4TB --label "WD 4TB #3"   # walk a mounted drive into the catalog
diskcat find '*.mkv'                              # search it with the drive unplugged
diskcat serve                                     # or search it in a browser
```

The catalog lives in `$DISKCAT_DB`, or `~/.config/diskcat/catalog.db`, or wherever `--db` points.

## Commands

| command | what it does |
| --- | --- |
| `scan <path> --label "..."` | Walk a mounted drive and record every path, name, size and mtime. `--hash` also stores a SHA-256, `--jobs` sets the reader count. |
| `find <pattern>` | Search the catalog: substrings, globs and quoted phrases. Filters for disk, file/dir, size range, sort order, `--limit`, `--offset`, `--count`, `--json`. |
| `ls <disk>:/<path>` | List one folder, with sizes and mtimes. |
| `du <disk>:/<path> --depth N` | Size of a folder and its biggest children. |
| `disks` | Every catalogued disk with file counts, sizes and last scan time. |
| `diff <disk> <mounted path>` | What is new, gone or changed since the last scan. Writes nothing. |
| `dupes` | Identical files by hash, across disks. Needs a scan with `--hash`. |
| `export <disk> --format json\|csv` | Stream a disk's rows to a file. |
| `import <file> [--label "NAS"]` | Load a catalog from another machine. |
| `forget <disk>` | Drop a disk and its rows from the catalog. The drive is not touched. |
| `serve [--addr]` | Read-only web UI on http://127.0.0.1:8080. |
| `version` | Print the version stamped at build time. |

Patterns: `holiday` is a substring, `*.mkv` is a glob, `"season 3"` is a phrase, and every term has to match. Every command takes `--db` to point at another catalog.

## Examples

Real output, from a generated media tree at `/tmp/demo-drive` (437 GB of sparse files) and a scan of `/usr` on a one-vCPU container.

```
$ diskcat scan /tmp/demo-drive --label "WD 4TB #3"
scanning /tmp/demo-drive as "WD 4TB #3"
WD 4TB #3  444 files, 437 GB in 10ms (94,504 entries/s)
  first scan: catalogued 549 files, 437 GB

$ diskcat scan /usr --label "System root"
scanning /usr as "System root"
System root  132,886 files, 6.6 GB in 1.6s (94,024 entries/s)
  skipped 12,877 links or special files, 0 unreadable
  first scan: catalogued 150,260 files, 6.6 GB

$ diskcat disks
ID  LABEL        FILES    SIZE    LAST SCAN         ROOT
1   WD 4TB #3    549      437 GB  2026-12-12 13:51  /tmp/demo-drive
2   System root  150,260  6.6 GB  2026-12-12 13:51  /usr

2 disks, 150,809 files, 443 GB
```

`find` narrows with the index and lets a glob make the final call, so `*.mkv` does not scan the catalog:

```
$ diskcat find '*.mkv' --limit 4
DISK       SIZE     MODIFIED          PATH
WD 4TB #3  2.8 GB   2025-09-25 14:28  /tmp/demo-drive/Movies/Aftersun (2022)/Aftersun.2022.1080p.WEB-DL.mkv
WD 4TB #3  700 MB   2025-03-02 19:04  /tmp/demo-drive/Movies/Aftersun (2022)/extras/interview.mkv
WD 4TB #3  7.3 GB   2022-03-08 22:06  /tmp/demo-drive/Movies/Anatomy of a Fall (2023)/Anatomy.of.a.Fall.2023.1080p.WEB-DL.mkv
WD 4TB #3  12.3 GB  2023-09-16 20:39  /tmp/demo-drive/Movies/Arrival (2016)/Arrival.2016.2160p.WEB-DL.mkv

177 matches, showing 4
```

```
$ diskcat find '*.iso' --sort size --limit 4
DISK       SIZE    MODIFIED          PATH
WD 4TB #3  5.4 GB  2023-05-25 06:15  /tmp/demo-drive/ISOs/win11.iso
WD 4TB #3  3.8 GB  2023-02-18 20:58  /tmp/demo-drive/ISOs/debian-12.iso
WD 4TB #3  3.1 GB  2023-05-24 17:01  /tmp/demo-drive/ISOs/ubuntu-24.04.iso
WD 4TB #3  2.2 GB  2024-06-22 15:50  /tmp/demo-drive/ISOs/fedora-40.iso

12 matches, showing 4
```

```
$ diskcat ls 1:/Music/Bonobo/Migration --limit 4
1:/Music/Bonobo/Migration  WD 4TB #3  12 entries, 12 files, 655 MB

KIND  MODIFIED          SIZE     NAME
file  2022-05-21 04:49  69.0 MB  01 - Migration track.flac
file  2022-08-01 18:30  32.0 MB  02 - Migration track.flac
file  2022-06-04 06:11  73.7 MB  03 - Migration track.flac
file  2023-10-08 19:45  44.1 MB  04 - Migration track.flac

showing 4 of 12 entries (raise --limit)
```

```
$ diskcat du 1:/Music --depth 1
1:/Music  4.8 GB  96 files
  655 MB  12 files  1:/Music/Bonobo
  653 MB  12 files  1:/Music/Radiohead
  601 MB  12 files  1:/Music/Four Tet
  595 MB  12 files  1:/Music/Burial
  572 MB  12 files  1:/Music/Aphex Twin
```

`diff` is for the drive you just plugged back in. It walks the mount, reports what changed, and writes nothing:

```
$ diskcat diff 1 /tmp/demo-drive
WD 4TB #3 (/tmp/demo-drive) vs /tmp/demo-drive
  walked 443 files, 437 GB
  +0 new, -1 gone, ~2 changed
    - /tmp/demo-drive/ISOs/memtest.iso
    ~ /tmp/demo-drive/ISOs
    ~ /tmp/demo-drive/Movies/Aftersun (2022)/extra.nfo
  (nothing written: run diskcat scan to apply)
```

`dupes` needs hashes, so scan with `--hash`:

```
$ diskcat scan /tmp/dupe-drive --label "Dupe test" --hash
Dupe test  3 files, 4.9 MB in 0s (1,907 entries/s)
  first scan: catalogued 6 files, 4.9 MB

$ diskcat dupes
2.0 MB  bcf7a9bd8427  x2
    /tmp/dupe-drive/Movies/A/film.mkv
    /tmp/dupe-drive/Movies/B/film copy.mkv

1 group, 2.0 MB recoverable if you keep one copy of each
```

`export` and `import` let a NAS hold one catalog for every machine. The export streams, so a million row disk does not have to fit in memory, and JSON and CSV both round trip. Importing into a label that already exists merges into it as a rescan would.

## How it works

The catalog is two tables and one index:

- `disks`: label, last mount point, file count, total bytes.
- `files`: disk id, full path, parent path, name, size, mtime, is_dir, optional hash. Unique on `(disk_id, path)`, indexed on `(disk_id, parent)`.
- `files_fts`: an FTS5 index over the path column with the trigram tokenizer, kept as external content over `files` so the text is not stored twice.

A scan writes into a staging table in 2,000 row transactions. At the end, SQL set operations compare the staged set with the catalog to produce the diff, the staged rows are upserted in one statement, vanished paths are deleted, and the FTS index is rebuilt in one bulk pass. A rescan that finds no changes skips all of that and only records the scan time.

Search parses the pattern into terms: a term with three or more characters becomes a trigram lookup in the index, a shorter one becomes a `LIKE`, and anything with `*`, `?` or `[` also becomes a `GLOB` filter that decides the result.

## Measured speed

One vCPU container, overlay filesystem, page cache warm, default `--jobs 8`, Go 1.26. Each row is a command you can re-run yourself; the 300,000 file tree is 3,000 directories of 100 files.

| what | rows in catalog | measured |
| --- | --- | --- |
| `scan` 300,000 files | 309,000 | 3.13 s walk, 8.67 s including the index build, 98,573 entries/s |
| rescan the same tree, nothing changed | 309,000 | 2.78 s walk, 4.74 s total, 111,272 entries/s |
| `find '*.dat' --count` (300,000 matches) | 309,000 | 0.21 s |
| `find 'file4*' --count` (60,000 matches) | 309,000 | 0.07 s |
| `du 1:/proj000 --depth 1` | 100 files | 0.33 s |
| `ls 1:/proj000/sub00` | 50 entries | 0.33 s |
| `scan` a real `/usr` tree | 150,260 | 1.6 s, 94,024 entries/s |

The catalog for the 309,000 row tree is 133 MB on disk, index included. A cold page cache on a USB spinning disk will be slower; the walk is metadata bound and parallel, so `--jobs` is the knob that matters there.

## What it does not do

- No content search. It matches names and paths, not what is inside a file.
- No live watching. A rescan walks the tree again.
- Symlinks are skipped, never followed.
- One scan at a time. Reads keep working during a scan, another scan waits.
- No authentication on the web UI, and no write actions in it.
- Paths are stored as walked, with forward slashes. A catalog exported on Linux shows Linux paths on the NAS.
- No previews or thumbnails.
- Duplicate detection only sees files that were hashed at scan time (`--hash`), and hashes are only refreshed when a file changes size or mtime.
- Linux is the tested platform. macOS and Windows binaries are built on every release and the code has no OS specific calls, but the test suite runs on Linux only.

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
assets/logo.svg      the mark
docs/                the landing page served from GitHub Pages
```

## License

MIT. See [LICENSE](LICENSE).
