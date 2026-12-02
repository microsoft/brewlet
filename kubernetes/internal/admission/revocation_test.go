package admission

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	api "github.com/microsoft/brewlet/kubernetes/api/v1alpha1"
	admissionv1 "k8s.io/api/admission/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
	webhook "sigs.k8s.io/controller-runtime/pkg/webhook/admission"
)

func runtimeRequest(t *testing.T, op admissionv1.Operation, obj, old *api.RuntimeImage) webhook.Request {
	t.Helper()
	raw := func(o *api.RuntimeImage) runtime.RawExtension {
		if o == nil {
			return runtime.RawExtension{}
		}
		b, err := json.Marshal(o)
		if err != nil {
			t.Fatal(err)
		}
		return runtime.RawExtension{Raw: b}
	}
	return webhook.Request{AdmissionRequest: admissionv1.AdmissionRequest{Operation: op, Object: raw(obj), OldObject: raw(old)}}
}

func TestRuntimeImageReferencedByRevisionCannotBeRevokedOrDeleted(t *testing.T) {
	ctx := context.Background()
	m, pod := setup(t)
	h := &InventoryHandler{Reader: m.Reader, Runtime: true}
	old := new(api.RuntimeImage)
	if err := m.Reader.Get(ctx, client.ObjectKey{Name: "python-3.12"}, old); err != nil {
		t.Fatal(err)
	}
	rs := replicaSet(t, m.Reader.(client.Client), "web-1", map[string]string{pinKey: pod.Annotations[pinKey]})

	if resp := h.Handle(ctx, runtimeRequest(t, admissionv1.Delete, nil, old)); resp.Allowed || !strings.Contains(resp.Result.Message, "RuntimeImageReferenced") || !strings.Contains(resp.Result.Message, "ReplicaSet default/web-1") {
		t.Fatalf("referenced runtime deleted: %+v", resp.Result)
	}
	revoked := old.DeepCopy()
	revoked.Spec.RevokedGenerations = []int64{7}
	if resp := h.Handle(ctx, runtimeRequest(t, admissionv1.Update, revoked, old)); resp.Allowed || !strings.Contains(resp.Result.Message, "RuntimeImageReferenced") {
		t.Fatalf("referenced generation revoked: %+v", resp.Result)
	}
	unallocated := old.DeepCopy()
	unallocated.Spec.RevokedGenerations = []int64{8}
	if resp := h.Handle(ctx, runtimeRequest(t, admissionv1.Update, unallocated, old)); resp.Allowed || !strings.Contains(resp.Result.Message, "not been allocated") {
		t.Fatalf("unallocated generation revoked: %+v", resp.Result)
	}

	if err := m.Writer.Delete(ctx, rs); err != nil {
		t.Fatal(err)
	}
	if resp := h.Handle(ctx, runtimeRequest(t, admissionv1.Update, revoked, old)); !resp.Allowed {
		t.Fatalf("unreferenced generation not revocable: %+v", resp.Result)
	}
	if resp := h.Handle(ctx, runtimeRequest(t, admissionv1.Delete, nil, old)); !resp.Allowed {
		t.Fatalf("unreferenced runtime not deletable: %+v", resp.Result)
	}
}

func TestRuntimeImageReferencedByLivePodCannotBeDeleted(t *testing.T) {
	ctx := context.Background()
	m, pod := setup(t)
	h := &InventoryHandler{Reader: m.Reader, Runtime: true}
	old := new(api.RuntimeImage)
	if err := m.Reader.Get(ctx, client.ObjectKey{Name: "python-3.12"}, old); err != nil {
		t.Fatal(err)
	}
	pod.Name, pod.Namespace = "standalone", "default"
	if err := m.Writer.Create(ctx, pod); err != nil {
		t.Fatal(err)
	}
	if resp := h.Handle(ctx, runtimeRequest(t, admissionv1.Delete, nil, old)); resp.Allowed {
		t.Fatal("runtime deleted while a live Pod pins it")
	}
	// An epoch mismatch is a different runtime lifetime and does not block.
	other := old.DeepCopy()
	other.UID = "recreated"
	if resp := h.Handle(ctx, runtimeRequest(t, admissionv1.Delete, nil, other)); !resp.Allowed {
		t.Fatalf("stale epoch pin blocked deletion: %+v", resp.Result)
	}
}

func TestRevocationGuardOnlyChecksNewlyRevokedGenerations(t *testing.T) {
	ctx := context.Background()
	m, pod := setup(t)
	h := &InventoryHandler{Reader: m.Reader, Runtime: true}
	old := new(api.RuntimeImage)
	if err := m.Reader.Get(ctx, client.ObjectKey{Name: "python-3.12"}, old); err != nil {
		t.Fatal(err)
	}
	old.Status.Generation = 8
	old.Spec.RevokedGenerations = []int64{7}
	// A revision may nevertheless pin a revoked generation (§7.6), for example
	// after admission was bypassed.
	replicaSet(t, m.Reader.(client.Client), "web-7", map[string]string{pinKey: pod.Annotations[pinKey]})

	reapproved := old.DeepCopy()
	reapproved.Spec.ApprovalRevision = 1
	if resp := h.Handle(ctx, runtimeRequest(t, admissionv1.Update, reapproved, old)); !resp.Allowed {
		t.Fatalf("existing revocation re-checked on an unrelated update: %+v", resp.Result)
	}
	revokeEight := old.DeepCopy()
	revokeEight.Spec.RevokedGenerations = []int64{7, 8}
	if resp := h.Handle(ctx, runtimeRequest(t, admissionv1.Update, revokeEight, old)); !resp.Allowed {
		t.Fatalf("unreferenced generation blocked by another generation's pin: %+v", resp.Result)
	}

	pod.Name, pod.Namespace = "web-8", "default"
	pod.Annotations[pinKey] = strings.Replace(pod.Annotations[pinKey], `"generation":7`, `"generation":8`, 1)
	if err := m.Writer.Create(ctx, pod); err != nil {
		t.Fatal(err)
	}
	resp := h.Handle(ctx, runtimeRequest(t, admissionv1.Update, revokeEight, old))
	if resp.Allowed || !strings.Contains(resp.Result.Message, "Pod default/web-8 (generation 8)") || strings.Contains(resp.Result.Message, "web-7") {
		t.Fatalf("revocation denial must list only pins of the newly revoked generation: %+v", resp.Result)
	}
}

func TestRuntimeImageGuardFailsClosedWhenReferencesCannotBeListed(t *testing.T) {
	ctx := context.Background()
	for _, failing := range []string{"revisions", "pods"} {
		t.Run(failing, func(t *testing.T) {
			m, _ := setup(t)
			old := new(api.RuntimeImage)
			if err := m.Reader.Get(ctx, client.ObjectKey{Name: "python-3.12"}, old); err != nil {
				t.Fatal(err)
			}
			reader := interceptor.NewClient(m.Reader.(client.WithWatch), interceptor.Funcs{List: func(ctx context.Context, c client.WithWatch, list client.ObjectList, opts ...client.ListOption) error {
				_, pods := list.(*corev1.PodList)
				if pods == (failing == "pods") {
					return fmt.Errorf("apiserver unavailable")
				}
				return c.List(ctx, list, opts...)
			}})
			h := &InventoryHandler{Reader: reader, Runtime: true}
			revoked := old.DeepCopy()
			revoked.Spec.RevokedGenerations = []int64{7}
			for op, req := range map[string]webhook.Request{
				"delete": runtimeRequest(t, admissionv1.Delete, nil, old),
				"revoke": runtimeRequest(t, admissionv1.Update, revoked, old),
			} {
				if resp := h.Handle(ctx, req); resp.Allowed || resp.Result.Code != http.StatusServiceUnavailable {
					t.Fatalf("%s admitted without a complete reference scan: %+v", op, resp.Result)
				}
			}
		})
	}
}
