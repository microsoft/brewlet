package controller

import (
	"context"
	"slices"
	"strings"

	api "github.com/microsoft/brewlet/kubernetes/api/v1alpha1"
	"github.com/microsoft/brewlet/kubernetes/pins"
	corev1 "k8s.io/api/core/v1"
)

// MaxRollbackTargets bounds status.unavailableRollbackTargets.
const MaxRollbackTargets = 256

type rollbackSnapshot struct {
	targets []api.RollbackTarget
	pinned  map[int64]struct{}
	counts  []api.RollbackTargetCount
}

// rollbackSnapshot lists revision and live Pod pins for history retention and
// reports any retained revisions whose pin can no longer start.
func (r *RuntimeReconciler) rollbackSnapshot(ctx context.Context, im *api.RuntimeImage) (rollbackSnapshot, error) {
	result := rollbackSnapshot{pinned: map[int64]struct{}{}}
	counts := map[string]int32{}
	revisions, err := pins.Revisions(ctx, r.Reader, im.Name)
	if err != nil {
		return rollbackSnapshot{}, err
	}
	pods, err := pins.Pods(ctx, r.Reader, im.Name)
	if err != nil {
		return rollbackSnapshot{}, err
	}
	for _, ref := range pods {
		if ref.Pin.InventoryUID == string(im.UID) {
			result.pinned[ref.Pin.Generation] = struct{}{}
		}
	}
	for _, ref := range revisions {
		pin := ref.Pin
		if pin.InventoryUID == string(im.UID) {
			result.pinned[pin.Generation] = struct{}{}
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
		result.targets = append(result.targets, api.RollbackTarget{Kind: ref.Kind, Name: ref.Name, Namespace: ref.Namespace, UID: ref.UID, Workload: ref.Workload, Generation: pin.Generation, Reason: reason})
		counts[reason]++
	}
	slices.SortFunc(result.targets, func(a, b api.RollbackTarget) int {
		return strings.Compare(a.Namespace+"/"+a.Kind+"/"+a.Name, b.Namespace+"/"+b.Kind+"/"+b.Name)
	})
	for reason, count := range counts {
		result.counts = append(result.counts, api.RollbackTargetCount{Reason: reason, Count: count})
	}
	slices.SortFunc(result.counts, func(a, b api.RollbackTargetCount) int {
		return strings.Compare(a.Reason, b.Reason)
	})
	return result, nil
}

func pruneGenerationHistory(im *api.RuntimeImage, pinned map[int64]struct{}) bool {
	if len(im.Status.History) <= api.MaxGenerationHistory {
		return false
	}
	windowStart := len(im.Status.History) - api.MaxGenerationHistory
	history := make([]api.GenerationRecord, 0, len(im.Status.History))
	for i, generation := range im.Status.History {
		if i >= windowStart {
			history = append(history, generation)
			continue
		}
		if _, referenced := pinned[generation.Generation]; referenced {
			history = append(history, generation)
		}
	}
	changed := len(history) != len(im.Status.History)
	im.Status.History = history
	return changed
}

func (r *RuntimeReconciler) pruneGenerationHistory(ctx context.Context, im *api.RuntimeImage) error {
	if len(im.Status.History) <= api.MaxGenerationHistory {
		return nil
	}
	snapshot, err := r.rollbackSnapshot(ctx, im)
	if err != nil {
		return err
	}
	pruneGenerationHistory(im, snapshot.pinned)
	return nil
}

// observeRollbackTargets refreshes status.unavailableRollbackTargets and warns
// on each newly unavailable revision.
func (r *RuntimeReconciler) observeRollbackTargets(ctx context.Context, im *api.RuntimeImage) error {
	snapshot, err := r.rollbackSnapshot(ctx, im)
	if err != nil {
		return err
	}
	pruneGenerationHistory(im, snapshot.pinned)
	targets := snapshot.targets
	truncated := len(targets) > MaxRollbackTargets
	if truncated {
		targets = targets[:MaxRollbackTargets]
	}
	if len(targets) == 0 {
		targets = nil
	}
	previous := im.Status.UnavailableRollbackTargets
	wasTruncated := im.Status.UnavailableRollbackTargetsTruncated
	im.Status.UnavailableRollbackTargets = targets
	im.Status.UnavailableRollbackTargetCounts = snapshot.counts
	im.Status.UnavailableRollbackTargetsTruncated = truncated
	if r.Recorder == nil {
		return nil
	}
	for _, t := range targets {
		if slices.ContainsFunc(previous, func(p api.RollbackTarget) bool { return p.UID == t.UID && p.Reason == t.Reason }) {
			continue
		}
		r.Recorder.Eventf(im, corev1.EventTypeWarning, "RollbackTargetUnavailable", "%s %s/%s (%s) is pinned to runtime generation %d: %s; rolling back to it will fail to start, roll forward instead", t.Kind, t.Namespace, t.Name, t.Workload, t.Generation, t.Reason)
	}
	if truncated && !wasTruncated {
		r.Recorder.Eventf(im, corev1.EventTypeWarning, "RollbackTargetListTruncated", "more than %d retained revisions have unavailable runtime pins; status counts and metrics include all targets, while status.unavailableRollbackTargets lists only the first %d", MaxRollbackTargets, MaxRollbackTargets)
	}
	return nil
}
