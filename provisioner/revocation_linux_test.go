//go:build linux

package provisioner

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	api "github.com/microsoft/brewlet/kubernetes/api/v1alpha1"
	"github.com/microsoft/brewlet/pkg/node"
	corev1 "k8s.io/api/core/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

type completeEvidence struct{}

func (completeEvidence) Gone(context.Context, node.Lease) (bool, error)   { return true, nil }
func (completeEvidence) MountsGone(context.Context, string) (bool, error) { return true, nil }

type scopedRevocationEvidence struct {
	unavailable string
	checked     []string
	mounts      int
}

func (e *scopedRevocationEvidence) Gone(_ context.Context, lease node.Lease) (bool, error) {
	e.checked = append(e.checked, lease.Metadata.ID)
	if lease.Metadata.ID == e.unavailable {
		return false, fmt.Errorf("task evidence unavailable for %s", lease.Metadata.ID)
	}
	if e.unavailable == "live" && lease.Metadata.ID == "static" {
		return false, nil
	}
	return true, nil
}

func (e *scopedRevocationEvidence) MountsGone(context.Context, string) (bool, error) {
	e.mounts++
	return e.unavailable != "mount", nil
}

func TestRevocationRecoveryOnlyInspectsTargetRuntimeLeases(t *testing.T) {
	for _, unavailable := range []string{"unrelated", "static", "live", "mount"} {
		t.Run(unavailable, func(t *testing.T) {
			w, _ := recoveryFixture(t, map[string]string{"static": "Eager", "unrelated": "Eager"}, false)
			ctx := context.Background()
			for task, id := range map[string]string{"a-unrelated": "unrelated", "b-static": "static"} {
				if _, _, err := w.Store.Resolve(ctx, id, "k8s.io", task, nil, time.Second); err != nil {
					t.Fatal(err)
				}
			}
			evidence := &scopedRevocationEvidence{unavailable: unavailable}
			w.Evidence = evidence
			if err := w.revokeRuntime(ctx, "static"); err != nil {
				t.Fatal(err)
			}
			n := new(corev1.Node)
			if err := w.Reader.Get(ctx, client.ObjectKey{Name: "node"}, n); err != nil {
				t.Fatal(err)
			}
			var receipts map[string]node.RevocationReceipt
			if err := json.Unmarshal([]byte(n.Annotations[node.RevocationsAnnotation]), &receipts); err != nil {
				t.Fatal(err)
			}
			if receipts["static"].RootsCleaned != (unavailable == "unrelated") {
				t.Fatalf("incorrect cleanup receipt with %s evidence unavailable: %+v", unavailable, receipts["static"])
			}
			leases, err := w.Store.Leases()
			if err != nil {
				t.Fatal(err)
			}
			found := map[string]bool{}
			for _, lease := range leases {
				found[lease.Metadata.ID] = true
			}
			if !found["unrelated"] || found["static"] != (unavailable == "static" || unavailable == "live") {
				t.Fatalf("incorrect recovered leases: %+v", leases)
			}
			for _, id := range evidence.checked {
				if id != "static" {
					t.Fatalf("revocation inspected unrelated task evidence: %v", evidence.checked)
				}
			}
		})
	}
}

func TestReconcileRetiresUnofferedRuntimesOncePerPass(t *testing.T) {
	w, _ := recoveryFixture(t, map[string]string{"static": "Eager", "unrelated": "Eager"}, false)
	ctx := context.Background()
	digest := "sha256:" + strings.Repeat("c", 64)
	for _, id := range []string{"static", "unrelated"} {
		setRecoveryCurrent(t, w, id, "Eager", 2, digest)
	}
	stale := node.Authorization{ID: "retired", InventoryUID: "epoch-retired", Generation: 1,
		Digest: digest, ProfileUID: string(w.Authority.ProfileUID), ProfileGeneration: w.Authority.Generation,
		ExpiresAt: time.Now().Add(time.Minute), Install: "Eager", State: "ready"}
	if err := w.Store.WriteAuthorization(ctx, stale); err != nil {
		t.Fatal(err)
	}
	evidence := new(scopedRevocationEvidence)
	w.Evidence = evidence
	w.Platforms = new(countedPlatforms)
	w.lastSweep = time.Now()
	if err := w.Reconcile(ctx); err != nil {
		t.Fatal(err)
	}
	if evidence.mounts != 1 {
		t.Fatalf("retired runtime mount evidence checked %d times in one pass", evidence.mounts)
	}
}

func TestRevocationReceiptCoversNewerUninstalledTarget(t *testing.T) {
	w, _ := authorityFixture(t)
	requireRootWorkdir(t, w)
	approveStatic(t, w)
	ctx := context.Background()
	w.Evidence = completeEvidence{}
	a := node.Authorization{ID: "static", InventoryUID: "epoch-one", Generation: 1, Digest: "sha256:" + strings.Repeat("a", 64), ProfileUID: "profile-one", ProfileGeneration: 1, ExpiresAt: time.Now().Add(time.Minute), Install: "OnDemand", State: "available"}
	if err := w.Store.WriteAuthorization(ctx, a); err != nil {
		t.Fatal(err)
	}
	r := new(api.RuntimeImage)
	if err := w.Client.Get(ctx, client.ObjectKey{Name: "static"}, r); err != nil {
		t.Fatal(err)
	}
	r.Status.Generation = 2
	r.Status.Digest = "sha256:" + strings.Repeat("c", 64)
	if err := w.Client.Update(ctx, r); err != nil {
		t.Fatal(err)
	}
	if err := w.revokeRuntime(ctx, "static"); err != nil {
		t.Fatal(err)
	}
	n := new(corev1.Node)
	if err := w.Client.Get(ctx, client.ObjectKey{Name: "node"}, n); err != nil {
		t.Fatal(err)
	}
	var receipts map[string]node.RevocationReceipt
	if err := json.Unmarshal([]byte(n.Annotations[node.RevocationsAnnotation]), &receipts); err != nil {
		t.Fatal(err)
	}
	receipt := receipts["static"]
	if receipt.InventoryUID != "epoch-one" || receipt.Generation != 2 || receipt.Digest != r.Status.Digest || !receipt.RootsCleaned || receipt.NodeUID != "node-one" || receipt.ProfileUID != "profile-one" {
		t.Fatal(receipt)
	}
	if _, _, err := w.Store.Resolve(ctx, "static", "k8s.io", "new-start", nil, time.Millisecond); err == nil || !strings.HasPrefix(err.Error(), "RuntimeImageRevoked:") {
		t.Fatal("revoked tombstone was not retained", err)
	}
}
