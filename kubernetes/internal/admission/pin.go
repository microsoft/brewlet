package admission

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	api "github.com/microsoft/brewlet/kubernetes/api/v1alpha1"
	"github.com/microsoft/brewlet/kubernetes/policy"
	"github.com/microsoft/brewlet/pkg/node"
	"github.com/microsoft/brewlet/pkg/workload"
	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

const pinConflictRetries = 5

// pinRuntimes reads the approved inventory for every runtime the Pod selects.
func (m *PodMutator) pinRuntimes(ctx context.Context, p *corev1.Pod) (map[string]*api.RuntimeImage, error) {
	selections, err := workload.ActiveSelections(p.Annotations, containerNames(p))
	if err != nil {
		return nil, err
	}
	out := map[string]*api.RuntimeImage{}
	for _, id := range workload.DistinctRuntimeIDs(selections) {
		r := new(api.RuntimeImage)
		if err := m.Reader.Get(ctx, client.ObjectKey{Name: id}, r); err != nil {
			if !apierrors.IsNotFound(err) {
				return nil, &InventoryUnavailable{Cause: err}
			}
			return nil, fmt.Errorf("UnknownRuntimeImage: %w", err)
		}
		if !policy.Approved(r) {
			return nil, fmt.Errorf("UnknownRuntimeImage: inventory is not approved for its current source")
		}
		out[id] = r
	}
	return out, nil
}

// checkPin verifies that a retained pin can still start.
func checkPin(pin node.Pin, r *api.RuntimeImage) error {
	if pin.InventoryUID != string(r.UID) {
		return fmt.Errorf("RuntimeImageEpochMismatch: %s is pinned to a replaced inventory epoch", pin.ID)
	}
	if r.GenerationRevoked(pin.Generation) {
		return fmt.Errorf("RuntimeImageRevoked: %s generation %d is permanently revoked; roll forward to a new revision", pin.ID, pin.Generation)
	}
	g, ok := r.GenerationRecord(pin.Generation)
	if !ok {
		return fmt.Errorf("RuntimeGenerationUnavailable: %s generation %d is no longer retained; roll forward to a new revision", pin.ID, pin.Generation)
	}
	if g.Digest != pin.Digest {
		return fmt.Errorf("InvalidRuntimeGeneration: %s generation %d digest does not match inventory", pin.ID, pin.Generation)
	}
	return nil
}

func latestPin(r *api.RuntimeImage, allowClosed bool) (node.Pin, error) {
	if r.Spec.Admission == api.RuntimeAdmissionClosed && !allowClosed {
		return node.Pin{}, fmt.Errorf("RuntimeImageClosed: %s is closed to new workloads", r.Name)
	}
	g, ok := r.ApprovedTargetGeneration()
	if !ok {
		if r.GenerationRevoked(r.Status.Generation) {
			return node.Pin{}, fmt.Errorf("RuntimeImageRevoked: %s target generation %d is permanently revoked; approve a new generation before creating a revision", r.Name, r.Status.Generation)
		}
		return node.Pin{}, fmt.Errorf("RuntimeGenerationUnavailable: %s has no retained approved target generation", r.Name)
	}
	return node.Pin{ID: r.Name, InventoryUID: string(r.UID), Generation: g.Generation, Digest: g.Digest}, nil
}

type retainedRevisionCache struct {
	replicaSets         *appsv1.ReplicaSetList
	controllerRevisions *appsv1.ControllerRevisionList
}

func revisionOwnerUID(revision client.Object) string {
	switch revision.(type) {
	case *appsv1.ReplicaSet, *appsv1.ControllerRevision:
		if owner := metav1.GetControllerOf(revision); owner != nil {
			return string(owner.UID)
		}
		if rs, ok := revision.(*appsv1.ReplicaSet); ok {
			return string(rs.UID)
		}
	}
	return string(revision.GetUID())
}

// priorWorkloadPin reports whether another retained revision of the same
// workload UID already carries a valid pin for this epoch.
func (m *PodMutator) priorWorkloadPin(ctx context.Context, revision client.Object, r *api.RuntimeImage, cache *retainedRevisionCache) (bool, error) {
	ownerUID := revisionOwnerUID(revision)
	if ownerUID == "" {
		return false, nil
	}
	matches := func(obj client.Object) bool {
		raw, ok := obj.GetAnnotations()[workload.RuntimeGenerationAnnotation(r.Name)]
		if !ok {
			return false
		}
		pin, err := node.ParsePin(raw, r.Name)
		return err == nil && obj.GetAnnotations()[workload.RuntimeOwnerPrefix+r.Name] == ownerUID && checkPin(pin, r) == nil
	}
	switch rev := revision.(type) {
	case *appsv1.ReplicaSet:
		if cache.replicaSets == nil {
			cache.replicaSets = new(appsv1.ReplicaSetList)
			if err := m.Reader.List(ctx, cache.replicaSets, client.InNamespace(rev.Namespace)); err != nil {
				return false, &InventoryUnavailable{Cause: err}
			}
		}
		for i := range cache.replicaSets.Items {
			sibling := &cache.replicaSets.Items[i]
			if sibling.UID != rev.UID && revisionOwnerUID(sibling) == ownerUID && matches(sibling) {
				return true, nil
			}
		}
	case *appsv1.ControllerRevision:
		if cache.controllerRevisions == nil {
			cache.controllerRevisions = new(appsv1.ControllerRevisionList)
			if err := m.Reader.List(ctx, cache.controllerRevisions, client.InNamespace(rev.Namespace)); err != nil {
				return false, &InventoryUnavailable{Cause: err}
			}
		}
		for i := range cache.controllerRevisions.Items {
			sibling := &cache.controllerRevisions.Items[i]
			if sibling.UID != rev.UID && revisionOwnerUID(sibling) == ownerUID && matches(sibling) {
				return true, nil
			}
		}
	}
	return false, nil
}

func encodePin(p node.Pin) string {
	data, _ := json.Marshal(p)
	return string(data)
}

// revisionObject returns the object that represents the Pod's immutable
// workload revision, or nil for a standalone Pod.
func (m *PodMutator) revisionObject(ctx context.Context, p *corev1.Pod, namespace string) (client.Object, error) {
	owner := metav1.GetControllerOf(p)
	if owner == nil {
		return nil, nil
	}
	get := func(obj client.Object, name string) error {
		if err := m.Reader.Get(ctx, client.ObjectKey{Namespace: namespace, Name: name}, obj); err != nil {
			if apierrors.IsNotFound(err) {
				return fmt.Errorf("UnsupportedWorkloadController: revision %s not found", name)
			}
			return &InventoryUnavailable{Cause: err}
		}
		return nil
	}
	switch {
	case owner.Kind == "ReplicaSet" && strings.HasPrefix(owner.APIVersion, "apps/"):
		rs := new(appsv1.ReplicaSet)
		if err := get(rs, owner.Name); err != nil {
			return nil, err
		}
		if rs.UID != owner.UID {
			return nil, fmt.Errorf("UnsupportedWorkloadController: ReplicaSet identity changed")
		}
		// Any controller (Deployment, Argo Rollout, ...) that owns the
		// ReplicaSet inherits revision pinning: the ReplicaSet is the revision.
		return rs, nil
	case (owner.Kind == "StatefulSet" || owner.Kind == "DaemonSet") && strings.HasPrefix(owner.APIVersion, "apps/"):
		hash := p.Labels[appsv1.ControllerRevisionHashLabelKey]
		if hash == "" {
			return nil, fmt.Errorf("UnsupportedWorkloadController: %s Pod lacks %s", owner.Kind, appsv1.ControllerRevisionHashLabelKey)
		}
		names := []string{hash}
		if owner.Kind == "DaemonSet" && !strings.HasPrefix(hash, owner.Name+"-") {
			names = []string{owner.Name + "-" + hash}
		}
		for _, name := range names {
			cr := new(appsv1.ControllerRevision)
			if err := get(cr, name); err != nil {
				return nil, err
			}
			if o := metav1.GetControllerOf(cr); o == nil || o.UID != owner.UID {
				return nil, fmt.Errorf("UnsupportedWorkloadController: ControllerRevision %s is not owned by %s", name, owner.Name)
			}
			return cr, nil
		}
	case owner.Kind == "Job" && strings.HasPrefix(owner.APIVersion, "batch/"):
		job := new(batchv1.Job)
		if err := get(job, owner.Name); err != nil {
			return nil, err
		}
		if job.UID != owner.UID {
			return nil, fmt.Errorf("UnsupportedWorkloadController: Job identity changed")
		}
		return job, nil
	}
	return nil, fmt.Errorf("UnsupportedWorkloadController: %s %s cannot hold runtime generation pins", owner.APIVersion, owner.Kind)
}

// Pin records the exact runtime generation of every selected ID on the Pod.
// A controlled Pod reuses the pin retained on its workload revision; the first
// Pod of a new revision pins the latest approved, non-revoked generation and
// persists it on the revision, so later replicas, restarts and rollbacks to
// that revision start the same bytes.
func (m *PodMutator) Pin(ctx context.Context, p *corev1.Pod, namespace string, dryRun bool) error {
	runtimes, err := m.pinRuntimes(ctx, p)
	if err != nil {
		return err
	}
	if p.Annotations == nil {
		p.Annotations = map[string]string{}
	}
	for k := range p.Annotations {
		if strings.HasPrefix(k, workload.RuntimeGenerationPrefix) || strings.HasPrefix(k, workload.RuntimeOwnerPrefix) {
			delete(p.Annotations, k)
		}
	}
	if len(runtimes) == 0 {
		return nil
	}
	cache := &retainedRevisionCache{}
	for attempt := 0; ; attempt++ {
		revision, err := m.revisionObject(ctx, p, namespace)
		if err != nil {
			return err
		}
		pins := map[string]node.Pin{}
		missing := map[string]string{}
		for id, r := range runtimes {
			ownerUID := ""
			if revision != nil {
				ownerUID = revisionOwnerUID(revision)
			}
			if revision != nil {
				if raw, ok := revision.GetAnnotations()[workload.RuntimeGenerationAnnotation(id)]; ok {
					pin, err := node.ParsePin(raw, id)
					if err != nil {
						return err
					}
					if err := checkPin(pin, r); err != nil {
						return err
					}
					ownerKey := workload.RuntimeOwnerPrefix + id
					if r.Spec.Admission == api.RuntimeAdmissionClosed && revision.GetAnnotations()[ownerKey] != ownerUID {
						return fmt.Errorf("RuntimeImageClosed: %s pin belongs to a different workload UID", r.Name)
					}
					if r.Spec.Admission != api.RuntimeAdmissionClosed && ownerUID != "" && revision.GetAnnotations()[ownerKey] != ownerUID {
						missing[ownerKey] = ownerUID
					}
					pins[id] = pin
					continue
				}
			}
			allowClosed := false
			if r.Spec.Admission == api.RuntimeAdmissionClosed && revision != nil {
				allowClosed, err = m.priorWorkloadPin(ctx, revision, r, cache)
				if err != nil {
					return err
				}
			}
			pin, err := latestPin(r, allowClosed)
			if err != nil {
				return err
			}
			pins[id] = pin
			missing[workload.RuntimeGenerationAnnotation(id)] = encodePin(pin)
			if revision != nil {
				missing[workload.RuntimeOwnerPrefix+id] = ownerUID
			}
		}
		if revision != nil && len(missing) > 0 && !dryRun {
			if m.Writer == nil {
				return &InventoryUnavailable{Cause: fmt.Errorf("no revision writer configured")}
			}
			patch, _ := json.Marshal(map[string]any{"metadata": map[string]any{
				"uid": revision.GetUID(), "resourceVersion": revision.GetResourceVersion(), "annotations": missing,
			}})
			if err := m.Writer.Patch(ctx, revision, client.RawPatch(types.MergePatchType, patch)); err != nil {
				if apierrors.IsConflict(err) && attempt < pinConflictRetries {
					// Another Pod of this revision pinned concurrently; adopt
					// its decision on the next read.
					continue
				}
				return &InventoryUnavailable{Cause: fmt.Errorf("persist revision pin: %w", err)}
			}
		}
		for id, pin := range pins {
			p.Annotations[workload.RuntimeGenerationAnnotation(id)] = encodePin(pin)
		}
		return nil
	}
}

// ephemeralPin requires a new ephemeral executable to use a runtime the Pod
// already pinned at creation. Pod pins are immutable.
func ephemeralPin(p *corev1.Pod, r *api.RuntimeImage) error {
	pin, err := node.ParsePin(p.Annotations[workload.RuntimeGenerationAnnotation(r.Name)], r.Name)
	if err != nil {
		return fmt.Errorf("RuntimeGenerationPinMissing: ephemeral containers may only use runtimes pinned when the Pod was created")
	}
	return checkPin(pin, r)
}
