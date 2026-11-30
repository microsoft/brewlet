package admission

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	api "github.com/microsoft/brewlet/kubernetes/api/v1alpha1"
	"github.com/microsoft/brewlet/pkg/node"
	admissionv1 "k8s.io/api/admission/v1"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	k8stypes "k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
	webhook "sigs.k8s.io/controller-runtime/pkg/webhook/admission"
)

const pinKey = "runtime-generation.brewlet.sh/python-3.12"

func replicaSet(t *testing.T, c client.Client, name string, annotations map[string]string) *appsv1.ReplicaSet {
	t.Helper()
	rs := &appsv1.ReplicaSet{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "default", UID: k8stypes.UID("uid-" + name), Annotations: annotations}}
	if err := c.Create(context.Background(), rs); err != nil {
		t.Fatal(err)
	}
	return rs
}

func ownedBy(p *corev1.Pod, kind, apiVersion string, obj client.Object) {
	p.Namespace = "default"
	p.OwnerReferences = []metav1.OwnerReference{{APIVersion: apiVersion, Kind: kind, Name: obj.GetName(), UID: obj.GetUID(), Controller: ptr(true)}}
}

func podPinOf(t *testing.T, p *corev1.Pod) node.Pin {
	t.Helper()
	pin, err := node.ParsePin(p.Annotations[pinKey], "python-3.12")
	if err != nil {
		t.Fatal(err)
	}
	return pin
}

// addGeneration approves a newer generation of python-3.12.
func addGeneration(t *testing.T, c client.Client, g int64) {
	t.Helper()
	r := new(api.RuntimeImage)
	if err := c.Get(context.Background(), client.ObjectKey{Name: "python-3.12"}, r); err != nil {
		t.Fatal(err)
	}
	digest := fmt.Sprintf("sha256:%064d", g)
	source := "registry.example.com/runtime@" + digest
	r.Spec.Source.Image = source
	r.Generation++
	r.Status.History = append(r.Status.History, api.GenerationRecord{Generation: g, Digest: digest, SourceImage: "registry.example.com/runtime@" + digest})
	r.Status.Generation = g
	r.Status.Digest = digest
	r.Status.SourceImage = source
	for i := range r.Status.Conditions {
		if r.Status.Conditions[i].Type == "Approved" {
			r.Status.Conditions[i].ObservedGeneration = r.Generation
		}
	}
	if err := c.Update(context.Background(), r); err != nil {
		t.Fatal(err)
	}
}

func TestRevisionPinIsPersistedAndReusedAcrossNewerGenerations(t *testing.T) {
	m, p := setup(t)
	ctx := context.Background()
	c := m.Reader.(client.Client)
	delete(p.Annotations, pinKey)
	rs := replicaSet(t, c, "web-1", nil)
	ownedBy(p, "ReplicaSet", "apps/v1", rs)
	if err := m.Pin(ctx, p, "default", false); err != nil {
		t.Fatal(err)
	}
	if podPinOf(t, p).Generation != 7 {
		t.Fatalf("first Pod of a revision not pinned to latest: %s", p.Annotations[pinKey])
	}
	_ = c.Get(ctx, client.ObjectKeyFromObject(rs), rs)
	if rs.Annotations[pinKey] != p.Annotations[pinKey] {
		t.Fatal("revision pin was not persisted")
	}

	addGeneration(t, c, 8)
	replica := p.DeepCopy()
	delete(replica.Annotations, pinKey)
	if err := m.Pin(ctx, replica, "default", false); err != nil || podPinOf(t, replica).Generation != 7 {
		t.Fatalf("replica of an existing revision did not reuse its pin: %v %s", err, replica.Annotations[pinKey])
	}
	next := p.DeepCopy()
	ownedBy(next, "ReplicaSet", "apps/v1", replicaSet(t, c, "web-2", nil))
	if err := m.Pin(ctx, next, "default", false); err != nil || podPinOf(t, next).Generation != 8 {
		t.Fatalf("new revision did not pin the latest generation: %v %s", err, next.Annotations[pinKey])
	}
}

func TestRevokedCurrentTargetDoesNotFallBackToOlderGeneration(t *testing.T) {
	m, p := setup(t)
	c := m.Reader.(client.Client)
	addGeneration(t, c, 8)
	r := new(api.RuntimeImage)
	if err := c.Get(context.Background(), client.ObjectKey{Name: "python-3.12"}, r); err != nil {
		t.Fatal(err)
	}
	r.Spec.RevokedGenerations = []int64{8}
	if err := c.Update(context.Background(), r); err != nil {
		t.Fatal(err)
	}
	if err := m.Pin(context.Background(), p, "default", false); err == nil || !strings.HasPrefix(err.Error(), "RuntimeImageRevoked:") {
		t.Fatalf("new Pod admission fell back from revoked target to an older generation: %v", err)
	}
}

func TestRevokedOrUnavailableRevisionPinDeniesStart(t *testing.T) {
	for _, scenario := range []string{"revoked", "pruned", "epoch", "malformed"} {
		t.Run(scenario, func(t *testing.T) {
			m, p := setup(t)
			ctx := context.Background()
			c := m.Reader.(client.Client)
			addGeneration(t, c, 8)
			pin := p.Annotations[pinKey]
			want := ""
			r := new(api.RuntimeImage)
			_ = c.Get(ctx, client.ObjectKey{Name: "python-3.12"}, r)
			switch scenario {
			case "revoked":
				r.Spec.RevokedGenerations = []int64{7}
				want = "RuntimeImageRevoked"
			case "pruned":
				r.Status.History = r.Status.History[1:]
				want = "RuntimeGenerationUnavailable"
			case "epoch":
				pin = strings.Replace(pin, `"inventory"`, `"old"`, 1)
				want = "RuntimeImageEpochMismatch"
			case "malformed":
				pin = `{"id":"python-3.12","inventoryUID":"inventory","generation":7,"generation":8}`
				want = "InvalidRuntimeGeneration"
			}
			_ = c.Update(ctx, r)
			ownedBy(p, "ReplicaSet", "apps/v1", replicaSet(t, c, "web-1", map[string]string{pinKey: pin}))
			if err := m.Pin(ctx, p, "default", false); err == nil || !strings.HasPrefix(err.Error(), want) {
				t.Fatalf("want %s, got %v", want, err)
			}
		})
	}
}

func TestStandaloneAndDryRunPinsWithoutPersistingRevision(t *testing.T) {
	m, p := setup(t)
	ctx := context.Background()
	c := m.Reader.(client.Client)
	addGeneration(t, c, 8)
	if err := m.Pin(ctx, p, "default", false); err != nil || podPinOf(t, p).Generation != 8 {
		t.Fatalf("standalone Pod must pin latest, replacing caller-supplied pins: %v %s", err, p.Annotations[pinKey])
	}

	rs := replicaSet(t, c, "web-1", nil)
	dry := p.DeepCopy()
	ownedBy(dry, "ReplicaSet", "apps/v1", rs)
	if err := m.Pin(ctx, dry, "default", true); err != nil || podPinOf(t, dry).Generation != 8 {
		t.Fatalf("dry run did not compute pin: %v", err)
	}
	_ = c.Get(ctx, client.ObjectKeyFromObject(rs), rs)
	if _, ok := rs.Annotations[pinKey]; ok {
		t.Fatal("dry run persisted a revision pin")
	}
}

func TestUnsupportedControllerIsDenied(t *testing.T) {
	m, p := setup(t)
	ownedBy(p, "CronTab", "example.com/v1", &appsv1.ReplicaSet{ObjectMeta: metav1.ObjectMeta{Name: "x", UID: "x"}})
	if err := m.Pin(context.Background(), p, "default", false); err == nil || !strings.HasPrefix(err.Error(), "UnsupportedWorkloadController") {
		t.Fatalf("unknown controller admitted: %v", err)
	}
}

func TestConcurrentRevisionPinIsAdopted(t *testing.T) {
	m, p := setup(t)
	ctx := context.Background()
	c := m.Reader.(client.WithWatch)
	rs := replicaSet(t, c, "web-1", nil)
	ownedBy(p, "ReplicaSet", "apps/v1", rs)
	winner := p.Annotations[pinKey]
	addGeneration(t, c, 8)
	raced := false
	m.Writer = interceptor.NewClient(c, interceptor.Funcs{Patch: func(ctx context.Context, cl client.WithWatch, obj client.Object, patch client.Patch, opts ...client.PatchOption) error {
		if !raced {
			raced = true
			other := new(appsv1.ReplicaSet)
			_ = cl.Get(ctx, client.ObjectKeyFromObject(obj), other)
			other.Annotations = map[string]string{pinKey: winner}
			_ = cl.Update(ctx, other)
			return apierrors.NewConflict(schema.GroupResource{Group: "apps", Resource: "replicasets"}, obj.GetName(), fmt.Errorf("stale"))
		}
		return cl.Patch(ctx, obj, patch, opts...)
	}})
	if err := m.Pin(ctx, p, "default", false); err != nil || p.Annotations[pinKey] != winner {
		t.Fatalf("racing Pod did not adopt the winning revision pin: %v %s", err, p.Annotations[pinKey])
	}
}

func TestCreateHandlerPatchesPodPin(t *testing.T) {
	m, p := setup(t)
	delete(p.Annotations, pinKey)
	data, _ := json.Marshal(p)
	response := (&PodHandler{Mutator: m}).Handle(context.Background(), webhook.Request{AdmissionRequest: admissionv1.AdmissionRequest{Operation: admissionv1.Create, Object: runtime.RawExtension{Raw: data}}})
	found := false
	for _, patch := range response.Patches {
		found = found || strings.Contains(patch.Path, "runtime-generation.brewlet.sh~1python-3.12") || patch.Path == "/metadata/annotations"
	}
	if !response.Allowed || !found {
		t.Fatalf("Create did not pin the Pod: %+v", response)
	}
}
