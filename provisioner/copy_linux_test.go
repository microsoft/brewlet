//go:build linux

package provisioner

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

func TestRuntimeCopySynchronizesFilesWithBoundedConcurrency(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("requires root to preserve image ownership")
	}
	base := t.TempDir()
	source, destination := filepath.Join(base, "source"), filepath.Join(base, "destination")
	for _, directory := range []string{source, destination} {
		if err := os.Mkdir(directory, 0755); err != nil {
			t.Fatal(err)
		}
	}
	const count = copyParallelism * 3
	mtime := time.Unix(1000, 0)
	canChown := true
	for i := range count {
		name := filepath.Join(source, fmt.Sprintf("file-%02d", i))
		if err := os.WriteFile(name, []byte("runtime bytes"), 0640); err != nil {
			t.Fatal(err)
		}
		if canChown {
			if err := os.Chown(name, 1000, 1000); err != nil {
				if i != 0 || !errors.Is(err, syscall.EPERM) {
					t.Fatal(err)
				}
				canChown = false
				t.Log("CAP_CHOWN unavailable; checking the existing source ownership")
			}
		}
		if err := os.Chtimes(name, mtime, mtime); err != nil {
			t.Fatal(err)
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	started := make(chan struct{}, count)
	release := make(chan struct{})
	finished := make(chan struct{})
	var releaseOnce sync.Once
	var active, peak, synced atomic.Int32
	type result struct {
		stats copyStats
		err   error
	}
	resultCh := make(chan result, 1)
	go func() {
		defer close(finished)
		stats, err := copyRootWithSync(ctx, source, destination, func(f *os.File) error {
			current := active.Add(1)
			defer active.Add(-1)
			for previous := peak.Load(); current > previous && !peak.CompareAndSwap(previous, current); previous = peak.Load() {
			}
			started <- struct{}{}
			select {
			case <-release:
				if err := f.Sync(); err != nil {
					return err
				}
				synced.Add(1)
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		})
		resultCh <- result{stats, err}
	}()
	defer func() {
		releaseOnce.Do(func() { close(release) })
		cancel()
		<-finished
	}()
	for range copyParallelism {
		select {
		case <-started:
		case <-ctx.Done():
			t.Fatal("file syncs did not proceed concurrently")
		}
	}
	releaseOnce.Do(func() { close(release) })
	got := <-resultCh
	if got.err != nil {
		t.Fatal(got.err)
	}
	if peak.Load() != copyParallelism || synced.Load() != count ||
		got.stats.files != count || got.stats.bytes != int64(count*len("runtime bytes")) {
		t.Fatalf("unexpected copy/sync accounting: peak=%d synced=%d stats=%+v", peak.Load(), synced.Load(), got.stats)
	}
	for i := range count {
		name := fmt.Sprintf("file-%02d", i)
		data, err := os.ReadFile(filepath.Join(destination, name))
		if err != nil || string(data) != "runtime bytes" {
			t.Fatalf("copied file %s: %q, %v", name, data, err)
		}
		info, err := os.Stat(filepath.Join(destination, name))
		if err != nil || info.Mode().Perm() != 0640 || !info.ModTime().Equal(mtime) {
			t.Fatalf("copied metadata for %s: %v, %v", name, info, err)
		}
		sourceInfo, err := os.Stat(filepath.Join(source, name))
		if err != nil {
			t.Fatal(err)
		}
		sourceOwner, sourceOK := sourceInfo.Sys().(*syscall.Stat_t)
		owner, destinationOK := info.Sys().(*syscall.Stat_t)
		if !sourceOK || !destinationOK || owner.Uid != sourceOwner.Uid || owner.Gid != sourceOwner.Gid ||
			(canChown && (sourceOwner.Uid != 1000 || sourceOwner.Gid != 1000)) {
			t.Fatalf("copied ownership for %s: source=%v destination=%v", name, sourceInfo.Sys(), info.Sys())
		}
	}
}

func TestRuntimeCopyWaitsForWorkersAndPropagatesSyncFailure(t *testing.T) {
	_, source, destination := copySafetyFixture(t)
	for _, name := range []string{"a-block", "b-fail", "c-other"} {
		if err := os.WriteFile(filepath.Join(source, name), []byte(name), 0600); err != nil {
			t.Fatal(err)
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	blocked, failed, release, finished := make(chan struct{}), make(chan struct{}), make(chan struct{}), make(chan struct{})
	var releaseOnce sync.Once
	syncFailure := errors.New("file sync failed")
	result := make(chan error, 1)
	go func() {
		defer close(finished)
		_, err := copyRootWithSync(ctx, source, destination, func(f *os.File) error {
			switch filepath.Base(f.Name()) {
			case "a-block":
				close(blocked)
				select {
				case <-release:
					return f.Sync()
				case <-ctx.Done():
					return ctx.Err()
				}
			case "b-fail":
				select {
				case <-blocked:
					close(failed)
					return syncFailure
				case <-ctx.Done():
					return ctx.Err()
				}
			default:
				return f.Sync()
			}
		})
		result <- err
	}()
	defer func() {
		releaseOnce.Do(func() { close(release) })
		cancel()
		<-finished
	}()
	select {
	case <-failed:
	case <-ctx.Done():
		t.Fatal("concurrent sync failure was not reached")
	}
	select {
	case err := <-result:
		t.Fatalf("copy returned before an in-flight sync finished: %v", err)
	case <-time.After(100 * time.Millisecond):
	}
	releaseOnce.Do(func() { close(release) })
	if err := <-result; !errors.Is(err, syncFailure) {
		t.Fatalf("sync failure not propagated: %v", err)
	}
}

func TestRuntimeCopyCancellationStopsWorkers(t *testing.T) {
	_, source, destination := copySafetyFixture(t)
	for i := range copyParallelism * 2 {
		if err := os.WriteFile(filepath.Join(source, fmt.Sprintf("file-%d", i)), []byte("runtime"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	started, finished := make(chan struct{}), make(chan struct{})
	var startOnce sync.Once
	result := make(chan error, 1)
	go func() {
		defer close(finished)
		_, err := copyRootWithSync(ctx, source, destination, func(*os.File) error {
			startOnce.Do(func() { close(started) })
			<-ctx.Done()
			return ctx.Err()
		})
		result <- err
	}()
	defer func() { cancel(); <-finished }()
	select {
	case <-started:
	case <-time.After(10 * time.Second):
		t.Fatal("copy did not start")
	}
	cancel()
	if err := <-result; !errors.Is(err, context.Canceled) {
		t.Fatalf("cancellation not propagated: %v", err)
	}
}

func TestRuntimeCopyPreservesDirectorySGIDStickyAndMtime(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("requires root to preserve image ownership")
	}
	base, err := os.MkdirTemp(".", ".copy-root-test-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(base) })
	source := filepath.Join(base, "source")
	destination := filepath.Join(base, "destination")
	for _, name := range []string{source, destination, filepath.Join(source, "var/local"), filepath.Join(source, "tmp")} {
		if err := os.MkdirAll(name, 0755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Chmod(filepath.Join(source, "var/local"), os.ModeSetgid|02775); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Join(source, "tmp"), os.ModeSticky|01777); err != nil {
		t.Fatal(err)
	}
	mtime := time.Unix(1000, 0)
	if err := os.Chtimes(filepath.Join(source, "var/local"), mtime, mtime); err != nil {
		t.Fatal(err)
	}
	if _, err := copyRoot(context.Background(), source, destination); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"var/local", "tmp"} {
		from, err := os.Stat(filepath.Join(source, name))
		if err != nil {
			t.Fatal(err)
		}
		to, err := os.Stat(filepath.Join(destination, name))
		if err != nil {
			t.Fatal(err)
		}
		if from.Mode() != to.Mode() || !from.ModTime().Equal(to.ModTime()) {
			t.Fatal("directory bytes/metadata silently changed", from.Mode(), to.Mode(), from.ModTime(), to.ModTime())
		}
	}
}
