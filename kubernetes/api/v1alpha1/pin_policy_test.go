package v1alpha1

import (
	"bytes"
	"context"
	"encoding/json"
	"os/exec"
	"testing"

	celtypes "github.com/google/cel-go/common/types"
	admissionv1 "k8s.io/api/admissionregistration/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	kyaml "k8s.io/apimachinery/pkg/util/yaml"
	"k8s.io/apiserver/pkg/admission"
	plugincel "k8s.io/apiserver/pkg/admission/plugin/cel"
	"k8s.io/apiserver/pkg/admission/plugin/policy/validating"
	celconfig "k8s.io/apiserver/pkg/apis/cel"
	"k8s.io/apiserver/pkg/authentication/user"
	"k8s.io/apiserver/pkg/cel/environment"
)

func TestRuntimePinPolicy(t *testing.T) {
	requireHelm(t)
	out, err := exec.Command("helm", "template", "test", "../../charts/brewlet",
		"--namespace", "brewlet-system", "--show-only", "templates/pin-policy.yaml").CombinedOutput()
	if err != nil {
		t.Fatalf("template: %v: %s", err, out)
	}
	var policy admissionv1.ValidatingAdmissionPolicy
	if err := kyaml.NewYAMLOrJSONDecoder(bytes.NewReader(out), 4096).Decode(&policy); err != nil {
		t.Fatal(err)
	}
	compiler, err := plugincel.NewCompositedCompiler(environment.MustBaseEnvSet(environment.DefaultCompatibilityVersion()))
	if err != nil {
		t.Fatal(err)
	}
	options := plugincel.OptionalVariableDeclarations{}
	for _, v := range policy.Spec.Variables {
		result := compiler.CompileAndStoreVariable(&validating.Variable{Name: v.Name, Expression: v.Expression}, options, environment.NewExpressions)
		if result.Error != nil {
			t.Fatal(result.Error)
		}
	}
	var expressions []plugincel.ExpressionAccessor
	for _, v := range policy.Spec.Validations {
		expressions = append(expressions, &validating.ValidationCondition{Expression: v.Expression})
	}
	evaluator := compiler.CompileCondition(expressions, options, environment.NewExpressions)
	if errors := evaluator.CompilationErrors(); len(errors) != 0 {
		t.Fatal(errors)
	}

	const pin = "runtime-generation.brewlet.sh/python-3"
	const owner = "runtime-owner.brewlet.sh/python-3"
	const value = `{"id":"python-3","inventoryUID":"epoch","generation":1,"digest":"sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"}`
	for _, resource := range []string{"replicasets", "controllerrevisions", "jobs", "pods", "deployments"} {
		for _, scenario := range []string{
			"add", "rebind", "rebind-with-other-runtime", "wrong-owner", "change-pin", "remove-pin", "remove-owner",
			"change-content", "change-status", "change-label", "change-controller", "unrelated-annotation",
			"non-admission-pin", "non-admission-owner", "ordinary-update", "deployment-cleanup",
		} {
			t.Run(resource+"/"+scenario, func(t *testing.T) {
				group, version, kind := "apps", "v1", "ReplicaSet"
				contentKey := "spec"
				switch resource {
				case "controllerrevisions":
					kind, contentKey = "ControllerRevision", "data"
				case "jobs":
					group, kind = "batch", "Job"
				case "pods":
					group, kind = "", "Pod"
				case "deployments":
					kind = "Deployment"
				}
				apiVersion := version
				if group != "" {
					apiVersion = group + "/" + version
				}
				old := &unstructured.Unstructured{Object: map[string]any{
					"apiVersion": apiVersion, "kind": kind,
					"metadata": map[string]any{
						"name": "revision", "namespace": "apps", "uid": "revision-uid",
						"annotations": map[string]any{pin: value, owner: "previous-owner"},
						"ownerReferences": []any{map[string]any{
							"apiVersion": "apps/v1", "kind": "Deployment", "name": "controller",
							"uid": "controller-uid", "controller": true,
						}},
					},
					contentKey: map[string]any{"template": map[string]any{"image": "original"}},
				}}
				next := old.DeepCopy()
				annotations := next.GetAnnotations()
				username := "system:serviceaccount:brewlet-system:brewlet-admission"
				allowed := false
				revision := resource == "replicasets" || resource == "controllerrevisions" || resource == "jobs"
				uid := "controller-uid"
				if resource == "jobs" {
					uid = "revision-uid"
				}
				annotations[owner] = uid
				switch scenario {
				case "add":
					old.SetAnnotations(nil)
					allowed = revision
				case "rebind":
					allowed = revision
				case "rebind-with-other-runtime":
					other := old.GetAnnotations()
					other["runtime-generation.brewlet.sh/other"] = value
					other["runtime-owner.brewlet.sh/other"] = "previous-owner"
					old.SetAnnotations(other)
					annotations["runtime-generation.brewlet.sh/other"] = value
					annotations["runtime-owner.brewlet.sh/other"] = "previous-owner"
					allowed = revision
				case "wrong-owner":
					annotations[owner] = "forged"
				case "change-pin":
					annotations[pin] = value + " "
				case "remove-pin":
					delete(annotations, pin)
				case "remove-owner":
					delete(annotations, owner)
				case "change-content":
					next.Object[contentKey] = map[string]any{"template": map[string]any{"image": "changed"}}
				case "change-status":
					next.Object["status"] = map[string]any{"replicas": int64(5)}
				case "change-label":
					next.SetLabels(map[string]string{"new": "label"})
				case "change-controller":
					next.SetOwnerReferences([]metav1.OwnerReference{{UID: "forged"}})
				case "unrelated-annotation":
					annotations["example.com/other"] = "changed"
				case "non-admission-pin":
					username = "ordinary-user"
					annotations[pin] = "forged"
				case "non-admission-owner":
					username = "ordinary-user"
				case "ordinary-update":
					username = "ordinary-user"
					annotations = old.GetAnnotations()
					annotations["example.com/other"] = "changed"
					allowed = resource != "deployments"
				case "deployment-cleanup":
					username = "ordinary-user"
					annotations = map[string]string{"example.com/other": "retained"}
					allowed = resource == "deployments"
				}
				next.SetAnnotations(annotations)
				gvk := schema.GroupVersionKind{Group: group, Version: version, Kind: kind}
				gvr := schema.GroupVersionResource{Group: group, Version: version, Resource: resource}
				attr := admission.NewAttributesRecord(next, old, gvk, "apps", "revision", gvr, "",
					admission.Update, nil, false, &user.DefaultInfo{Name: username})
				versioned := &admission.VersionedAttributes{Attributes: attr, VersionedKind: gvk,
					VersionedObject: admission.NewLazyObject(next), VersionedOldObject: admission.NewLazyObject(old)}
				request := plugincel.CreateAdmissionRequest(attr,
					metav1.GroupVersionResource{Group: group, Version: version, Resource: resource},
					metav1.GroupVersionKind{Group: group, Version: version, Kind: kind})
				results, _, err := evaluator.ForInput(context.Background(), versioned, request,
					plugincel.OptionalVariableBindings{}, nil, celconfig.RuntimeCELCostBudget)
				if err != nil {
					t.Fatal(err)
				}
				got := true
				for _, result := range results {
					if result.Error != nil {
						t.Fatalf("CEL evaluation error: %v", result.Error)
					}
					got = got && result.EvalResult == celtypes.True
				}
				if got != allowed {
					data, _ := json.Marshal(next)
					t.Fatalf("allowed = %t, want %t; object %s; results %+v", got, allowed, data, results)
				}
			})
		}
	}
}
