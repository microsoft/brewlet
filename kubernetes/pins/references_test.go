package pins

import (
	"context"
	"strings"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

const key = "runtime-generation.brewlet.sh/python-3.12"

func pin(id string, generation string) string {
	return `{"id":"` + id + `","inventoryUID":"inventory","generation":` + generation + `,"digest":"sha256:` + strings.Repeat("a", 64) + `"}`
}

func meta(namespace, name, raw, ownerKind, owner string) metav1.ObjectMeta {
	m := metav1.ObjectMeta{Namespace: namespace, Name: name, Annotations: map[string]string{key: raw}}
	if owner != "" {
		m.OwnerReferences = []metav1.OwnerReference{{APIVersion: "apps/v1", Kind: ownerKind, Name: owner, UID: types.UID("uid-" + owner), Controller: new(true)}}
	}
	return m
}

func TestAllListsLivePinsAcrossRevisionKindsAndPods(t *testing.T) {
	s := runtime.NewScheme()
	_ = corev1.AddToScheme(s)
	_ = appsv1.AddToScheme(s)
	_ = batchv1.AddToScheme(s)
	pod := func(name string, phase corev1.PodPhase, owner string) client.Object {
		return &corev1.Pod{ObjectMeta: meta("b", name, pin("python-3.12", "4"), "ReplicaSet", owner), Status: corev1.PodStatus{Phase: phase}}
	}
	c := fake.NewClientBuilder().WithScheme(s).WithObjects(
		&appsv1.ReplicaSet{ObjectMeta: meta("a", "web-1", pin("python-3.12", "1"), "Deployment", "web")},
		&appsv1.ControllerRevision{ObjectMeta: meta("a", "db-1", pin("python-3.12", "2"), "StatefulSet", "db")},
		&batchv1.Job{ObjectMeta: meta("b", "nightly-1", pin("python-3.12", "3"), "CronJob", "nightly")},
		&appsv1.ReplicaSet{ObjectMeta: meta("a", "foreign", pin("python-3.11", "1"), "", "")},
		&appsv1.ReplicaSet{ObjectMeta: meta("a", "malformed", `{"id":"python-3.12"}`, "", "")},
		pod("running", corev1.PodRunning, "web-2"),
		pod("pending", corev1.PodPending, ""),
		pod("succeeded", corev1.PodSucceeded, ""),
		pod("failed", corev1.PodFailed, ""),
	).Build()

	refs, err := All(context.Background(), c, "python-3.12")
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, r := range refs {
		got = append(got, r.String()+" by "+r.Workload)
	}
	want := []string{
		"ControllerRevision a/db-1 (generation 2) by StatefulSet/db",
		"ReplicaSet a/web-1 (generation 1) by Deployment/web",
		"Job b/nightly-1 (generation 3) by CronJob/nightly",
		"Pod b/pending (generation 4) by ",
		"Pod b/running (generation 4) by ReplicaSet/web-2",
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("references:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	if msg := Describe(refs, 2); msg != "ControllerRevision a/db-1 (generation 2), ReplicaSet a/web-1 (generation 1) and 3 more" {
		t.Fatalf("Describe = %q", msg)
	}
}
