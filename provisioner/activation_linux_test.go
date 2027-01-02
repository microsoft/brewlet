//go:build linux

package provisioner

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/microsoft/brewlet/pkg/node"
)

func TestConfigureContainerdVersions(t *testing.T) {
	for _, version := range []string{"2", "3", "4"} {
		config := []byte("version = " + version + "\n")
		desired, err := configuredRuntime(config)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(desired), "io.containerd.brewlet.v2") || !strings.Contains(string(desired), "runtime-generation.brewlet.sh/*") {
			t.Fatal(string(desired))
		}
		if _, err := configuredRuntime(desired); err == nil {
			t.Fatal("unmanaged handler adopted")
		}
	}
	if _, err := configuredRuntime([]byte("version=1")); err == nil {
		t.Fatal("unsupported containerd config")
	}
}
func activationFixture(t *testing.T) (HostActivation, []byte, *[]string) {
	t.Helper()
	if os.Geteuid() != 0 {
		t.Skip("requires root-owned isolated Linux working directory")
	}
	dir, err := os.MkdirTemp(".", ".activation-test-")
	if err != nil {
		t.Fatal(err)
	}
	dir, err = filepath.Abs(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	for _, name := range []string{"host/etc/containerd", "host/usr/local/bin", "runtimes"} {
		if err := os.MkdirAll(filepath.Join(dir, name), 0700); err != nil {
			t.Fatal(err)
		}
	}
	original := []byte("# exact original config bytes\nversion = 3\n[plugins.'io.containerd.cri.v1.images']\ndiscard_unpacked_layers = true\n")
	if err := os.WriteFile(filepath.Join(dir, "host/etc/containerd/config.toml"), original, 0644); err != nil {
		t.Fatal(err)
	}
	source := filepath.Join(dir, "source-shim")
	if err := os.WriteFile(source, []byte("test shim bytes"), 0755); err != nil {
		t.Fatal(err)
	}
	var calls []string
	a := HostActivation{HostRoot: filepath.Join(dir, "host"), Layout: node.StandardLayout, InventoryRoot: filepath.Join(dir, "runtimes"), SourceBinary: source, ProfileUID: "profile-one", NodeUID: "node-one", runHost: func(_ context.Context, args ...string) error {
		calls = append(calls, strings.Join(args, " "))
		return nil
	}, runCRI: func(context.Context, bool) error { return nil }, validateBaseline: func(context.Context, bool) error { return nil }, dumpConfig: func(context.Context) ([]byte, error) { return nil, nil }}
	return a, original, &calls
}
func TestActivationJournalCommitAndRestorationUnit(t *testing.T) {
	a, original, calls := activationFixture(t)
	ctx := context.Background()
	fence := func(context.Context) error { return nil }
	if err := a.Ensure(ctx, "validated", fence); err != nil {
		t.Fatal(err)
	}
	if err := a.Ensure(ctx, "validated", fence); err != nil {
		t.Fatal("committed activation not idempotent", err)
	}
	record, err := a.load()
	if err != nil || record.Phase != "Committed" {
		t.Fatal(record, err)
	}
	b, err := os.ReadFile(a.config())
	if err != nil || !strings.Contains(string(b), "io.containerd.brewlet.v2") {
		t.Fatal(string(b), err)
	}
	if err := validateEffectiveConfig(b); err != nil {
		t.Fatal("committed config lacks required retention", err)
	}
	if err := a.Restore(ctx, fence); err != nil {
		t.Fatal(err)
	}
	b, err = os.ReadFile(a.config())
	if err != nil || string(b) != string(original) {
		t.Fatal("original config not restored", err)
	}
	if _, err := os.Stat(a.binary()); !os.IsNotExist(err) {
		t.Fatal("shim not removed", err)
	}
	if _, err := os.Stat(a.journal()); !os.IsNotExist(err) {
		t.Fatal("restored journal not archived", err)
	}
	restarts := 0
	for i, call := range *calls {
		if call == "systemctl restart containerd" {
			restarts++
			if i == 0 || (*calls)[i-1] != "systemctl reset-failed containerd" {
				t.Fatal("restart not preceded by start-limit reset", *calls)
			}
		}
	}
	if restarts != 2 {
		t.Fatal("activation and cleanup restarts not both invoked", *calls)
	}
}
func TestNonePolicyRejectsUnsafeRetentionWithoutMutationUnit(t *testing.T) {
	for _, version := range []string{"2", "3", "4"} {
		for _, state := range []string{"true", "missing"} {
			t.Run(version+"/"+state, func(t *testing.T) {
				a, _, calls := activationFixture(t)
				section := `plugins."io.containerd.grpc.v1.cri".containerd`
				if version != "2" {
					section = `plugins."io.containerd.cri.v1.images"`
				}
				original := []byte("# operator managed\nversion=" + version + "\n")
				if state == "true" {
					original = append(original, []byte("["+section+"]\ndiscard_unpacked_layers=true\n")...)
				}
				if err := os.WriteFile(a.config(), original, 0644); err != nil {
					t.Fatal(err)
				}
				if err := a.Ensure(context.Background(), "none", func(context.Context) error { return nil }); err == nil {
					t.Fatal("none policy claimed safe activation")
				}
				current, err := os.ReadFile(a.config())
				if err != nil || string(current) != string(original) {
					t.Fatal("none policy changed original bytes", err)
				}
				for _, path := range []string{a.binary(), a.journal()} {
					if _, err := os.Lstat(path); !os.IsNotExist(err) {
						t.Fatal("unsafe none-policy activation mutated host", path, err)
					}
				}
				for _, call := range *calls {
					if call == "systemctl restart containerd" {
						t.Fatal("none policy restarted containerd")
					}
				}
			})
		}
	}
}

func TestVersionedRetentionActivationRestoresAndRollsBackExactBytesUnit(t *testing.T) {
	for _, version := range []string{"2", "3", "4"} {
		for _, rollback := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/rollback=%t", version, rollback), func(t *testing.T) {
				a, _, _ := activationFixture(t)
				section := `plugins."io.containerd.grpc.v1.cri".containerd`
				if version != "2" {
					section = `plugins."io.containerd.cri.v1.images"`
				}
				original := []byte("# exact formatting preserved\nversion=" + version + "\n[" + section + "]\ndiscard_unpacked_layers=true\n")
				if err := os.WriteFile(a.config(), original, 0644); err != nil {
					t.Fatal(err)
				}
				a.validateBaseline = func(context.Context, bool) error {
					current, err := os.ReadFile(a.config())
					if err != nil {
						return err
					}
					if err := validateEffectiveConfig(current); err != nil {
						return err
					}
					if rollback {
						return errors.New("injected live validation failure")
					}
					return nil
				}
				fence := func(context.Context) error { return nil }
				err := a.Ensure(context.Background(), "validated", fence)
				if rollback {
					if err == nil || !strings.Contains(err.Error(), "rolled back") {
						t.Fatal("expected rollback", err)
					}
				} else {
					if err != nil {
						t.Fatal(err)
					}
					if err := a.Ensure(context.Background(), "validated", fence); err != nil {
						t.Fatal("idempotent activation", err)
					}
					if err := a.Restore(context.Background(), fence); err != nil {
						t.Fatal(err)
					}
				}
				current, err := os.ReadFile(a.config())
				if err != nil || string(current) != string(original) {
					t.Fatal("original retention bytes not restored exactly", err)
				}
			})
		}
	}
}
func TestActivationRollbackUnit(t *testing.T) {
	a, original, _ := activationFixture(t)
	ctx := context.Background()
	a.validateBaseline = func(context.Context, bool) error { return errors.New("live CRI not forwarding") }
	if err := a.Ensure(ctx, "validated", func(context.Context) error { return nil }); err == nil || !strings.Contains(err.Error(), "rolled back") {
		t.Fatal(err)
	}
	b, err := os.ReadFile(a.config())
	if err != nil || string(b) != string(original) {
		t.Fatal("rollback lost original config", err)
	}
	if _, err := os.Stat(a.binary()); !os.IsNotExist(err) {
		t.Fatal("rollback left shim", err)
	}
}
func TestActivationLostFenceLeavesPreparedJournalUnit(t *testing.T) {
	a, original, _ := activationFixture(t)
	ctx := context.Background()
	fence := func(context.Context) error {
		if _, err := os.Stat(a.journal()); err == nil {
			return errors.New("ownership-fence-failed")
		}
		return nil
	}
	if err := a.Ensure(ctx, "validated", fence); err == nil {
		t.Fatal("lost fence accepted")
	}
	b, err := os.ReadFile(a.config())
	if err != nil || string(b) != string(original) {
		t.Fatal("lost authority changed host config", err)
	}
	if _, err := os.Stat(a.binary()); !os.IsNotExist(err) {
		t.Fatal("lost authority installed shim", err)
	}
	record, err := a.load()
	if err != nil || record.Phase != "Prepared" {
		t.Fatal("recovery evidence missing", record, err)
	}
}

func TestAppliedActivationRetriesPendingRestartAfterRecoveryUnit(t *testing.T) {
	a, _, _ := activationFixture(t)
	panicOnRestart := true
	a.runHost = func(_ context.Context, args ...string) error {
		if strings.Join(args, " ") == "systemctl restart containerd" && panicOnRestart {
			panic("simulated process exit before containerd restart")
		}
		return nil
	}
	func() {
		defer func() {
			if recovered := recover(); recovered != "simulated process exit before containerd restart" {
				t.Fatalf("expected interrupted restart, recovered %v", recovered)
			}
		}()
		if err := a.Ensure(context.Background(), "validated", func(context.Context) error { return nil }); err != nil {
			t.Fatal(err)
		}
		t.Fatal("activation did not reach the simulated process exit")
	}()
	record, err := a.load()
	if err != nil || record.Phase != "Applied" || !record.RestartPending {
		t.Fatalf("restart intent was not durably recorded: %+v, %v", record, err)
	}

	panicOnRestart = false
	restarts := 0
	waitedForReady := false
	a.runHost = func(_ context.Context, args ...string) error {
		if strings.Join(args, " ") == "systemctl restart containerd" {
			restarts++
		}
		return nil
	}
	a.validateBaseline = func(_ context.Context, waitForReady bool) error {
		waitedForReady = waitForReady
		return nil
	}
	if err := a.Ensure(context.Background(), "validated", func(context.Context) error { return nil }); err != nil {
		t.Fatal("activation recovery failed", err)
	}
	record, err = a.load()
	if err != nil || record.Phase != "Committed" || record.RestartPending {
		t.Fatalf("recovered activation did not clear restart intent: %+v, %v", record, err)
	}
	if restarts != 1 || !waitedForReady {
		t.Fatalf("recovery did not restart and wait for CRI: restarts=%d waitForReady=%t", restarts, waitedForReady)
	}
}
