package controller

import (
	"context"
	"fmt"
	"strings"
	"testing"

	api "github.com/microsoft/brewlet/kubernetes/api/v1alpha1"
	runtimeworkload "github.com/microsoft/brewlet/pkg/workload"
	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/tools/record"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

func pinJSON(id, uid string, g int64, digest string) string {
	return fmt.Sprintf(`{"id":%q,"inventoryUID":%q,"generation":%d,"digest":%q}`, id, uid, g, digest)
}

func TestSyncGenerationHistoryRecordsRevokesAndTrims(t *testing.T) {
	im := &api.RuntimeImage{}
	im.Status.Generation, im.Status.Digest = 1, "sha256:a"
	if syncGenerationHistory(im, metav1.Now()) == nil || len(im.Status.History) != 1 {
		t.Fatalf("approved generation not recorded: %+v", im.Status.History)
	}
	if syncGenerationHistory(im, metav1.Now()) != nil {
		t.Fatal("unchanged history reported a change")
	}
	im.Spec.RevokedGenerations = []int64{1}
	if got := syncGenerationHistory(im, metav1.Now()); len(got) != 1 || got[0] != 1 || !im.Status.History[0].Revoked {
		t.Fatalf("revocation not marked: %v %+v", got, im.Status.History)
	}
	im.Spec.RevokedGenerations = nil
	if syncGenerationHistory(im, metav1.Now()) != nil || !im.GenerationRevoked(1) {
		t.Fatal("revocation must remain permanent after spec removal")
	}
	for g := int64(2); g <= api.MaxGenerationHistory+5; g++ {
		im.Status.Generation = g
		syncGenerationHistory(im, metav1.Now())
	}
	if len(im.Status.History) != api.MaxGenerationHistory || im.Status.History[0].Generation != 6 {
		t.Fatalf("history not trimmed to newest %d: first=%d len=%d", api.MaxGenerationHistory, im.Status.History[0].Generation, len(im.Status.History))
	}
}

func TestRollbackTargetsReportRevokedAndUnavailablePins(t *testing.T) {
	s := runtime.NewScheme()
	_ = appsv1.AddToScheme(s)
	_ = batchv1.AddToScheme(s)
	_ = api.AddToScheme(s)
	id, uid := "python-3.12", "epoch-one"
	da, db := "sha256:"+strings.Repeat("a", 64), "sha256:"+strings.Repeat("b", 64)
	im := &api.RuntimeImage{ObjectMeta: metav1.ObjectMeta{Name: id, UID: "epoch-one"}}
	im.Status.History = []api.GenerationRecord{{Generation: 2, Digest: da, Revoked: true}, {Generation: 3, Digest: db}}
	key := runtimeworkload.RuntimeGenerationAnnotation(id)
	yes := true
	owner := []metav1.OwnerReference{{APIVersion: "apps/v1", Kind: "Deployment", Name: "web", UID: "d", Controller: &yes}}
	objs := []client.Object{
		&appsv1.ReplicaSet{ObjectMeta: metav1.ObjectMeta{Name: "web-old", Namespace: "a", UID: "rs1", OwnerReferences: owner, Annotations: map[string]string{key: pinJSON(id, uid, 2, da)}}},
		&appsv1.ReplicaSet{ObjectMeta: metav1.ObjectMeta{Name: "web-new", Namespace: "a", UID: "rs2", OwnerReferences: owner, Annotations: map[string]string{key: pinJSON(id, uid, 3, db)}}},
		&appsv1.ControllerRevision{ObjectMeta: metav1.ObjectMeta{Name: "db-1", Namespace: "a", UID: "cr1", Annotations: map[string]string{key: pinJSON(id, uid, 1, da)}}},
		&batchv1.Job{ObjectMeta: metav1.ObjectMeta{Name: "other-epoch", Namespace: "b", UID: "j1", Annotations: map[string]string{key: pinJSON(id, "epoch-zero", 3, db)}}},
		&batchv1.Job{ObjectMeta: metav1.ObjectMeta{Name: "unpinned", Namespace: "b", UID: "j2"}},
	}
	c := fake.NewClientBuilder().WithScheme(s).WithObjects(objs...).Build()
	rec := record.NewFakeRecorder(10)
	r := &RuntimeReconciler{Client: c, Reader: c, Recorder: rec}
	if err := r.observeRollbackTargets(context.Background(), im); err != nil {
		t.Fatal(err)
	}
	got := map[string]api.RollbackTarget{}
	for _, tgt := range im.Status.UnavailableRollbackTargets {
		got[tgt.Name] = tgt
	}
	want := map[string]string{"web-old": "RuntimeImageRevoked", "db-1": "RuntimeGenerationUnavailable", "other-epoch": "RuntimeImageEpochMismatch"}
	if len(got) != len(want) {
		t.Fatalf("targets = %+v", im.Status.UnavailableRollbackTargets)
	}
	for name, reason := range want {
		if got[name].Reason != reason {
			t.Fatalf("%s reason = %q, want %q", name, got[name].Reason, reason)
		}
	}
	if got["web-old"].Workload != "Deployment/web" || got["web-old"].Kind != "ReplicaSet" || got["web-old"].Generation != 2 {
		t.Fatalf("web-old target = %+v", got["web-old"])
	}
	if len(rec.Events) != 3 {
		t.Fatalf("events = %d, want 3", len(rec.Events))
	}
	if err := r.observeRollbackTargets(context.Background(), im); err != nil {
		t.Fatal(err)
	}
	if len(rec.Events) != 3 {
		t.Fatal("unchanged targets must not repeat warnings")
	}
}
