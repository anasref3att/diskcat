// scan.go walks a mounted drive and streams catalog entries in batches.
//
// The walk is parallel: a pool of readers pulls directories from a shared
// queue, so deep trees on a NAS are not serialised behind one goroutine.
// Entries are batched before they reach the database, and symlinks are never
// followed, so a link loop cannot trap the walk.
package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"sync/atomic"
	"time"
)

// Options configures one walk.
type WalkOptions struct {
	Root string
	// Hash records a SHA-256 per file. Off by default: it reads every byte.
	Hash bool
	// Jobs is the number of parallel directory readers. 0 picks a default.
	Jobs int
	// BatchSize is how many entries are handed to Emit at a time.
	BatchSize int
	// Emit receives batches, from a single goroutine and in order.
	Emit func(ctx context.Context, batch []Entry) error
	// Progress is called at most every ProgressEvery with running totals.
	Progress      func(files, bytes, dirs int64)
	ProgressEvery time.Duration
	// Log receives warnings, such as a directory that cannot be read.
	Log func(format string, args ...any)
}

// Result summarises a completed walk.
type WalkResult struct {
	Root     string
	Files    int64
	Dirs     int64
	Bytes    int64
	Skipped  int64
	Errors   int64
	Duration time.Duration
}

// EntriesPerSecond is the measured walk rate, directories included.
func (r WalkResult) EntriesPerSecond() float64 {
	if r.Duration <= 0 {
		return 0
	}
	return float64(r.Files+r.Dirs) / r.Duration.Seconds()
}

// DefaultJobs is the reader count used when Options.Jobs is zero.
func defaultJobs() int {
	n := runtime.GOMAXPROCS(0) * 2
	if n > 8 {
		n = 8
	}
	if n < 2 {
		n = 2
	}
	return n
}

type job struct{ path string }

// dirQueue is an unbounded queue of pending directories. It closes itself when
// the last outstanding task finishes, which avoids the send-on-closed-channel
// race a plain channel has when workers discover new work.
type dirQueue struct {
	mu      sync.Mutex
	cond    *sync.Cond
	items   []job
	pending int
	closed  bool
}

func newDirQueue() *dirQueue {
	q := &dirQueue{}
	q.cond = sync.NewCond(&q.mu)
	return q
}

func (q *dirQueue) push(j job) {
	q.mu.Lock()
	q.items = append(q.items, j)
	q.pending++
	q.cond.Signal()
	q.mu.Unlock()
}

func (q *dirQueue) pop() (job, bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	for len(q.items) == 0 && !q.closed {
		q.cond.Wait()
	}
	if len(q.items) == 0 {
		return job{}, false
	}
	j := q.items[0]
	q.items = q.items[1:]
	return j, true
}

func (q *dirQueue) done() {
	q.mu.Lock()
	q.pending--
	if q.pending == 0 {
		q.closed = true
		q.cond.Broadcast()
	}
	q.mu.Unlock()
}

type counters struct {
	files   int64
	dirs    int64
	bytes   int64
	skipped int64
	errs    int64
}

// Walk walks opts.Root and streams every entry through Emit.
func walkTree(ctx context.Context, opt WalkOptions) (WalkResult, error) {
	res := WalkResult{Root: opt.Root}
	start := time.Now()

	root := filepath.Clean(opt.Root)
	if abs, err := filepath.Abs(root); err == nil {
		root = abs
	}
	info, err := os.Stat(root)
	if err != nil {
		return res, fmt.Errorf("cannot read %s: %w", opt.Root, err)
	}
	if !info.IsDir() {
		return res, fmt.Errorf("%s is not a directory", opt.Root)
	}
	res.Root = root

	jobs := opt.Jobs
	if jobs <= 0 {
		jobs = defaultJobs()
	}
	batchSize := opt.BatchSize
	if batchSize <= 0 {
		batchSize = 2000
	}
	progressEvery := opt.ProgressEvery
	if progressEvery <= 0 {
		progressEvery = time.Second
	}
	logf := opt.Log
	if logf == nil {
		logf = func(string, ...any) {}
	}

	var c counters
	entries := make(chan Entry, batchSize*2)

	var emitErr error
	var emitMu sync.Mutex
	collectorDone := make(chan struct{})
	go func() {
		defer close(collectorDone)
		batch := make([]Entry, 0, batchSize)
		flush := func() {
			if len(batch) == 0 || emitErr != nil {
				return
			}
			if err := opt.Emit(ctx, batch); err != nil {
				emitMu.Lock()
				emitErr = err
				emitMu.Unlock()
			}
			batch = batch[:0]
		}
		for e := range entries {
			batch = append(batch, e)
			if len(batch) >= batchSize {
				flush()
			}
		}
		flush()
	}()

	stopProgress := make(chan struct{})
	progressDone := make(chan struct{})
	go func() {
		defer close(progressDone)
		if opt.Progress == nil {
			return
		}
		t := time.NewTicker(progressEvery)
		defer t.Stop()
		for {
			select {
			case <-stopProgress:
				return
			case <-t.C:
				opt.Progress(atomic.LoadInt64(&c.files), atomic.LoadInt64(&c.bytes), atomic.LoadInt64(&c.dirs))
			}
		}
	}()

	queue := newDirQueue()
	var wg sync.WaitGroup
	for i := 0; i < jobs; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				j, ok := queue.pop()
				if !ok {
					return
				}
				readDir(ctx, j.path, opt, entries, queue, &c, logf)
				queue.done()
			}
		}()
	}
	queue.push(job{path: root})

	finished := make(chan struct{})
	go func() {
		wg.Wait()
		close(finished)
	}()

	<-finished
	close(entries)
	<-collectorDone
	close(stopProgress)
	<-progressDone

	if emitErr != nil {
		return res, emitErr
	}
	if err := ctx.Err(); err != nil {
		return res, err
	}
	res.Files = atomic.LoadInt64(&c.files)
	res.Dirs = atomic.LoadInt64(&c.dirs)
	res.Bytes = atomic.LoadInt64(&c.bytes)
	res.Skipped = atomic.LoadInt64(&c.skipped)
	res.Errors = atomic.LoadInt64(&c.errs)
	res.Duration = time.Since(start)
	return res, nil
}

func readDir(ctx context.Context, dir string, opt WalkOptions, out chan<- Entry, q *dirQueue, c *counters, logf func(string, ...any)) {
	if ctx.Err() != nil {
		return
	}
	des, err := os.ReadDir(dir)
	if err != nil {
		atomic.AddInt64(&c.errs, 1)
		logf("skipping %s: %v", dir, err)
		return
	}
	parent := filepath.ToSlash(dir)
	for _, de := range des {
		if ctx.Err() != nil {
			return
		}
		name := de.Name()
		full := filepath.Join(dir, name)
		slashFull := filepath.ToSlash(full)
		switch {
		case de.Type()&os.ModeSymlink != 0:
			// Never follow: a link loop would walk forever.
			atomic.AddInt64(&c.skipped, 1)
		case de.IsDir():
			atomic.AddInt64(&c.dirs, 1)
			e := Entry{Path: slashFull, Parent: parent, Name: name, IsDir: true}
			if info, err := de.Info(); err == nil {
				e.MTime = info.ModTime().Unix()
			}
			out <- e
			q.push(job{path: full})
		case de.Type().IsRegular():
			info, err := de.Info()
			if err != nil {
				atomic.AddInt64(&c.errs, 1)
				logf("skipping %s: %v", full, err)
				continue
			}
			e := Entry{
				Path:   slashFull,
				Parent: parent,
				Name:   name,
				Size:   info.Size(),
				MTime:  info.ModTime().Unix(),
			}
			if opt.Hash {
				sum, err := hashFile(full)
				if err != nil {
					atomic.AddInt64(&c.errs, 1)
					logf("cannot hash %s: %v", full, err)
				} else {
					e.Hash = sum
				}
			}
			atomic.AddInt64(&c.files, 1)
			atomic.AddInt64(&c.bytes, info.Size())
			out <- e
		default:
			// Sockets, devices and fifos are not files you look for on a disk.
			atomic.AddInt64(&c.skipped, 1)
		}
	}
}

func hashFile(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}
