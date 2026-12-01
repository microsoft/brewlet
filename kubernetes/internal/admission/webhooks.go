package admission

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"

	api "github.com/microsoft/brewlet/kubernetes/api/v1alpha1"
	"github.com/microsoft/brewlet/kubernetes/pins"
	"github.com/microsoft/brewlet/kubernetes/policy"
	"github.com/microsoft/brewlet/pkg/workload"
	admissionv1 "k8s.io/api/admission/v1"
	corev1 "k8s.io/api/core/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	webhook "sigs.k8s.io/controller-runtime/pkg/webhook/admission"
)

type PodHandler struct{ Mutator *PodMutator }

func (h *PodHandler) Handle(ctx context.Context, req webhook.Request) webhook.Response {
	if req.Operation != admissionv1.Create && req.Operation != admissionv1.Update {
		return webhook.Allowed("not an executable pod mutation")
	}
	if req.Operation == admissionv1.Update && req.SubResource != "ephemeralcontainers" {
		return webhook.Allowed("ordinary pod updates do not create executable containers")
	}
	p := new(corev1.Pod)
	if err := json.Unmarshal(req.Object.Raw, p); err != nil {
		return webhook.Errored(http.StatusBadRequest, err)
	}
	if req.Operation == admissionv1.Update {
		return h.ephemeralUpdate(ctx, req, p)
	}
	warnings, err := h.Mutator.Mutate(ctx, p)
	if err == nil {
		namespace := req.Namespace
		if namespace == "" {
			namespace = p.Namespace
		}
		err = h.Mutator.Pin(ctx, p, namespace, req.DryRun != nil && *req.DryRun)
	}
	if err != nil {
		var outage *InventoryUnavailable
		if errors.As(err, &outage) {
			// A Brewlet Pod cannot start without an exact generation pin, so an
			// inventory outage fails closed and the creator retries.
			return webhook.Errored(http.StatusServiceUnavailable, outage)
		}
		return webhook.Denied(err.Error())
	}
	data, err := json.Marshal(p)
	if err != nil {
		return webhook.Errored(http.StatusInternalServerError, err)
	}
	resp := webhook.PatchResponseFromRaw(req.Object.Raw, data)
	return resp.WithWarnings(warnings...)
}

// DeploymentPinHandler drops revision pin and owner metadata from Deployments,
// without changing Pod template annotations.
// `kubectl rollout undo` copies the target ReplicaSet's annotations onto the
// Deployment; the ReplicaSet keeps its own pin, so the copy is discarded rather
// than letting the immutable-pin policy reject the rollback (§7.3).
type DeploymentPinHandler struct{}

func (DeploymentPinHandler) Handle(_ context.Context, req webhook.Request) webhook.Response {
	obj := map[string]any{}
	if err := json.Unmarshal(req.Object.Raw, &obj); err != nil {
		return webhook.Errored(http.StatusBadRequest, err)
	}
	meta, _ := obj["metadata"].(map[string]any)
	annotations, _ := meta["annotations"].(map[string]any)
	removed := 0
	for k := range annotations {
		if strings.HasPrefix(k, workload.RuntimeGenerationPrefix) || strings.HasPrefix(k, workload.RuntimeOwnerPrefix) {
			delete(annotations, k)
			removed++
		}
	}
	if removed == 0 {
		return webhook.Allowed("no runtime generation pins")
	}
	data, err := json.Marshal(obj)
	if err != nil {
		return webhook.Errored(http.StatusInternalServerError, err)
	}
	return webhook.PatchResponseFromRaw(req.Object.Raw, data).WithWarnings(
		"runtime generation pin and owner annotations were removed from the Deployment; pins live on its ReplicaSets")
}

type InventoryHandler struct {
	Reader             client.Reader
	AllowedMirrorHosts []string
	Runtime            bool
	Evidence           bool
}

func (h *InventoryHandler) Handle(ctx context.Context, req webhook.Request) webhook.Response {
	if req.Operation == admissionv1.Delete && h.Runtime {
		old := new(api.RuntimeImage)
		if err := json.Unmarshal(req.OldObject.Raw, old); err != nil {
			return webhook.Errored(http.StatusBadRequest, err)
		}
		refs, err := h.epochReferences(ctx, old, nil)
		if err != nil {
			return webhook.Errored(http.StatusServiceUnavailable, err)
		}
		if len(refs) > 0 {
			return webhook.Denied(fmt.Sprintf("RuntimeImageReferenced: RuntimeImage %s cannot be deleted while workloads pin its generations: %s; roll those workloads to another runtime first", old.Name, pins.Describe(refs, maxListedReferences)))
		}
		return webhook.Allowed("unreferenced runtime; finalizers coordinate revocation and cleanup")
	}
	if req.Operation == admissionv1.Delete {
		if h.Evidence {
			e := new(api.NodeRetirementEvidence)
			if err := json.Unmarshal(req.OldObject.Raw, e); err != nil {
				return webhook.Errored(http.StatusBadRequest, err)
			}
			if e.Status.AcceptedAt != nil {
				return webhook.Denied("accepted/resolved external retirement evidence must be retained")
			}
		}
		return webhook.Allowed("finalizers coordinate revocation and cleanup")
	}
	if h.Evidence {
		e := new(api.NodeRetirementEvidence)
		if err := json.Unmarshal(req.Object.Raw, e); err != nil {
			return webhook.Errored(http.StatusBadRequest, err)
		}
		var old *api.NodeRetirementEvidence
		if req.Operation == admissionv1.Update {
			old = new(api.NodeRetirementEvidence)
			if err := json.Unmarshal(req.OldObject.Raw, old); err != nil {
				return webhook.Errored(http.StatusBadRequest, err)
			}
		}
		if err := policy.Evidence(e, old); err != nil {
			return webhook.Denied(err.Error())
		}
	} else if h.Runtime {
		r := new(api.RuntimeImage)
		if err := json.Unmarshal(req.Object.Raw, r); err != nil {
			return webhook.Errored(http.StatusBadRequest, err)
		}
		var old *api.RuntimeImage
		if req.Operation == admissionv1.Update {
			old = new(api.RuntimeImage)
			if err := json.Unmarshal(req.OldObject.Raw, old); err != nil {
				return webhook.Errored(http.StatusBadRequest, err)
			}
		}
		if err := policy.Runtime(r, old); err != nil {
			return webhook.Denied(err.Error())
		}
		if resp, denied := h.validateRevocation(ctx, r, old); denied {
			return resp
		}
	} else {
		p := new(api.NodeProfile)
		if err := json.Unmarshal(req.Object.Raw, p); err != nil {
			return webhook.Errored(http.StatusBadRequest, err)
		}
		var all api.NodeProfileList
		if err := h.Reader.List(ctx, &all); err != nil {
			return webhook.Errored(http.StatusServiceUnavailable, err)
		}
		if err := policy.Profile(p, all.Items, h.AllowedMirrorHosts); err != nil {
			return webhook.Denied(err.Error())
		}
	}
	return webhook.Allowed("valid inventory")
}

const maxListedReferences = 10

// validateRevocation rejects revoking a generation that was never allocated or
// that a retained workload revision or live Pod still pins.
func (h *InventoryHandler) validateRevocation(ctx context.Context, r, old *api.RuntimeImage) (webhook.Response, bool) {
	allocated := r.Status.Generation
	previous := map[int64]bool{}
	if old != nil {
		allocated = max(allocated, old.Status.Generation)
		for _, g := range old.Spec.RevokedGenerations {
			previous[g] = true
		}
	}
	added := map[int64]bool{}
	for _, g := range r.Spec.RevokedGenerations {
		if previous[g] {
			continue
		}
		if g > allocated {
			return webhook.Denied(fmt.Sprintf("revokedGenerations: generation %d has not been allocated (status.generation is %d)", g, allocated)), true
		}
		added[g] = true
	}
	if len(added) == 0 || old == nil {
		return webhook.Response{}, false
	}
	refs, err := h.epochReferences(ctx, old, added)
	if err != nil {
		return webhook.Errored(http.StatusServiceUnavailable, err), true
	}
	if len(refs) > 0 {
		return webhook.Denied(fmt.Sprintf("RuntimeImageReferenced: cannot revoke a generation of %s that workloads still pin: %s; roll those workloads forward first", old.Name, pins.Describe(refs, maxListedReferences))), true
	}
	return webhook.Response{}, false
}

// epochReferences lists revisions and live Pods pinned to im's epoch, limited
// to generations when it is non-nil.
func (h *InventoryHandler) epochReferences(ctx context.Context, im *api.RuntimeImage, generations map[int64]bool) ([]pins.Reference, error) {
	all, err := pins.All(ctx, h.Reader, im.Name)
	if err != nil {
		return nil, err
	}
	refs := all[:0]
	for _, ref := range all {
		if ref.Pin.InventoryUID == string(im.UID) && (generations == nil || generations[ref.Pin.Generation]) {
			refs = append(refs, ref)
		}
	}
	return refs, nil
}
