//go:build linux

package provisioner

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"
)

func TestOwnedShimUpgradePreservesOriginalCleanupObligationUnit(t *testing.T) {
	a, original, calls := activationFixture(t)
	ctx := context.Background()
	fence := func(context.Context) error { return nil }
	if err := a.Ensure(ctx, "validated", fence); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(a.SourceBinary, []byte("new owned shim"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := a.Ensure(ctx, "none", fence); err != nil {
		t.Fatal(err)
	}
	record, err := a.load()
	if err != nil || record.Phase != "Committed" || !record.ConfigChanged {
		t.Fatal(record, err)
	}
	sourceHash, err := fileHash(a.SourceBinary)
	if err != nil {
		t.Fatal(err)
	}
	if installed, err := fileHash(a.binary()); err != nil || installed != sourceHash {
		t.Fatal("upgrade not installed", err)
	}
	if err := a.Restore(ctx, fence); err != nil {
		t.Fatal(err)
	}
	config, err := os.ReadFile(a.config())
	if err != nil || string(config) != string(original) {
		t.Fatal("upgrade lost original config backup", err)
	}
	restarts := 0
	for _, call := range *calls {
		if call == "systemctl restart containerd" {
			restarts++
		}
	}
	if restarts != 2 {
		t.Fatal("none upgrade restarted or cleanup forgot validated history", *calls)
	}
}

func TestFailedOwnedShimUpgradeRollsBackPreviousCommittedBinaryUnit(t *testing.T) {
	a, _, _ := activationFixture(t)
	ctx := context.Background()
	fence := func(context.Context) error { return nil }
	if err := a.Ensure(ctx, "validated", fence); err != nil {
		t.Fatal(err)
	}
	oldHash, err := fileHash(a.binary())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(a.SourceBinary, []byte("bad new shim"), 0755); err != nil {
		t.Fatal(err)
	}
	a.validateBaseline = func(_ context.Context, waitForReady bool) error {
		hash, err := fileHash(a.binary())
		if err != nil {
			return err
		}
		if hash != oldHash {
			if waitForReady {
				t.Error("upgrade validation without a restart should not wait for CRI")
			}
			return errors.New("new shim validation failed")
		}
		if !waitForReady {
			t.Error("rollback validation should wait for CRI after restart")
		}
		return nil
	}
	if err := a.Ensure(ctx, "validated", fence); err == nil {
		t.Fatal("bad upgrade accepted")
	}
	installed, err := fileHash(a.binary())
	if err != nil || installed != oldHash {
		t.Fatal("previous committed binary not restored", err)
	}
	record, err := a.load()
	if err != nil || record.Phase != "Committed" || record.DesiredBinary != oldHash {
		t.Fatal("previous transaction not recovered", record, err)
	}
}

func TestFailedOwnedShimUpgradeWaitsForCRIOnRollbackUnit(t *testing.T) {
	a, _, fake := activationWithCRI(t)
	fence := func(context.Context) error { return nil }
	if err := a.Ensure(context.Background(), "validated", fence); err != nil {
		t.Fatal(err)
	}
	oldHash, err := fileHash(a.binary())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(a.SourceBinary, []byte("failed upgraded shim"), 0755); err != nil {
		t.Fatal(err)
	}

	restarted := make(chan struct{}, 1)
	a.runHost = func(_ context.Context, args ...string) error {
		if strings.Join(args, " ") == "systemctl restart containerd" {
			fake.stop()
			restarted <- struct{}{}
		}
		return nil
	}
	a.validateBaseline = func(ctx context.Context, waitForReady bool) error {
		if err := (HostBaseline{HostRoot: a.HostRoot, Layout: a.Layout}).validate(ctx, waitForReady); err != nil {
			return err
		}
		hash, err := fileHash(a.binary())
		if err != nil {
			return err
		}
		if hash != oldHash {
			if waitForReady {
				t.Error("failed upgrade validation unexpectedly waited for CRI")
			}
			return errors.New("injected upgraded shim validation failure")
		}
		if !waitForReady {
			t.Error("rollback validation did not wait for CRI after restart")
		}
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- a.Ensure(ctx, "validated", fence) }()
	select {
	case <-restarted:
	case err := <-done:
		t.Fatalf("upgrade rollback did not restart containerd: %v", err)
	case <-ctx.Done():
		t.Fatal("upgrade rollback did not reach its containerd restart")
	}
	select {
	case err := <-done:
		t.Fatalf("upgrade rollback did not wait for the late CRI socket: %v", err)
	case <-time.After(150 * time.Millisecond):
	}
	_, server, err := newFakeCRIServer(a.HostRoot)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(server.Stop)
	if err := <-done; err == nil || !strings.Contains(err.Error(), "activation rolled back") {
		t.Fatalf("expected upgrade rollback after validation failure, got %v", err)
	}
	record, err := a.load()
	if err != nil || record.Phase != "Committed" || record.DesiredBinary != oldHash {
		t.Fatalf("rollback did not restore the previous committed shim: %+v, %v", record, err)
	}
}
