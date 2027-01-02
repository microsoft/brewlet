package controller

import (
	"context"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

func TestWorkerContainerdLayout(t *testing.T) {
	for _, tc := range []struct{ layout, env, root, state string }{
		{"", "", "/var/lib/containerd", "/run/containerd"},
		{"standard", "", "/var/lib/containerd", "/run/containerd"},
		{"k3s", "k3s", "/var/lib/rancher/k3s/agent/containerd", "/run/k3s/containerd"},
	} {
		t.Run(tc.layout, func(t *testing.T) {
			r, p, _ := profileFixture(t)
			r.ContainerdLayout = tc.layout
			advance(t, r, p, 6)
			ds := new(appsv1.DaemonSet)
			if err := r.Get(context.Background(), client.ObjectKey{Name: "brewlet-node-provisioner-web", Namespace: r.Namespace}, ds); err != nil {
				t.Fatal(err)
			}
			if got := workerEnv(ds, "BREWLET_CONTAINERD_LAYOUT"); got != tc.env {
				t.Fatalf("layout env = %q", got)
			}
			got := map[string]string{}
			for _, v := range ds.Spec.Template.Spec.Volumes {
				got[v.Name] = v.HostPath.Path
			}
			if got["containerd-root"] != tc.root || got["containerd-run"] != tc.state {
				t.Fatal(got)
			}
		})
	}
}
