package v1alpha1

import (
	"bytes"
	"context"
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

func TestRotationRestartPolicyTriggerPatch(t *testing.T) {
	requireHelm(t)
	out, err := exec.Command("helm", "template", "test", "../../charts/brewlet", "--namespace", "brewlet-system",
		"--set", "operator.rotationRestarts.enabled=true", "--show-only", "templates/restart-policy.yaml").CombinedOutput()
	if err != nil {
		t.Fatalf("template: %v: %s", err, out)
	}
	var policy admissionv1.ValidatingAdmissionPolicy
	decoder := kyaml.NewYAMLOrJSONDecoder(bytes.NewReader(out), 4096)
	for policy.Kind != "ValidatingAdmissionPolicy" {
		policy = admissionv1.ValidatingAdmissionPolicy{}
		if err := decoder.Decode(&policy); err != nil {
			t.Fatal(err)
		}
	}
	compiler, err := plugincel.NewCompositedCompiler(environment.MustBaseEnvSet(environment.DefaultCompatibilityVersion()))
	if err != nil {
		t.Fatal(err)
	}
	options := plugincel.OptionalVariableDeclarations{}
	for _, v := range policy.Spec.Variables {
		if result := compiler.CompileAndStoreVariable(&validating.Variable{Name: v.Name, Expression: v.Expression}, options, environment.NewExpressions); result.Error != nil {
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

	const templateGeneration = "deprecated.daemonset.template.generation"
	for _, tc := range []struct {
		name, kind, resource string
		annotate             func(map[string]any)
		allowed              bool
	}{
		{"deployment trigger", "Deployment", "deployments", nil, true},
		{"daemonset trigger with server template generation", "DaemonSet", "daemonsets", func(a map[string]any) { a[templateGeneration] = "2" }, true},
		{"daemonset trigger with other annotation change", "DaemonSet", "daemonsets", func(a map[string]any) {
			a[templateGeneration] = "2"
			a["example.com/other"] = "changed"
		}, false},
		{"deployment template generation change", "Deployment", "deployments", func(a map[string]any) { a[templateGeneration] = "2" }, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			old := &unstructured.Unstructured{Object: map[string]any{
				"apiVersion": "apps/v1", "kind": tc.kind,
				"metadata": map[string]any{
					"name": "app", "namespace": "apps", "uid": "app-uid",
					"annotations": map[string]any{"brewlet.sh/restart-on-rotation": "true", templateGeneration: "1"},
				},
				"spec": map[string]any{"template": map[string]any{
					"metadata": map[string]any{"annotations": map[string]any{"runtime-image.brewlet.sh/app": "python-3"}},
					"spec": map[string]any{"runtimeClassName": "brewlet",
						"containers": []any{map[string]any{"name": "app", "image": "app"}}},
				}},
			}}
			next := old.DeepCopy()
			_ = unstructured.SetNestedField(next.Object, `{"id":"python-3","inventoryUID":"epoch","generation":2}`,
				"spec", "template", "metadata", "annotations", "runtime-rollout.brewlet.sh/python-3")
			if tc.annotate != nil {
				annotations, _, _ := unstructured.NestedMap(next.Object, "metadata", "annotations")
				tc.annotate(annotations)
				_ = unstructured.SetNestedMap(next.Object, annotations, "metadata", "annotations")
			}
			gvk := schema.GroupVersionKind{Group: "apps", Version: "v1", Kind: tc.kind}
			gvr := schema.GroupVersionResource{Group: "apps", Version: "v1", Resource: tc.resource}
			attr := admission.NewAttributesRecord(next, old, gvk, "apps", "app", gvr, "",
				admission.Update, nil, false, &user.DefaultInfo{Name: "system:serviceaccount:brewlet-system:brewlet-operator"})
			versioned := &admission.VersionedAttributes{Attributes: attr, VersionedKind: gvk,
				VersionedObject: admission.NewLazyObject(next), VersionedOldObject: admission.NewLazyObject(old)}
			request := plugincel.CreateAdmissionRequest(attr,
				metav1.GroupVersionResource{Group: "apps", Version: "v1", Resource: tc.resource},
				metav1.GroupVersionKind{Group: "apps", Version: "v1", Kind: tc.kind})
			results, _, err := evaluator.ForInput(context.Background(), versioned, request,
				plugincel.OptionalVariableBindings{}, nil, celconfig.RuntimeCELCostBudget)
			if err != nil {
				t.Fatal(err)
			}
			got := true
			for i, result := range results {
				if result.Error != nil {
					t.Fatalf("CEL evaluation error: %v", result.Error)
				}
				if result.EvalResult != celtypes.True {
					got = false
					if tc.allowed {
						t.Logf("denied by: %s", policy.Spec.Validations[i].Message)
					}
				}
			}
			if got != tc.allowed {
				t.Fatalf("allowed = %t, want %t", got, tc.allowed)
			}
		})
	}
}
