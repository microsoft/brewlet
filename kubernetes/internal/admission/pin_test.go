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
	batchv1 "k8s.io/api/batch/v1"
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
const ownerKey = "runtime-owner.brewlet.sh/python-3.12"

func replicaSet(t *testing.T, c client.Client, name string, annotations map[string]string) *appsv1.ReplicaSet {
	t.Helper()
	rs := &appsv1.ReplicaSet{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "default", UID: k8stypes.UID("uid-" + name), Annotations: annotations}}
	if err := c.Create(context.Background(), rs); err != nil {
		t.Fatal(err)
	}
	return rs
}

func deployment(t *testing.T, c client.Client, name string) *appsv1.Deployment {
	t.Helper()
	obj := &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "default", UID: k8stypes.UID("uid-" + name)}}
	if err := c.Create(context.Background(), obj); err != nil {
		t.Fatal(err)
	}
	return obj
}

func ownedBy(p *corev1.Pod, kind, apiVersion string, obj client.Object) {
	p.Namespace = "default"
	p.OwnerReferences = []metav1.OwnerReference{{APIVersion: apiVersion, Kind: kind, Name: obj.GetName(), UID: obj.GetUID(), Controller: ptr(true)}}
}

func revisionOwnedBy(obj client.Object, kind, apiVersion string, owner client.Object) {
	obj.SetNamespace("default")
	obj.SetOwnerReferences([]metav1.OwnerReference{{APIVersion: apiVersion, Kind: kind, Name: owner.GetName(), UID: owner.GetUID(), Controller: ptr(true)}})
}

func podPinOf(t *testing.T, p *corev1.Pod) node.Pin {
	t.Helper()
	pin, err := node.ParsePin(p.Annotations[pinKey], "python-3.12")
	if err != nil {
		t.Fatal(err)
	}
	return pin
}

func pinsWithOwner(t *testing.T, p *corev1.Pod, ownerUID string) map[string]string {
	t.Helper()
	return map[string]string{pinKey: encodePin(podPinOf(t, p)), ownerKey: ownerUID}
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

func closeRuntime(t *testing.T, c client.Client) {
	t.Helper()
	r := new(api.RuntimeImage)
	if err := c.Get(context.Background(), client.ObjectKey{Name: "python-3.12"}, r); err != nil {
		t.Fatal(err)
	}
	r.Spec.Admission = api.RuntimeAdmissionClosed
	r.Generation++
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
	if got := rs.Annotations[ownerKey]; got != string(rs.UID) {
		t.Fatalf("revision pin owner UID = %q, want %q", got, rs.UID)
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

func TestClosedRuntimeDeniesNewWorkloads(t *testing.T) {
	for _, scenario := range []string{"standalone", "job", "deployment"} {
		t.Run(scenario, func(t *testing.T) {
			m, p := setup(t)
			c := m.Reader.(client.Client)
			closeRuntime(t, c)
			delete(p.Annotations, pinKey)
			switch scenario {
			case "job":
				job := &batchv1.Job{ObjectMeta: metav1.ObjectMeta{Name: "job", Namespace: "default", UID: "job-uid"}}
				if err := c.Create(context.Background(), job); err != nil {
					t.Fatal(err)
				}
				ownedBy(p, "Job", "batch/v1", job)
			case "deployment":
				owner := deployment(t, c, "web")
				rs := replicaSet(t, c, "web-new", nil)
				revisionOwnedBy(rs, "Deployment", "apps/v1", owner)
				ownedBy(p, "ReplicaSet", "apps/v1", rs)
			}
			if err := m.Pin(context.Background(), p, "default", false); err == nil || !strings.HasPrefix(err.Error(), "RuntimeImageClosed:") {
				t.Fatalf("closed runtime admitted a new %s: %v", scenario, err)
			}
		})
	}
}

func TestClosedRuntimeAllowsExistingRevisionAndSameWorkloadRollout(t *testing.T) {
	t.Run("existing revision", func(t *testing.T) {
		m, p := setup(t)
		c := m.Reader.(client.Client)
		closeRuntime(t, c)
		rs := replicaSet(t, c, "web-existing", pinsWithOwner(t, p, "uid-web-existing"))
		ownedBy(p, "ReplicaSet", "apps/v1", rs)
		if err := m.Pin(context.Background(), p, "default", false); err != nil || podPinOf(t, p).Generation != 7 {
			t.Fatalf("existing revision pin did not remain usable: %v", err)
		}
	})

	for _, scenario := range []string{"deployment", "rollout", "statefulset"} {
		t.Run(scenario+" retained pin", func(t *testing.T) {
			m, p := setup(t)
			c := m.Reader.(client.Client)
			closeRuntime(t, c)
			var owner client.Object
			var current client.Object
			var previous client.Object
			switch scenario {
			case "deployment", "rollout":
				dep := deployment(t, c, "web")
				owner = dep
				current = &appsv1.ReplicaSet{ObjectMeta: metav1.ObjectMeta{Name: "web-new", UID: "rs-new"}}
				previous = &appsv1.ReplicaSet{ObjectMeta: metav1.ObjectMeta{Name: "web-old", UID: "rs-old", Annotations: pinsWithOwner(t, p, string(owner.GetUID()))}}
				kind, apiVersion := "Deployment", "apps/v1"
				if scenario == "rollout" {
					kind, apiVersion = "Rollout", "argoproj.io/v1alpha1"
				}
				revisionOwnedBy(current, kind, apiVersion, owner)
				revisionOwnedBy(previous, kind, apiVersion, owner)
			case "statefulset":
				ss := &appsv1.StatefulSet{ObjectMeta: metav1.ObjectMeta{Name: "web", Namespace: "default", UID: "statefulset-uid"}}
				if err := c.Create(context.Background(), ss); err != nil {
					t.Fatal(err)
				}
				owner = ss
				current = &appsv1.ControllerRevision{ObjectMeta: metav1.ObjectMeta{Name: "web-new", UID: "rev-new"}}
				previous = &appsv1.ControllerRevision{ObjectMeta: metav1.ObjectMeta{Name: "web-old", UID: "rev-old", Annotations: pinsWithOwner(t, p, string(owner.GetUID()))}}
				revisionOwnedBy(current, "StatefulSet", "apps/v1", owner)
				revisionOwnedBy(previous, "StatefulSet", "apps/v1", owner)
				if err := c.Create(context.Background(), current); err != nil {
					t.Fatal(err)
				}
				if err := c.Create(context.Background(), previous); err != nil {
					t.Fatal(err)
				}
				p.Labels = map[string]string{appsv1.ControllerRevisionHashLabelKey: "web-new"}
			}
			if scenario == "deployment" || scenario == "rollout" {
				if err := c.Create(context.Background(), current); err != nil {
					t.Fatal(err)
				}
				if err := c.Create(context.Background(), previous); err != nil {
					t.Fatal(err)
				}
			}
			switch scenario {
			case "deployment", "rollout":
				ownedBy(p, "ReplicaSet", "apps/v1", current)
			case "statefulset":
				ownedBy(p, "StatefulSet", "apps/v1", owner)
			}
			if err := m.Pin(context.Background(), p, "default", false); err != nil || podPinOf(t, p).Generation != 7 {
				t.Fatalf("new revision of an existing workload could not pin the closed runtime: %v", err)
			}
		})
	}
}

func TestDaemonSetPodPinsItsPrefixedControllerRevision(t *testing.T) {
	m, p := setup(t)
	ctx := context.Background()
	c := m.Reader.(client.Client)
	delete(p.Annotations, pinKey)
	ds := &appsv1.DaemonSet{ObjectMeta: metav1.ObjectMeta{Name: "agent", Namespace: "default", UID: "daemonset-uid"}}
	if err := c.Create(ctx, ds); err != nil {
		t.Fatal(err)
	}
	// DaemonSet Pods label only the hash; the revision is named <ds>-<hash>.
	cr := &appsv1.ControllerRevision{ObjectMeta: metav1.ObjectMeta{Name: "agent-5d8f7b9c4", UID: "rev-uid"}}
	revisionOwnedBy(cr, "DaemonSet", "apps/v1", ds)
	if err := c.Create(ctx, cr); err != nil {
		t.Fatal(err)
	}
	ownedBy(p, "DaemonSet", "apps/v1", ds)
	p.Labels = map[string]string{appsv1.ControllerRevisionHashLabelKey: "5d8f7b9c4"}
	if err := m.Pin(ctx, p, "default", false); err != nil || podPinOf(t, p).Generation != 7 {
		t.Fatalf("DaemonSet Pod could not pin its revision: %v", err)
	}
	_ = c.Get(ctx, client.ObjectKeyFromObject(cr), cr)
	if cr.Annotations[pinKey] != p.Annotations[pinKey] || cr.Annotations[ownerKey] != string(ds.UID) {
		t.Fatalf("DaemonSet revision pin not persisted with the DaemonSet owner: %v", cr.Annotations)
	}
}

func TestClosedRuntimeRequiresSameWorkloadAndInventoryEpoch(t *testing.T) {
	for _, scenario := range []string{"different workload", "different inventory epoch"} {
		t.Run(scenario, func(t *testing.T) {
			m, p := setup(t)
			c := m.Reader.(client.Client)
			closeRuntime(t, c)
			owner := deployment(t, c, "web")
			priorOwner := client.Object(owner)
			if scenario == "different workload" {
				priorOwner = deployment(t, c, "other")
			}
			previousPins := pinsWithOwner(t, p, string(priorOwner.GetUID()))
			if scenario == "different inventory epoch" {
				previousPins[pinKey] = strings.Replace(previousPins[pinKey], `"inventory"`, `"other-epoch"`, 1)
			}
			current := &appsv1.ReplicaSet{ObjectMeta: metav1.ObjectMeta{Name: "web-new", UID: "rs-new"}}
			previous := &appsv1.ReplicaSet{ObjectMeta: metav1.ObjectMeta{Name: "web-old", UID: "rs-old", Annotations: previousPins}}
			revisionOwnedBy(current, "Deployment", "apps/v1", owner)
			revisionOwnedBy(previous, "Deployment", "apps/v1", priorOwner)
			if err := c.Create(context.Background(), current); err != nil {
				t.Fatal(err)
			}
			if err := c.Create(context.Background(), previous); err != nil {
				t.Fatal(err)
			}
			delete(p.Annotations, pinKey)
			ownedBy(p, "ReplicaSet", "apps/v1", current)
			if err := m.Pin(context.Background(), p, "default", false); err == nil || !strings.HasPrefix(err.Error(), "RuntimeImageClosed:") {
				t.Fatalf("unrelated or foreign-epoch revision authorized a new pin: %v", err)
			}
		})
	}
}

func TestClosedRuntimeRejectsReplicaSetAdoptedByDifferentController(t *testing.T) {
	m, p := setup(t)
	ctx := context.Background()
	c := m.Reader.(client.Client)
	closeRuntime(t, c)
	oldOwner := deployment(t, c, "web")
	newOwner := deployment(t, c, "web-recreated")
	rs := replicaSet(t, c, "web-old", pinsWithOwner(t, p, string(oldOwner.UID)))
	revisionOwnedBy(rs, "Deployment", "apps/v1", newOwner)
	if err := c.Update(ctx, rs); err != nil {
		t.Fatal(err)
	}
	ownedBy(p, "ReplicaSet", "apps/v1", rs)
	if err := m.Pin(ctx, p, "default", false); err == nil || !strings.HasPrefix(err.Error(), "RuntimeImageClosed:") {
		t.Fatalf("closed runtime reused a pin after ReplicaSet adoption: %v", err)
	}
}

func TestClosedRuntimeRejectsRevisionPinWithoutOwnerBinding(t *testing.T) {
	m, p := setup(t)
	c := m.Reader.(client.Client)
	closeRuntime(t, c)
	rs := replicaSet(t, c, "web-unbound", map[string]string{pinKey: p.Annotations[pinKey]})
	ownedBy(p, "ReplicaSet", "apps/v1", rs)
	if err := m.Pin(context.Background(), p, "default", false); err == nil || !strings.HasPrefix(err.Error(), "RuntimeImageClosed:") {
		t.Fatalf("closed runtime reused a pin without owner UID: %v", err)
	}
}

func TestOpenRuntimeRebindsOwnerWithoutChangingGenerationPin(t *testing.T) {
	for _, owner := range []string{"", "old-owner"} {
		t.Run(owner, func(t *testing.T) {
			m, p := setup(t)
			c := m.Reader.(client.Client)
			original := p.Annotations[pinKey]
			rs := replicaSet(t, c, "web-adopted", map[string]string{pinKey: original, ownerKey: owner})
			addGeneration(t, c, 8)
			ownedBy(p, "ReplicaSet", "apps/v1", rs)
			if err := m.Pin(context.Background(), p, "default", false); err != nil {
				t.Fatal(err)
			}
			if err := c.Get(context.Background(), client.ObjectKeyFromObject(rs), rs); err != nil {
				t.Fatal(err)
			}
			if rs.Annotations[ownerKey] != string(rs.UID) || rs.Annotations[pinKey] != original || p.Annotations[pinKey] != original {
				t.Fatalf("rebind changed pin or failed to bind owner: %v", rs.Annotations)
			}
		})
	}
}

func TestClosedRuntimeListsReplicaSetsOncePerAdmissionRequest(t *testing.T) {
	m, p := setup(t)
	ctx := context.Background()
	c := m.Reader.(client.WithWatch)
	closeRuntime(t, c)
	owner := deployment(t, c, "web")
	current := &appsv1.ReplicaSet{ObjectMeta: metav1.ObjectMeta{Name: "web-new", UID: "rs-new"}}
	previous := &appsv1.ReplicaSet{ObjectMeta: metav1.ObjectMeta{
		Name: "web-old", UID: "rs-old",
		Annotations: pinsWithOwner(t, p, string(owner.UID)),
	}}
	revisionOwnedBy(current, "Deployment", "apps/v1", owner)
	revisionOwnedBy(previous, "Deployment", "apps/v1", owner)
	if err := c.Create(ctx, current); err != nil {
		t.Fatal(err)
	}
	if err := c.Create(ctx, previous); err != nil {
		t.Fatal(err)
	}
	listCalls := 0
	m.Reader = interceptor.NewClient(c, interceptor.Funcs{List: func(ctx context.Context, cl client.WithWatch, list client.ObjectList, opts ...client.ListOption) error {
		if _, ok := list.(*appsv1.ReplicaSetList); ok {
			listCalls++
		}
		return cl.List(ctx, list, opts...)
	}})
	r := new(api.RuntimeImage)
	if err := m.Reader.Get(ctx, client.ObjectKey{Name: "python-3.12"}, r); err != nil {
		t.Fatal(err)
	}
	cache := &retainedRevisionCache{}
	for range 2 {
		allowed, err := m.priorWorkloadPin(ctx, current, r, cache)
		if err != nil || !allowed {
			t.Fatalf("retained pin lookup = %t, %v", allowed, err)
		}
	}
	if listCalls != 1 {
		t.Fatalf("ReplicaSets listed %d times, want once", listCalls)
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
	winner := pinsWithOwner(t, p, string(rs.UID))
	addGeneration(t, c, 8)
	raced := false
	m.Writer = interceptor.NewClient(c, interceptor.Funcs{Patch: func(ctx context.Context, cl client.WithWatch, obj client.Object, patch client.Patch, opts ...client.PatchOption) error {
		if !raced {
			raced = true
			other := new(appsv1.ReplicaSet)
			_ = cl.Get(ctx, client.ObjectKeyFromObject(obj), other)
			other.Annotations = winner
			_ = cl.Update(ctx, other)
			return apierrors.NewConflict(schema.GroupResource{Group: "apps", Resource: "replicasets"}, obj.GetName(), fmt.Errorf("stale"))
		}
		return cl.Patch(ctx, obj, patch, opts...)
	}})
	if err := m.Pin(ctx, p, "default", false); err != nil || p.Annotations[pinKey] != winner[pinKey] {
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

func TestDeploymentPinHandlerDropsRolloutUndoPins(t *testing.T) {
	d := &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Name: "app", Annotations: map[string]string{
		pinKey: `{"id":"python-3.12","generation":1}`, ownerKey: "copied-owner", "deployment.kubernetes.io/revision": "3"}}}
	raw, _ := json.Marshal(d)
	resp := DeploymentPinHandler{}.Handle(context.Background(), webhook.Request{AdmissionRequest: admissionv1.AdmissionRequest{
		Operation: admissionv1.Update, Object: runtime.RawExtension{Raw: raw}}})
	if !resp.Allowed || len(resp.Patches) != 2 {
		t.Fatalf("response = %+v", resp)
	}
	for _, patch := range resp.Patches {
		if patch.Operation != "remove" || (patch.Path != "/metadata/annotations/runtime-generation.brewlet.sh~1python-3.12" &&
			patch.Path != "/metadata/annotations/runtime-owner.brewlet.sh~1python-3.12") {
			t.Fatalf("unexpected patch: %+v", patch)
		}
	}
}
