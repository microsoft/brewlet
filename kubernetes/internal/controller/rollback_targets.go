package controller

import (
	"context"
	"slices"
	"strings"

	api "github.com/microsoft/brewlet/kubernetes/api/v1alpha1"
	"github.com/microsoft/brewlet/pkg/node"
	runtimeworkload "github.com/microsoft/brewlet/pkg/workload"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

// MaxRollbackTargets bounds status.unavailableRollbackTargets.
const MaxRollbackTargets = 256

var rollbackRevisionKinds = []schema.GroupVersionKind{
	{Group: "apps", Version: "v1", Kind: "ReplicaSetList"},
	{Group: "apps", Version: "v1", Kind: "ControllerRevisionList"},
	{Group: "batch", Version: "v1", Kind: "JobList"},
}

// rollbackTargets lists retained workload revisions whose runtime pin can no
// longer start: a rollback to them fails until the workload rolls forward.
func (r *RuntimeReconciler) rollbackTargets(ctx context.Context, im *api.RuntimeImage) ([]api.RollbackTarget, error) {
	key := runtimeworkload.RuntimeGenerationAnnotation(im.Name)
	out := []api.RollbackTarget{}
	for _, gvk := range rollbackRevisionKinds {
		list := new(metav1.PartialObjectMetadataList)
		list.SetGroupVersionKind(gvk)
		if err := r.Reader.List(ctx, list); err != nil {
			return nil, err
		}
		for _, obj := range list.Items {
			raw, ok := obj.Annotations[key]
			if !ok {
				continue
			}
			pin, err := node.ParsePin(raw, im.Name)
			if err != nil {
				continue
			}
			reason := ""
			switch {
			case pin.InventoryUID != string(im.UID):
				reason = "RuntimeImageEpochMismatch"
			case im.GenerationRevoked(pin.Generation):
				reason = "RuntimeImageRevoked"
			default:
				if g, ok := im.GenerationRecord(pin.Generation); !ok || g.Digest != pin.Digest {
					reason = "RuntimeGenerationUnavailable"
				}
			}
			if reason == "" {
				continue
			}
			t := api.RollbackTarget{Kind: strings.TrimSuffix(gvk.Kind, "List"), Name: obj.Name, Namespace: obj.Namespace, UID: obj.UID, Generation: pin.Generation, Reason: reason}
			if owner := metav1.GetControllerOf(&obj); owner != nil {
				t.Workload = owner.Kind + "/" + owner.Name
			}
			out = append(out, t)
		}
	}
	slices.SortFunc(out, func(a, b api.RollbackTarget) int {
		return strings.Compare(a.Namespace+"/"+a.Kind+"/"+a.Name, b.Namespace+"/"+b.Kind+"/"+b.Name)
	})
	if len(out) > MaxRollbackTargets {
		out = out[:MaxRollbackTargets]
	}
	return out, nil
}

// observeRollbackTargets refreshes status.unavailableRollbackTargets and warns
// on each newly unavailable revision.
func (r *RuntimeReconciler) observeRollbackTargets(ctx context.Context, im *api.RuntimeImage) error {
	targets, err := r.rollbackTargets(ctx, im)
	if err != nil {
		return err
	}
	if len(targets) == 0 {
		targets = nil
	}
	previous := im.Status.UnavailableRollbackTargets
	im.Status.UnavailableRollbackTargets = targets
	if r.Recorder == nil {
		return nil
	}
	for _, t := range targets {
		if slices.ContainsFunc(previous, func(p api.RollbackTarget) bool { return p.UID == t.UID && p.Reason == t.Reason }) {
			continue
		}
		r.Recorder.Eventf(im, corev1.EventTypeWarning, "RollbackTargetUnavailable", "%s %s/%s (%s) is pinned to runtime generation %d: %s; rolling back to it will fail to start, roll forward instead", t.Kind, t.Namespace, t.Name, t.Workload, t.Generation, t.Reason)
	}
	return nil
}
