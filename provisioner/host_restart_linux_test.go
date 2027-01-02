//go:build linux

package provisioner

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	api "github.com/microsoft/brewlet/kubernetes/api/v1alpha1"
	"github.com/microsoft/brewlet/pkg/control"
	"github.com/microsoft/brewlet/pkg/node"
)

type failingHost struct{ ensure, validate error }

func (h failingHost) Ensure(context.Context, string, func(context.Context) error) error {
	return h.ensure
}
func (h failingHost) Restore(context.Context, func(context.Context) error) error { return nil }
func (h failingHost) Validate(context.Context) error                             { return h.validate }

func TestHostRestartKeepsReadinessOnlyWithinGrace(t *testing.T) {
	restarting := fmt.Errorf("check failed: %w", errHostRestarting)
	broken := errors.New("handler not configured")
	for _, tc := range []struct {
		name  string
		host  failingHost
		down  time.Duration
		ready bool
	}{
		{"service down", failingHost{ensure: restarting}, 0, true},
		{"containerd starting", failingHost{validate: restarting}, 0, true},
		{"service stays down", failingHost{ensure: restarting}, hostRestartGrace, false},
		{"activation broken", failingHost{ensure: broken}, 0, false},
		{"baseline broken", failingHost{validate: broken}, 0, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w, _ := recoveryFixture(t, map[string]string{"static": "Eager"}, false)
			w.Platforms, w.Activation, w.Baseline = fixturePlatforms{}, tc.host, tc.host
			if tc.down > 0 {
				w.hostDownSince = time.Now().Add(-tc.down)
			}
			if err := w.Reconcile(context.Background()); err == nil {
				t.Fatal("host failure was hidden")
			}
			n := readinessNode(t, w)
			if ready := n.Labels[api.RuntimeLabel] == "ready" && !control.StartupFenced(n); ready != tc.ready {
				t.Fatalf("ready = %v, want %v", ready, tc.ready)
			}
		})
	}
}

func TestHostRecoveryResetsRestartGrace(t *testing.T) {
	w, _ := recoveryFixture(t, map[string]string{"static": "Eager"}, false)
	w.Platforms, w.Activation, w.Baseline = fixturePlatforms{}, failingHost{}, failingHost{}
	w.Installer = new(fixtureInstaller)
	w.hostDownSince = time.Now().Add(-hostRestartGrace)
	if err := w.Reconcile(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !w.hostDownSince.IsZero() {
		t.Fatal("a recovered host kept its previous restart time")
	}
}

func TestOnlyK3sReportsHostRestart(t *testing.T) {
	for _, tc := range []struct {
		layout node.HostLayout
		want   bool
	}{{node.StandardLayout, false}, {node.K3sLayout, true}} {
		t.Run(tc.layout.Name, func(t *testing.T) {
			a, _, _ := activationFixture(t)
			a.Layout = tc.layout
			a.runHost = func(_ context.Context, args ...string) error {
				if args[0] == "systemctl" {
					return errors.New("inactive")
				}
				return nil
			}
			fence := func(context.Context) error { return nil }
			if err := a.Ensure(context.Background(), "validated", fence); err == nil || errors.Is(err, errHostRestarting) != tc.want {
				t.Fatalf("inactive service: %v", err)
			}
			_, err := hostCRIStatus(context.Background(), filepath.Join(t.TempDir(), "host"), tc.layout, true, false)
			if err == nil || errors.Is(err, errHostRestarting) != tc.want {
				t.Fatalf("missing socket: %v", err)
			}
		})
	}
}

func TestRollbackDoesNotReportHostRestart(t *testing.T) {
	a, _, _ := activationFixture(t)
	writeK3sConfig(t, a.HostRoot, k3sConfig)
	a.Layout = node.K3sLayout
	a.validateBaseline = func(context.Context, bool) error { return errHostRestarting }
	err := a.Ensure(context.Background(), "validated", func(context.Context) error { return nil })
	if _, statErr := os.Lstat(a.binary()); err == nil || !os.IsNotExist(statErr) {
		t.Fatalf("activation was not rolled back: %v, %v", err, statErr)
	}
	if errors.Is(err, errHostRestarting) {
		t.Fatal("a node without the handler would keep its readiness label", err)
	}
}
