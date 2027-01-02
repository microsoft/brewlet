//go:build linux

package provisioner

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/microsoft/brewlet/pkg/node"
)

const k3sConfig = `version = 3
imports = ["/var/lib/rancher/k3s/agent/etc/containerd/config-v3.toml.d/*.toml"]
[plugins.'io.containerd.cri.v1.runtime'.containerd.runtimes.runc.options]
SystemdCgroup = true
`

func writeK3sConfig(t *testing.T, hostRoot, config string) {
	t.Helper()
	path := filepath.Join(hostRoot, node.K3sLayout.Config)
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(config), 0600); err != nil {
		t.Fatal(err)
	}
}

func TestK3sActivationRefusesUnsupportedHostUnchanged(t *testing.T) {
	for _, tc := range []struct{ name, policy, config, want string }{
		{"drop-ins not imported", "validated", "version = 3\n", "does not import"},
		{"config version 2", "validated", strings.Replace(k3sConfig, "version = 3", "version = 2", 1), "version 3 required"},
		{"restart policy none", "none", k3sConfig, "containerdRestart"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, _, calls := activationFixture(t)
			writeK3sConfig(t, a.HostRoot, tc.config)
			a.Layout = node.K3sLayout
			err := a.Ensure(context.Background(), tc.policy, func(context.Context) error { return nil })
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("got %v, want %q", err, tc.want)
			}
			if _, err := os.Lstat(filepath.Dir(a.config())); !os.IsNotExist(err) {
				t.Fatal("drop-in directory was created", err)
			}
			if got := strings.Join(*calls, "\n"); strings.Contains(got, "restart") {
				t.Fatalf("k3s was restarted:\n%s", got)
			}
		})
	}
}

func TestK3sActivationUsesDropInAndActiveServiceUnit(t *testing.T) {
	for _, unit := range []string{"k3s", "k3s-agent"} {
		t.Run(unit, func(t *testing.T) {
			a, standard, _ := activationFixture(t)
			writeK3sConfig(t, a.HostRoot, k3sConfig)
			a.Layout = node.K3sLayout
			main := filepath.Join(a.HostRoot, node.K3sLayout.Config)
			generated, err := os.ReadFile(main)
			if err != nil {
				t.Fatal(err)
			}
			restarts := []string{}
			a.runHost = func(_ context.Context, args ...string) error {
				if args[0] == "systemctl" && args[len(args)-1] != unit {
					return errors.New("inactive unit")
				}
				if args[0] == "systemctl" && args[1] == "restart" {
					restarts = append(restarts, args[2])
				}
				return nil
			}
			fence := func(context.Context) error { return nil }
			if err := a.Ensure(context.Background(), "validated", fence); err != nil {
				t.Fatal(err)
			}
			b, err := os.ReadFile(a.config())
			if err != nil || validateEffectiveConfig(b) != nil || !strings.Contains(string(b), "SystemdCgroup = true") {
				t.Fatalf("unexpected drop-in: %v\n%s", err, b)
			}
			if err := a.Restore(context.Background(), fence); err != nil {
				t.Fatal(err)
			}
			if _, err := os.Lstat(a.config()); !os.IsNotExist(err) {
				t.Fatal("drop-in left behind", err)
			}
			if got := strings.Join(restarts, ","); got != unit+","+unit {
				t.Fatal("unexpected restarts", got)
			}
			for path, want := range map[string]string{main: string(generated), filepath.Join(a.HostRoot, node.StandardLayout.Config): string(standard)} {
				if b, err := os.ReadFile(path); err != nil || string(b) != want {
					t.Fatal("changed unmanaged config", path, err)
				}
			}
		})
	}
}

func TestK3sActivationRefusesUnmanagedDropIn(t *testing.T) {
	a, _, calls := activationFixture(t)
	writeK3sConfig(t, a.HostRoot, k3sConfig)
	a.Layout = node.K3sLayout
	if err := os.MkdirAll(filepath.Dir(a.config()), 0755); err != nil {
		t.Fatal(err)
	}
	unmanaged := "version = 3\noom_score = -999\n"
	if err := os.WriteFile(a.config(), []byte(unmanaged), 0644); err != nil {
		t.Fatal(err)
	}
	err := a.Ensure(context.Background(), "validated", func(context.Context) error { return nil })
	if err == nil || !strings.Contains(err.Error(), "cannot be adopted") {
		t.Fatalf("unmanaged drop-in accepted: %v", err)
	}
	if b, err := os.ReadFile(a.config()); err != nil || string(b) != unmanaged {
		t.Fatalf("unmanaged drop-in changed: %v\n%s", err, b)
	}
	if got := strings.Join(*calls, "\n"); strings.Contains(got, "restart") {
		t.Fatalf("k3s was restarted:\n%s", got)
	}
}

func TestK3sRollbackRestartsUnitLeftInactive(t *testing.T) {
	a, _, _ := activationFixture(t)
	writeK3sConfig(t, a.HostRoot, k3sConfig)
	a.Layout = node.K3sLayout
	active := true
	var restarts []string
	a.runHost = func(_ context.Context, args ...string) error {
		if args[0] != "systemctl" {
			return nil
		}
		unit := args[len(args)-1]
		switch args[1] {
		case "is-active":
			if unit != "k3s-agent" || !active {
				return errors.New("inactive unit")
			}
		case "restart":
			restarts = append(restarts, unit)
			b, err := os.ReadFile(a.config())
			if err != nil {
				return err
			}
			if active = string(b) == emptyDropIn; !active {
				return errors.New("start failed")
			}
		}
		return nil
	}
	if err := a.Ensure(context.Background(), "validated", func(context.Context) error { return nil }); err == nil {
		t.Fatal("failed activation was hidden")
	}
	if got := strings.Join(restarts, ","); !active || got != "k3s-agent,k3s-agent" {
		t.Fatalf("node left offline: active = %v, restarts = %s", active, got)
	}
	if _, err := os.Lstat(a.config()); !os.IsNotExist(err) {
		t.Fatal("drop-in left behind", err)
	}
}

func TestK3sRefusesRestartPolicyNoneAfterActivation(t *testing.T) {
	a, _, _ := activationFixture(t)
	writeK3sConfig(t, a.HostRoot, k3sConfig)
	a.Layout = node.K3sLayout
	fence := func(context.Context) error { return nil }
	if err := a.Ensure(context.Background(), "validated", fence); err != nil {
		t.Fatal(err)
	}
	if err := a.Ensure(context.Background(), "none", fence); err == nil || !strings.Contains(err.Error(), "containerdRestart") {
		t.Fatalf("unsupported policy accepted: %v", err)
	}
	if err := a.Ensure(context.Background(), "validated", fence); err != nil {
		t.Fatal(err)
	}
}

func TestK3sActivationRefusesHandlerFromAnotherDropIn(t *testing.T) {
	a, _, calls := activationFixture(t)
	writeK3sConfig(t, a.HostRoot, k3sConfig)
	a.Layout = node.K3sLayout
	merged := k3sConfig
	a.dumpConfig = func(context.Context) ([]byte, error) { return []byte(merged), nil }
	fence := func(context.Context) error { return nil }
	handler := "[plugins.'io.containerd.cri.v1.runtime'.containerd.runtimes.brewlet]\nruntime_type = 'other'\n"
	merged += handler
	err := a.Ensure(context.Background(), "validated", fence)
	if err == nil || !strings.Contains(err.Error(), "unmanaged brewlet handler") {
		t.Fatalf("imported handler accepted: %v", err)
	}
	if _, err := os.Lstat(filepath.Dir(a.config())); !os.IsNotExist(err) {
		t.Fatal("drop-in directory was created", err)
	}
	if got := strings.Join(*calls, "\n"); strings.Contains(got, "restart") {
		t.Fatalf("k3s was restarted:\n%s", got)
	}
	merged = k3sConfig
	if err := a.Ensure(context.Background(), "validated", fence); err != nil {
		t.Fatal(err)
	}
	// The merged config now includes Brewlet's own handler.
	merged += handler
	if err := a.Ensure(context.Background(), "validated", fence); err != nil {
		t.Fatal("owned handler refused", err)
	}
}

func TestK3sRecoversInterruptedActivationWithInactiveUnit(t *testing.T) {
	a, _, _ := activationFixture(t)
	writeK3sConfig(t, a.HostRoot, k3sConfig)
	a.Layout = node.K3sLayout
	active, canStart, restarts := true, false, 0
	a.runHost = func(_ context.Context, args ...string) error {
		if args[0] != "systemctl" {
			return nil
		}
		if args[len(args)-1] != "k3s-agent" {
			return errors.New("inactive unit")
		}
		switch args[1] {
		case "is-active":
			if !active {
				return errors.New("inactive unit")
			}
		case "restart":
			restarts++
			if active = canStart; !active {
				return errors.New("start failed")
			}
		}
		return nil
	}
	a.runCRI = func(context.Context, bool) error {
		if !active {
			return errors.New("CRI unavailable")
		}
		return nil
	}
	fence := func(context.Context) error { return nil }
	if err := a.Ensure(context.Background(), "validated", fence); err == nil || !strings.Contains(err.Error(), "rollback blocked") {
		t.Fatalf("activation was not interrupted: %v", err)
	}
	canStart = true
	if err := a.Ensure(context.Background(), "validated", fence); err != nil || !active {
		t.Fatalf("node left offline: active = %v, %v", active, err)
	}
	if record, err := a.load(); err != nil || record.Phase != "Committed" {
		t.Fatalf("activation not committed: %+v, %v", record, err)
	}
	// Brewlet did not stop this unit, so it must not start it.
	active, restarts = false, 0
	if err := a.Ensure(context.Background(), "validated", fence); !errors.Is(err, errHostRestarting) || restarts != 0 {
		t.Fatalf("committed activation restarted k3s %d times: %v", restarts, err)
	}
}
