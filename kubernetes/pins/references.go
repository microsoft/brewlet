// Package pins finds workload objects that pin a runtime generation.
package pins

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/microsoft/brewlet/pkg/node"
	runtimeworkload "github.com/microsoft/brewlet/pkg/workload"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// RevisionKinds are the workload revisions that persist generation pins.
var RevisionKinds = []schema.GroupVersionKind{
	{Group: "apps", Version: "v1", Kind: "ReplicaSetList"},
	{Group: "apps", Version: "v1", Kind: "ControllerRevisionList"},
	{Group: "batch", Version: "v1", Kind: "JobList"},
}

// Reference is one object pinned to a generation of a runtime.
type Reference struct {
	Kind      string
	Namespace string
	Name      string
	UID       types.UID
	Workload  string
	Pin       node.Pin
}

func (r Reference) String() string {
	return fmt.Sprintf("%s %s/%s (generation %d)", r.Kind, r.Namespace, r.Name, r.Pin.Generation)
}

// Revisions lists retained workload revisions with a valid pin for id.
func Revisions(ctx context.Context, reader client.Reader, id string) ([]Reference, error) {
	key := runtimeworkload.RuntimeGenerationAnnotation(id)
	var refs []Reference
	for _, gvk := range RevisionKinds {
		list := new(metav1.PartialObjectMetadataList)
		list.SetGroupVersionKind(gvk)
		if err := reader.List(ctx, list); err != nil {
			return nil, err
		}
		for i := range list.Items {
			obj := &list.Items[i]
			raw, ok := obj.Annotations[key]
			if !ok {
				continue
			}
			pin, err := node.ParsePin(raw, id)
			if err != nil {
				continue
			}
			ref := Reference{Kind: strings.TrimSuffix(gvk.Kind, "List"), Namespace: obj.Namespace, Name: obj.Name, UID: obj.UID, Pin: pin}
			if owner := metav1.GetControllerOf(obj); owner != nil {
				ref.Workload = owner.Kind + "/" + owner.Name
			}
			refs = append(refs, ref)
		}
	}
	return refs, nil
}

// Pods lists non-terminal Pods with a valid pin for id.
func Pods(ctx context.Context, reader client.Reader, id string) ([]Reference, error) {
	key := runtimeworkload.RuntimeGenerationAnnotation(id)
	var list corev1.PodList
	if err := reader.List(ctx, &list); err != nil {
		return nil, err
	}
	var refs []Reference
	for i := range list.Items {
		p := &list.Items[i]
		if p.Status.Phase == corev1.PodSucceeded || p.Status.Phase == corev1.PodFailed {
			continue
		}
		raw, ok := p.Annotations[key]
		if !ok {
			continue
		}
		pin, err := node.ParsePin(raw, id)
		if err != nil {
			continue
		}
		ref := Reference{Kind: "Pod", Namespace: p.Namespace, Name: p.Name, UID: p.UID, Pin: pin}
		if owner := metav1.GetControllerOf(p); owner != nil {
			ref.Workload = owner.Kind + "/" + owner.Name
		}
		refs = append(refs, ref)
	}
	return refs, nil
}

// All lists revisions and non-terminal Pods pinned to id, sorted.
func All(ctx context.Context, reader client.Reader, id string) ([]Reference, error) {
	refs, err := Revisions(ctx, reader, id)
	if err != nil {
		return nil, err
	}
	pods, err := Pods(ctx, reader, id)
	if err != nil {
		return nil, err
	}
	refs = append(refs, pods...)
	slices.SortFunc(refs, func(a, b Reference) int {
		return strings.Compare(a.Namespace+"/"+a.Kind+"/"+a.Name, b.Namespace+"/"+b.Kind+"/"+b.Name)
	})
	return refs, nil
}

// Describe renders up to limit references for an error message.
func Describe(refs []Reference, limit int) string {
	parts := make([]string, 0, min(len(refs), limit))
	for i, r := range refs {
		if i == limit {
			break
		}
		parts = append(parts, r.String())
	}
	s := strings.Join(parts, ", ")
	if len(refs) > limit {
		s += fmt.Sprintf(" and %d more", len(refs)-limit)
	}
	return s
}
