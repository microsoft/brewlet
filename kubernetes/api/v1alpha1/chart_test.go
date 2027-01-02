package v1alpha1

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"

	admissionv1 "k8s.io/api/admissionregistration/v1"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	nodev1 "k8s.io/api/node/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	kyaml "k8s.io/apimachinery/pkg/util/yaml"
	plugincel "k8s.io/apiserver/pkg/admission/plugin/cel"
	"k8s.io/apiserver/pkg/admission/plugin/policy/validating"
	"k8s.io/apiserver/pkg/cel/environment"
)

func TestChartControlPlaneLinuxNodeSelectors(t *testing.T) {
	requireHelm(t)
	out, err := exec.Command("helm", "template", "test", "../../charts/brewlet", "--namespace", "brewlet-system").CombinedOutput()
	if err != nil {
		t.Fatalf("template: %v: %s", err, out)
	}
	found := map[string]bool{"brewlet-operator": false, "brewlet-admission": false}
	decoder := kyaml.NewYAMLOrJSONDecoder(bytes.NewReader(out), 4096)
	for {
		var doc json.RawMessage
		if err := decoder.Decode(&doc); err == io.EOF {
			break
		} else if err != nil {
			t.Fatal(err)
		}
		var item struct {
			Kind     string
			Metadata struct{ Name string }
		}
		if err := json.Unmarshal(doc, &item); err != nil {
			t.Fatal(err)
		}
		if item.Kind != "Deployment" {
			continue
		}
		if _, ok := found[item.Metadata.Name]; !ok {
			continue
		}
		var deployment appsv1.Deployment
		if err := json.Unmarshal(doc, &deployment); err != nil {
			t.Fatal(err)
		}
		if deployment.Spec.Template.Spec.NodeSelector[corev1.LabelOSStable] != "linux" {
			t.Errorf("%s must select Linux nodes: %v", deployment.Name, deployment.Spec.Template.Spec.NodeSelector)
		}
		found[deployment.Name] = true
	}
	for name, present := range found {
		if !present {
			t.Errorf("%s deployment not rendered", name)
		}
	}
}

func TestRuntimeClassOverhead(t *testing.T) {
	requireHelm(t)
	render := func(args ...string) ([]byte, error) {
		base := []string{"template", "test", "../../charts/brewlet", "--namespace", "brewlet-system"}
		return exec.Command("helm", append(base, args...)...).CombinedOutput()
	}
	decode := func(t *testing.T, data []byte) nodev1.RuntimeClass {
		t.Helper()
		decoder := kyaml.NewYAMLOrJSONDecoder(bytes.NewReader(data), 4096)
		for {
			var item nodev1.RuntimeClass
			if err := decoder.Decode(&item); err != nil {
				t.Fatalf("decode RuntimeClass: %v", err)
			}
			if item.Kind == "RuntimeClass" {
				return item
			}
		}
	}
	raw, err := os.ReadFile("../../deploy/runtimeclass.yaml")
	if err != nil {
		t.Fatal(err)
	}
	defaults := decode(t, raw)
	if defaults.Overhead == nil {
		t.Fatal("raw RuntimeClass has no default overhead")
	}
	for _, tc := range []struct {
		name, cpu, memory string
		override          bool
	}{
		{"defaults", "50m", "64Mi", false},
		{"overrides", "125m", "128Mi", true},
		{"zero-is-explicit", "0", "0", true},
		{"exponent-and-fraction", "1e-3", "1.5Gi", true},
		{"positive-sign", "+.5", "+2Mi", true},
		{"sub-milli-quantity", "1u", "1n", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var args []string
			if tc.override {
				args = []string{"--set-string", "runtimeClass.overhead.cpu=" + tc.cpu,
					"--set-string", "runtimeClass.overhead.memory=" + tc.memory}
			}
			data, err := render(args...)
			if err != nil {
				t.Fatalf("template: %v: %s", err, data)
			}
			actual := decode(t, data)
			if actual.Overhead == nil || len(actual.Overhead.PodFixed) != 2 {
				t.Fatalf("missing or unexpected overhead: %+v", actual.Overhead)
			}
			for name, value := range map[string]string{"cpu": tc.cpu, "memory": tc.memory} {
				expected := resource.MustParse(value)
				quantity, ok := actual.Overhead.PodFixed[corev1.ResourceName(name)]
				if !ok || quantity.Cmp(expected) != 0 {
					t.Fatalf("%s: got %s, expected %s", name, quantity.String(), expected.String())
				}
				if !tc.override {
					rawQuantity := defaults.Overhead.PodFixed[corev1.ResourceName(name)]
					if quantity.Cmp(rawQuantity) != 0 {
						t.Fatalf("chart/raw default mismatch for %s", name)
					}
				}
			}
			if actual.Name != "brewlet" || actual.Handler != "brewlet" ||
				actual.Annotations["helm.sh/resource-policy"] != "keep" ||
				actual.Scheduling == nil || len(actual.Scheduling.NodeSelector) != 1 ||
				actual.Scheduling.NodeSelector["brewlet.sh/runtime"] != "ready" {
				t.Fatalf("overhead changed the RuntimeClass contract: %+v", actual)
			}
		})
	}
	for _, option := range []string{
		"runtimeClass=null", "runtimeClass.overhead=null",
		"runtimeClass.overhead.cpu=true", "runtimeClass.overhead.cpu=1",
		"runtimeClass.overhead.memory=128", "runtimeClass.overhead.memory=false",
		"runtimeClass.overhead.cpu=", "runtimeClass.overhead.memory=",
		"runtimeClass.overhead.cpu=-1m", "runtimeClass.overhead.memory=-1Gi",
		"runtimeClass.overhead.cpu=not-a-quantity", "runtimeClass.overhead.memory=1.2.3Gi",
		"runtimeClass.overhead.cpu=1K", "runtimeClass.overhead.cup=50m",
	} {
		t.Run("invalid/"+option, func(t *testing.T) {
			if data, err := render("--set", option); err == nil {
				t.Fatalf("invalid overhead accepted: %s: %s", option, data)
			}
		})
	}
}

func TestChartValuesSchemaValidation(t *testing.T) {
	requireHelm(t)
	command := func(args ...string) ([]byte, error) {
		base := []string{"template", "test", "../../charts/brewlet", "--namespace", "brewlet-system"}
		return exec.Command("helm", append(base, args...)...).CombinedOutput()
	}
	valid := []string{
		"--set", "global.parent.region=west",
		"--set-string", "operator.rotationRestarts.nodeProgressDeadline=+1h30m",
		"--set-string", "provisioner.gc.sweepInterval=1µs",
		"--set", "provisioner.containerdLayout=k3s",
		"--set", "provisioner.profiles[0].name=sample",
		"--set", "provisioner.profiles[0].spec.nodePool.names[0]=pool-a",
		"--set", "provisioner.profiles[0].spec.runtimeImages[0].id=java-21",
		"--set", "provisioner.profiles[0].spec.runtimeImages[0].install=OnDemand",
		"--set-string", "provisioner.profiles[0].spec.runtimeImages[0].idleTTL=72h",
	}
	if output, err := command(valid...); err != nil {
		t.Fatalf("valid values rejected: %v: %s", err, output)
	}
	for _, tc := range []struct {
		name string
		args []string
	}{
		{"unknown-root-key", []string{"--set", "typo=true"}},
		{"non-object-global", []string{"--set", "global=true"}},
		{"unknown-nested-key", []string{"--set", "operator.rotationRestart.enabled=true"}},
		{"wrong-type", []string{"--set", "metrics.enabled=1"}},
		{"unsupported-enum", []string{"--set", "admission.nodeProfileFailurePolicy=Sometimes"}},
		{"unknown-containerd-layout", []string{"--set", "provisioner.containerdLayout=k3d"}},
		{"invalid-duration", []string{"--set", "operator.rotationRestarts.nodeProgressDeadline=10d"}},
		{"fractional-integer", []string{"--set", "operator.rotationRestarts.maxConcurrent=1.5"}},
		{"nonpositive-concurrency", []string{"--set", "operator.rotationRestarts.maxConcurrent=0"}},
		{"invalid-node-port", []string{"--set", "metrics.nodePort=65536"}},
		{"nonpositive-uninstall-timeout", []string{"--set", "uninstall.timeoutSeconds=0"}},
		{"unknown-dashboard-resource", []string{"--set", "dashboard.resources.unknown=1"}},
		{"invalid-dashboard-quantity", []string{"--set-string", "dashboard.resources.requests.cpu=-1"}},
		{"missing-profile-pool-name", []string{"--set", "provisioner.profiles[0].name=sample"}},
		{"invalid-profile-name", []string{"--set", "provisioner.profiles[0].name=BadName"}},
		{"missing-profile-runtime-images", []string{
			"--set", "provisioner.profiles[0].name=sample",
			"--set", "provisioner.profiles[0].spec.nodePool.names[0]=pool-a",
		}},
		{"empty-profile-runtime-images", []string{
			"--set", "provisioner.profiles[0].name=sample",
			"--set", "provisioner.profiles[0].spec.nodePool.names[0]=pool-a",
			"--set-json", "provisioner.profiles[0].spec.runtimeImages=[]",
		}},
		{"invalid-profile-runtime-id", []string{
			"--set", "provisioner.profiles[0].name=sample",
			"--set", "provisioner.profiles[0].spec.nodePool.names[0]=pool-a",
			"--set", "provisioner.profiles[0].spec.runtimeImages[0].id=Bad_ID",
		}},
		{"idle-ttl-requires-on-demand", []string{
			"--set", "provisioner.profiles[0].name=sample",
			"--set", "provisioner.profiles[0].spec.nodePool.names[0]=pool-a",
			"--set", "provisioner.profiles[0].spec.runtimeImages[0].id=java-21",
			"--set", "provisioner.profiles[0].spec.runtimeImages[0].install=Eager",
			"--set-string", "provisioner.profiles[0].spec.runtimeImages[0].idleTTL=72h",
		}},
		{"unsupported-profile-rollout", []string{
			"--set", "provisioner.profiles[0].name=sample",
			"--set", "provisioner.profiles[0].spec.nodePool.names[0]=pool-a",
			"--set", "provisioner.profiles[0].spec.runtimeImages[0].id=java-21",
			"--set", "provisioner.profiles[0].spec.rollout.containerdRestart=always",
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if output, err := command(tc.args...); err == nil {
				t.Fatalf("invalid values accepted: %s", output)
			}
		})
	}
}

func TestChartMandatoryAdmissionAndFailurePolicies(t *testing.T) {
	requireHelm(t)
	render := func(args ...string) ([]byte, error) {
		base := []string{"template", "test", "../../charts/brewlet", "--namespace", "brewlet-system"}
		return exec.Command("helm", append(base, args...)...).CombinedOutput()
	}
	for _, tc := range []struct {
		name        string
		args        []string
		profileFail admissionv1.FailurePolicyType
	}{
		{"default", nil, admissionv1.Fail},
		{"profile-fail-open", []string{"--set", "admission.nodeProfileFailurePolicy=Ignore"}, admissionv1.Ignore},
		{"schema-bypass", []string{"--skip-schema-validation", "--set", "admission.enabled=false"}, admissionv1.Fail},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out, err := render(tc.args...)
			if err != nil {
				t.Fatalf("template: %v: %s", err, out)
			}
			type hookExpectation struct {
				kind, path string
				policy     admissionv1.FailurePolicyType
			}
			expected := map[string]hookExpectation{
				"pods.brewlet.sh":                {"MutatingWebhookConfiguration", "/mutate-pods", admissionv1.Fail},
				"deployment-pins.brewlet.sh":     {"MutatingWebhookConfiguration", "/mutate-deployments", admissionv1.Fail},
				"nodeprofiles.brewlet.sh":        {"ValidatingWebhookConfiguration", "/validate-nodeprofiles", tc.profileFail},
				"runtimeimages.brewlet.sh":       {"ValidatingWebhookConfiguration", "/validate-runtimeimages", admissionv1.Fail},
				"retirement-evidence.brewlet.sh": {"ValidatingWebhookConfiguration", "/validate-retirement-evidence", admissionv1.Fail},
			}
			seen := map[string]bool{}
			checkHook := func(kind, name string, policy *admissionv1.FailurePolicyType, service *admissionv1.ServiceReference) {
				t.Helper()
				want, ok := expected[name]
				if !ok {
					return
				}
				if seen[name] {
					t.Fatalf("duplicate webhook %s", name)
				}
				seen[name] = true
				if kind != want.kind || policy == nil || *policy != want.policy || service == nil ||
					service.Name != "brewlet-admission" || service.Namespace != "brewlet-system" ||
					service.Path == nil || *service.Path != want.path {
					t.Errorf("webhook %s has unexpected kind, policy, or service: %s %v %+v", name, kind, policy, service)
				}
			}
			var deployment, service bool
			var runtimeRules []admissionv1.RuleWithOperations
			decoder := kyaml.NewYAMLOrJSONDecoder(bytes.NewReader(out), 4096)
			for {
				var raw json.RawMessage
				if err := decoder.Decode(&raw); err == io.EOF {
					break
				} else if err != nil {
					t.Fatal(err)
				}
				var item struct {
					Kind     string
					Metadata struct{ Name string }
				}
				if err := json.Unmarshal(raw, &item); err != nil {
					t.Fatal(err)
				}
				switch item.Kind {
				case "Deployment":
					deployment = deployment || item.Metadata.Name == "brewlet-admission"
				case "Service":
					service = service || item.Metadata.Name == "brewlet-admission"
				case "MutatingWebhookConfiguration":
					var configuration admissionv1.MutatingWebhookConfiguration
					if err := json.Unmarshal(raw, &configuration); err != nil {
						t.Fatal(err)
					}
					for _, hook := range configuration.Webhooks {
						checkHook(item.Kind, hook.Name, hook.FailurePolicy, hook.ClientConfig.Service)
					}
				case "ValidatingWebhookConfiguration":
					var configuration admissionv1.ValidatingWebhookConfiguration
					if err := json.Unmarshal(raw, &configuration); err != nil {
						t.Fatal(err)
					}
					for _, hook := range configuration.Webhooks {
						checkHook(item.Kind, hook.Name, hook.FailurePolicy, hook.ClientConfig.Service)
						if hook.Name == "runtimeimages.brewlet.sh" {
							runtimeRules = hook.Rules
						}
					}
				}
			}
			if !deployment || !service {
				t.Fatalf("required admission deployment or service missing: deployment=%t service=%t", deployment, service)
			}
			for name := range expected {
				if !seen[name] {
					t.Errorf("required webhook %s missing", name)
				}
			}
			for _, operation := range []admissionv1.OperationType{admissionv1.Create, admissionv1.Update, admissionv1.Delete} {
				found := false
				for _, rule := range runtimeRules {
					if slices.Contains(rule.Operations, operation) && slices.Contains(rule.APIGroups, "node.brewlet.sh") &&
						slices.Contains(rule.APIVersions, "v1alpha1") && slices.Contains(rule.Resources, "runtimeimages") {
						found = true
					}
				}
				if !found {
					t.Errorf("RuntimeImage webhook does not match %s", operation)
				}
			}
		})
	}
	if out, err := render("--set", "admission.enabled=false"); err == nil || !bytes.Contains(out, []byte("enabled")) {
		t.Fatalf("disabling required admission should be rejected: %v: %s", err, out)
	}
}

// revisionPinRule is admission's revision access; it reads sibling revisions
// for closed-runtime checks and patches only missing generation-pin annotations.
func revisionPinRule(role, rule map[string]any) bool {
	name, _ := role["metadata"].(map[string]any)["name"].(string)
	if !strings.HasSuffix(name, "-brewlet-admission") {
		return false
	}
	for _, r := range rule["resources"].([]any) {
		if r != "replicasets" && r != "controllerrevisions" {
			return false
		}
	}
	for _, v := range rule["verbs"].([]any) {
		if v != "get" && v != "list" && v != "patch" {
			return false
		}
	}
	return true
}

func TestChartDefaultRBACAndUnsupportedFeatureGuards(t *testing.T) {
	requireHelm(t)
	command := func(args ...string) ([]byte, error) {
		base := []string{"template", "test", "../../charts/brewlet", "--namespace", "brewlet-system"}
		return exec.Command("helm", append(base, args...)...).CombinedOutput()
	}
	out, err := command()
	if err != nil {
		t.Fatalf("template: %v: %s", err, out)
	}
	decoder := kyaml.NewYAMLOrJSONDecoder(bytes.NewReader(out), 4096)
	for {
		var doc map[string]any
		err := decoder.Decode(&doc)
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		if doc["kind"] != "ClusterRole" {
			continue
		}
		rules, _ := doc["rules"].([]any)
		for _, value := range rules {
			rule := value.(map[string]any)
			groups, _ := rule["apiGroups"].([]any)
			apps := false
			for _, g := range groups {
				if g == "apps" {
					apps = true
				}
			}
			if !apps {
				continue
			}
			if revisionPinRule(doc, rule) {
				continue
			}
			verbs, _ := rule["verbs"].([]any)
			for _, v := range verbs {
				if v != "get" && v != "list" && v != "watch" {
					t.Fatalf("default cluster RBAC can mutate workload: %v", rule)
				}
			}
		}
	}
	enabled, err := command("--set", "operator.rotationRestarts.enabled=true")
	if err != nil {
		t.Fatalf("restart opt-in chart: %v: %s", err, enabled)
	}
	if !bytes.Contains(enabled, []byte("--rotation-restarts=true")) || !bytes.Contains(enabled, []byte("resources: [deployments, statefulsets, daemonsets]")) {
		t.Fatal("restart opt-in did not enable explicit manager/RBAC")
	}
	if bytes.Contains(out, []byte("brewlet-node-metrics")) || bytes.Contains(out, []byte("--node-metrics-address")) {
		t.Fatal("node metrics were enabled without opt-in")
	}
	withMetrics, err := command("--set", "metrics.enabled=true")
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(withMetrics, []byte("brewlet-node-metrics")) || !bytes.Contains(withMetrics, []byte("--node-metrics-address=:9090")) {
		t.Fatal("metrics opt-in did not expose genuine node endpoint")
	}
	for _, args := range [][]string{{"--set", "uninstall.timeoutSeconds=1.5"}, {"--set", "uninstall.timeoutSeconds=0"}, {"--set", "uninstall.timeoutSeconds=86401"}} {
		if _, err := command(args...); err == nil {
			t.Fatalf("unsupported/unsafe chart option accepted: %v", args)
		}
	}
}

func TestChartRotationRestartAdmissionPolicyAndNamespacedRBAC(t *testing.T) {
	requireHelm(t)
	command := func(args ...string) ([]byte, error) {
		base := []string{"template", "test", "../../charts/brewlet", "--namespace", "brewlet-system", "--set", "operator.rotationRestarts.enabled=true"}
		return exec.Command("helm", append(base, args...)...).CombinedOutput()
	}
	docs := func(out []byte) []map[string]any {
		t.Helper()
		var all []map[string]any
		decoder := kyaml.NewYAMLOrJSONDecoder(bytes.NewReader(out), 4096)
		for {
			var doc map[string]any
			if err := decoder.Decode(&doc); err == io.EOF {
				return all
			} else if err != nil {
				t.Fatal(err)
			}
			if doc != nil {
				all = append(all, doc)
			}
		}
	}
	kinds := func(all []map[string]any, kind string) []map[string]any {
		var out []map[string]any
		for _, d := range all {
			if d["kind"] == kind {
				out = append(out, d)
			}
		}
		return out
	}
	out, err := command()
	if err != nil {
		t.Fatalf("template: %v: %s", err, out)
	}
	all := docs(out)
	policies := kinds(all, "ValidatingAdmissionPolicy")
	bindings := kinds(all, "ValidatingAdmissionPolicyBinding")
	if len(policies) != 3 || len(bindings) != 3 {
		t.Fatalf("selection, pin and restart policies must all be installed: %d/%d", len(policies), len(bindings))
	}
	var restartPolicy map[string]any
	for _, policy := range policies {
		metadata := policy["metadata"].(map[string]any)
		if metadata["name"] == "test-brewlet-rotation-restarts" {
			restartPolicy = policy
		}
	}
	if restartPolicy == nil {
		t.Fatal("restart policy missing when rotation restarts are enabled")
	}
	spec := restartPolicy["spec"].(map[string]any)
	if spec["failurePolicy"] != "Fail" {
		t.Fatal("restart policy must fail closed")
	}
	for _, binding := range bindings {
		if actions := binding["spec"].(map[string]any)["validationActions"].([]any); len(actions) != 1 || actions[0] != "Deny" {
			t.Fatalf("policy binding must deny: %v", actions)
		}
	}
	for _, want := range []string{
		`request.userInfo.username == "system:serviceaccount:brewlet-system:brewlet-operator"`,
		`values: ["brewlet-system"]`,
		`request.operation == 'UPDATE'`,
		`["kube-system","kube-public","kube-node-lease"]`,
		`'brewlet.sh/restart-on-rotation' in variables.oldMeta`,
		`'runtime-rollout.brewlet.sh/'`,
		`'runtime-image.brewlet.sh/'`,
		`object.spec.template.spec == oldObject.spec.template.spec`,
		`k == 'template'`,
	} {
		if !bytes.Contains(out, []byte(want)) {
			t.Fatalf("restart policy lacks %q", want)
		}
	}
	if bytes.Contains(out, []byte("name: test-brewlet-rotation-restarts\n  namespace:")) || bytes.Contains(out, []byte("--restart-namespaces")) {
		t.Fatal("cluster-wide restart mode rendered namespaced restart RBAC")
	}

	scoped, err := command("--set", "operator.rotationRestarts.namespaces={apps,payments}")
	if err != nil {
		t.Fatalf("namespaced restarts: %v: %s", err, scoped)
	}
	all = docs(scoped)
	for _, cr := range kinds(all, "ClusterRole") {
		for _, value := range cr["rules"].([]any) {
			rule := value.(map[string]any)
			if revisionPinRule(cr, rule) {
				continue
			}
			for _, v := range rule["verbs"].([]any) {
				if slices.Contains(rule["apiGroups"].([]any), any("apps")) && v != "get" && v != "list" && v != "watch" {
					t.Fatalf("namespaced restarts kept cluster-wide workload mutation: %v", rule)
				}
			}
		}
	}
	patchRoles := map[string]bool{}
	for _, role := range kinds(all, "Role") {
		meta := role["metadata"].(map[string]any)
		if meta["name"] != "test-brewlet-rotation-restarts" {
			continue
		}
		rules := role["rules"].([]any)
		if len(rules) != 1 || len(rules[0].(map[string]any)["verbs"].([]any)) != 1 {
			t.Fatalf("restart role grants more than patch: %v", rules)
		}
		patchRoles[meta["namespace"].(string)] = true
	}
	if len(patchRoles) != 2 || !patchRoles["apps"] || !patchRoles["payments"] {
		t.Fatalf("restart patch roles not rendered per allowlisted namespace: %v", patchRoles)
	}
	if !bytes.Contains(scoped, []byte("--restart-namespaces=apps,payments")) || !bytes.Contains(scoped, []byte(`request.namespace in ["apps","payments"]`)) {
		t.Fatal("namespace allowlist not passed to operator and admission policy")
	}

	for _, ns := range []string{"brewlet-system", "kube-system"} {
		if out, err := command("--set", "operator.rotationRestarts.namespaces={"+ns+"}"); err == nil {
			t.Fatalf("restart allowlist accepted %s: %s", ns, out)
		}
	}
	if out, err := command("--kube-version", "1.29.0"); err == nil || !bytes.Contains(out, []byte("kubeVersion")) {
		t.Fatalf("chart accepted Kubernetes below 1.30: %v: %s", err, out)
	}
	if defaults, err := exec.Command("helm", "template", "test", "../../charts/brewlet", "--namespace", "brewlet-system").CombinedOutput(); err != nil {
		t.Fatalf("default chart render: %v", err)
	} else {
		var names []string
		for _, policy := range kinds(docs(defaults), "ValidatingAdmissionPolicy") {
			names = append(names, policy["metadata"].(map[string]any)["name"].(string))
		}
		if defaultPolicies := names; !slices.Equal(defaultPolicies, []string{"test-brewlet-runtime-pins", "test-brewlet-container-selection"}) && !slices.Equal(defaultPolicies, []string{"test-brewlet-container-selection", "test-brewlet-runtime-pins"}) {
			t.Fatalf("selection policy must be independent of rotation opt-in: %+v", defaultPolicies)
		}
	}
}

func TestChartAdmissionPolicyCELCompiles(t *testing.T) {
	requireHelm(t)
	out, err := exec.Command("helm", "template", "test", "../../charts/brewlet", "--namespace", "brewlet-system",
		"--set", "operator.rotationRestarts.enabled=true", "--set", "operator.rotationRestarts.namespaces={apps}").CombinedOutput()
	if err != nil {
		t.Fatalf("template: %v: %s", err, out)
	}
	var policies []admissionv1.ValidatingAdmissionPolicy
	decoder := kyaml.NewYAMLOrJSONDecoder(bytes.NewReader(out), 4096)
	for {
		var policy admissionv1.ValidatingAdmissionPolicy
		if err := decoder.Decode(&policy); err == io.EOF {
			break
		} else if err != nil {
			t.Fatal(err)
		}
		if policy.Kind == "ValidatingAdmissionPolicy" {
			policies = append(policies, policy)
		}
	}
	if len(policies) != 3 {
		t.Fatalf("expected selection, pin and restart policies, got %d", len(policies))
	}
	for _, policy := range policies {
		compiler, err := plugincel.NewCompositedCompiler(environment.MustBaseEnvSet(environment.DefaultCompatibilityVersion()))
		if err != nil {
			t.Fatal(err)
		}
		options := plugincel.OptionalVariableDeclarations{}
		for _, v := range policy.Spec.Variables {
			if result := compiler.CompileAndStoreVariable(&validating.Variable{Name: v.Name, Expression: v.Expression}, options, environment.NewExpressions); result.Error != nil {
				t.Errorf("%s variable %s: %v", policy.Name, v.Name, result.Error)
			}
		}
		var conditions []string
		for _, c := range policy.Spec.MatchConditions {
			conditions = append(conditions, c.Expression)
		}
		for _, v := range policy.Spec.Validations {
			conditions = append(conditions, v.Expression)
		}
		for _, expression := range conditions {
			if result := compiler.CompileCELExpression(&validating.ValidationCondition{Expression: expression}, options, environment.NewExpressions); result.Error != nil {
				t.Errorf("%s expression %q: %v", policy.Name, expression, result.Error)
			}
		}
	}
}
