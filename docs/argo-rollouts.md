# Progressive delivery with Argo Rollouts

Argo Rollouts can manage Brewlet Pods without an Argo integration in the
Brewlet operator. Argo owns the rollout and traffic strategy; Brewlet supplies
the runtime selected by each Pod. This recipe uses a Rollout with a direct
`spec.template`, not `spec.workloadRef`.

Brewlet's automatic rotation restarts cover Deployments, StatefulSets and
DaemonSets, not Argo Rollouts. The `brewlet.sh/restart-on-rotation` opt-in on a
Rollout has no effect. To react to a runtime rotation, the workload owner or
their automation must update the Rollout's Pod template.

## Prerequisites

- Install Brewlet and the [Argo Rollouts controller and kubectl plugin](https://argo-rollouts.readthedocs.io/en/stable/installation/)
  separately. The examples use the `apps` namespace and `jq`.
- The user or automation running the commands needs permission to read
  RuntimeImages and the Rollout's Pods and ReplicaSets, and to read and patch
  Rollouts in `apps`. The initial example also creates a Rollout and Service.
- Approve two RuntimeImages, `python-stable` and `python-candidate`, and offer
  both IDs on the application's node pools. Replace the names with your
  platform's IDs; the candidate can be a compatible patch or a separately
  tested runtime version. See [runtime images and pools](runtime-images.md).
- Use an app-only Brewlet image that serves HTTP on port 8000. Replace the
  image digest below with your own. The app must work with both runtimes. Ensure that the
  app and runtimes support the target node architectures, or set
  [node affinity](multi-arch.md).

Preparing the candidate runtime on nodes does not switch workloads to it.
Keep the stable RuntimeImage approved and offered throughout the canary and
rollback window.

## Canary a runtime under a separate ID

Start with this Rollout and Service, saved as `api-rollout.yaml`. The
application image stays the same throughout the example.

```yaml
apiVersion: argoproj.io/v1alpha1
kind: Rollout
metadata:
  name: api
  namespace: apps
spec:
  replicas: 10
  selector:
    matchLabels: {app: api}
  template:
    metadata:
      labels: {app: api}
      annotations:
        runtime-image.brewlet.sh/api: python-stable
    spec:
      runtimeClassName: brewlet
      containers:
        - name: api
          image: registry.example.com/apps/api@sha256:<application-digest>
          ports:
            - containerPort: 8000
          securityContext: {readOnlyRootFilesystem: true}
          readinessProbe:
            httpGet: {path: /, port: 8000}
  strategy:
    canary:
      maxSurge: 1
      maxUnavailable: 0
      steps:
        - setWeight: 10
        - pause: {}
        - setWeight: 50
        - pause: {}
---
apiVersion: v1
kind: Service
metadata:
  name: api
  namespace: apps
spec:
  selector: {app: api}
  ports:
    - port: 8000
      targetPort: 8000
```

Apply the manifest and watch until the initial Rollout is healthy, then stop
the watch with Ctrl-C. Initial creation goes directly to 100%; the canary steps
apply to subsequent template changes.

```sh
kubectl apply -f api-rollout.yaml
kubectl argo rollouts get rollout api -n apps --watch
```

Change the `api` container's runtime selection in the template to start the
canary. Brewlet admission pins every Argo-managed ReplicaSet, like any
controller-owned ReplicaSet, to one generation per selected runtime ID, so the
stable and canary ReplicaSets each keep their own generation for as long as
they exist.

```sh
kubectl -n apps patch rollouts.argoproj.io api --type=merge \
  -p '{"spec":{"template":{"metadata":{"annotations":{"runtime-image.brewlet.sh/api":"python-candidate"}}}}}'
kubectl argo rollouts get rollout api -n apps --watch
```

With ten replicas and no traffic router, Argo aims for one candidate Pod and
nine stable Pods at the first pause, after the rollout settles. This is a
replica-based approximation, not a guarantee that exactly 10% of requests
reach the candidate; connection reuse and uneven load matter. For precise
traffic weights, configure an [Argo traffic provider](https://argo-rollouts.readthedocs.io/en/stable/features/traffic-management/).

Check readiness, application error rates and latency, and the actual runtime
bindings before promoting. These commands show the requested ID for the `api`
container and the node-reported bindings, respectively:

```sh
kubectl -n apps get pods -l app=api -o json | jq -r '
  .items[] | [.metadata.name, .metadata.uid,
              .metadata.annotations["runtime-image.brewlet.sh/api"]] | @tsv'

kubectl get nodes -o json | jq -r '
  .items[] | .metadata.name as $node |
  (.metadata.annotations["brewlet.sh/runtime-bindings"] // empty | fromjson) |
  . as $observation |
  .bindings[]? | select(.podNamespace == "apps" and (.podName | startswith("api-"))) |
  [$node, $observation.observedAt, ($observation.complete | tostring),
   .podName, .podUID, .containerName, .id, .inventoryUID,
   (.generation | tostring), .digest] | @tsv'
```

The second command requires permission to read Nodes. Compare Pod UIDs with
fresh, complete observations; missing or stale reports do not prove which
runtime is in use. Optional [binding metrics](observability.md#metric-catalog)
are another way to check actual bindings.

If healthy, promote to the 50% pause, check again, then promote to 100%:

```sh
kubectl argo rollouts promote api -n apps
kubectl argo rollouts get rollout api -n apps --watch
# After checking the 50% stage:
kubectl argo rollouts promote api -n apps
kubectl argo rollouts get rollout api -n apps --watch
```

If the canary fails, abort it and restore the stable template in the
declarative source. For the unmodified example above, the following commands
abort and restore that template:

```sh
kubectl argo rollouts abort api -n apps
kubectl -n apps patch rollouts.argoproj.io api --type=merge \
  -p '{"spec":{"template":{"metadata":{"annotations":{"runtime-image.brewlet.sh/api":"python-stable"}}}}}'
```

An abort alone leaves the desired template pointing at the candidate. Keep
the stable ID available so replacement stable Pods can start. After a
successful promotion, the Rollout can continue using `python-candidate`;
updating the source of a shared stable ID is a separate, fleet-wide decision.

## Blue-green alternative

For a new Rollout, replace the `canary` strategy above with the following.
Create two copies of the Service above, named `api-active` and `api-preview`;
both initially select `app: api` on port 8000.

```yaml
strategy:
  blueGreen:
    activeService: api-active
    previewService: api-preview
    autoPromotionEnabled: false
```

Send production traffic to `api-active`. A template update creates a preview
ReplicaSet behind `api-preview`; verify it, then use
`kubectl argo rollouts promote api -n apps` to switch the active Service.
Argo manages the Services' revision selectors. See its
[blue-green documentation](https://argo-rollouts.readthedocs.io/en/stable/features/bluegreen/)
for traffic and rollback details.

## Roll a new generation of an existing ID

This is an alternative to the separate-ID canary. After the platform updates
the digest behind an existing RuntimeImage, existing ReplicaSets stay pinned to
their generation, including their replacement and scale-out Pods. Only a new
ReplicaSet pins the new generation. Rotation does not itself change an Argo
Rollout.

### Git-managed Rollout (recommended)

For an Argo CD-managed Rollout, commit the trigger change in the same GitOps
workflow as other desired template changes. Use the RuntimeImage UID and
approved `status.generation` in the trigger; do not use Kubernetes
`metadata.generation`:

```yaml
spec:
  template:
    metadata:
      annotations:
        runtime-rollout.brewlet.sh/python-stable: >-
          {"id":"python-stable","inventoryUID":"<RuntimeImage UID>","generation":7}
```

Changing the trigger creates a new ReplicaSet, whose first Pod is pinned by
admission to the current approved generation. Wait for approval and
`RotationComplete=True` before committing this trigger. Argo CD then sees the
trigger as desired state and self-healing will not undo it.

To roll back through Git with automated sync enabled, revert the workload
commit, including the trigger value. The restored Pod template must match the
old ReplicaSet's template for the controller to reuse that ReplicaSet and its
pin. If the old ReplicaSet was pruned or the trigger is left at its newer
value, the controller creates a new revision; admission selects the current
approved generation when admission is `Open`, or requires another retained
same-controller-UID ReplicaSet with an admission-owned pin for the same runtime
ID and RuntimeImage UID when admission is `Closed`; the pin must still be
authorized and unrevoked, or Brewlet denies the new Pod with
`RuntimeImageClosed`. Git history alone does not preserve the old pin. Argo
CD's application rollback is unavailable while
automated sync is enabled; use a Git revert instead.

### Operator-written trigger

For a Rollout not managed by GitOps, the workload owner can run the one-shot
script below, or arrange for automation to run it after the RuntimeImage
changes. Do not use this live-patch workflow for an Argo CD-managed Rollout
unless Argo CD is explicitly configured to preserve the trigger.

If an operator-written trigger must coexist with Argo CD, configure
`spec.ignoreDifferences` for the specific trigger annotation and enable the
`RespectIgnoreDifferences=true` sync option ([Argo CD documentation](https://argo-cd.readthedocs.io/en/stable/user-guide/sync-options/#respect-ignore-differences-configs)).
This makes the live trigger intentionally differ from Git. A Git revert will
not necessarily restore that ignored field, so the rollback procedure must also
explicitly restore or remove the trigger; otherwise the newer template can
remain and produce a new ReplicaSet. For example, the following fragment
ignores one runtime's trigger on the `api` Rollout; escape the `/` in the
annotation key as `~1` in its JSON pointer:

```yaml
ignoreDifferences:
  - group: argoproj.io
    kind: Rollout
    name: api
    namespace: apps
    jsonPointers:
      - /spec/template/metadata/annotations/runtime-rollout.brewlet.sh~1python-stable
syncPolicy:
  syncOptions:
    - RespectIgnoreDifferences=true
```

Use this only when intentionally choosing the live-trigger workflow. For an
Argo CD-managed Deployment, StatefulSet, or DaemonSet using Git-managed
triggers, leave `brewlet.sh/restart-on-rotation` unset so the Brewlet operator
does not independently patch that same trigger.

For a non-GitOps Rollout, set `container` to the container whose runtime
rotated and `runtime_id` to the ID it selects (`python-candidate` if you
promoted the preceding canary). The script patches the
`runtime-rollout.brewlet.sh/<runtime_id>` trigger, the same annotation the
Brewlet operator uses for native workloads. It waits for neither approval nor
convergence: a failed check exits, so automation must retry after the current
target is approved and `RotationComplete=True`. It deliberately refuses
excluded nodes, a Rollout that is not healthy, and an incompatible or newer
existing trigger.

```sh
#!/bin/sh
set -eu

namespace=apps
rollout=api
container=api
runtime_id=python-stable
selection_key="runtime-image.brewlet.sh/$container"
trigger_key="runtime-rollout.brewlet.sh/$runtime_id"

runtime=$(kubectl get runtimeimage "$runtime_id" -o json)
if ! trigger=$(printf '%s\n' "$runtime" | jq -ce --arg id "$runtime_id" '
  . as $r |
  select($r.metadata.name == $id
    and $r.metadata.deletionTimestamp == null
    and ($r.metadata.uid // "") != ""
    and ($r.status.generation // 0) > 0
    and $r.status.sourceImage == $r.spec.source.image
    and $r.status.digest != null
    and ($r.spec.source.image | endswith("@" + $r.status.digest))
    and $r.status.rotation.generation == $r.status.generation
    and $r.status.rotation.digest == $r.status.digest
    and $r.status.rotationCompletedAt != null
    and (($r.status.rotation.excludedNodes // []) | length == 0)
    and any($r.status.conditions[]?; .type == "Approved" and .status == "True"
      and .observedGeneration == $r.metadata.generation)
    and any($r.status.conditions[]?; .type == "RotationComplete" and .status == "True"
      and .observedGeneration == $r.metadata.generation)) |
  {id: $id, inventoryUID: $r.metadata.uid, generation: $r.status.generation}
'); then
  echo "Runtime is not approved and current, rotation is incomplete, or nodes are excluded" >&2
  exit 1
fi

workload=$(kubectl -n "$namespace" get rollouts.argoproj.io "$rollout" -o json)
if ! resource_version=$(printf '%s\n' "$workload" | jq -er --argjson target "$trigger" \
  --arg selection "$selection_key" --arg key "$trigger_key" '
  . as $rollout |
  ($rollout.spec.template.metadata.annotations // {}) as $annotations |
  select($rollout.status.phase == "Healthy"
    and $annotations[$selection] == $target.id) |
  select(
    ($annotations | has($key) | not)
    or (try (
      ($annotations[$key] | fromjson) as $old |
      ($old.id == $target.id and $old.inventoryUID == $target.inventoryUID
       and ($old.generation | type) == "number" and $old.generation > 0
       and ($old.generation | floor) == $old.generation
       and $old.generation <= $target.generation)
    ) catch false)
  ) |
  $rollout.metadata.resourceVersion
'); then
  echo "Rollout is not healthy, the container selects another runtime, or the trigger conflicts" >&2
  exit 1
fi

patch=$(jq -nc --arg rv "$resource_version" --arg key "$trigger_key" --arg trigger "$trigger" '
  {metadata: {resourceVersion: $rv},
   spec: {template: {metadata: {annotations: {($key): $trigger}}}}}')
kubectl -n "$namespace" patch rollouts.argoproj.io "$rollout" --type=merge -p "$patch"
```

The trigger uses the RuntimeImage **UID** and `status.generation`, not
Kubernetes `metadata.generation`. It only causes a new revision; the generation
pin is chosen by admission when the new ReplicaSet's first Pod is created, and
the shim starts exactly that generation. Do not write
`runtime-generation.brewlet.sh/*` yourself: admission discards it. A recreated
RuntimeImage has a new UID; do not silently overwrite an old-epoch trigger.
Investigate and explicitly acknowledge the new epoch first.

The template change triggers Argo's configured canary or blue-green strategy.
Monitor Argo and actual Pod bindings until the rollout completes. A completed
node rotation or patched template alone is not proof that all Pods changed.
Stable Pods that restart during the pause stay on the stable ReplicaSet's
pinned generation. Aborting Argo, or rolling back to an earlier revision,
returns to that revision's pinned generation while it remains in the
RuntimeImage's `status.history` and is not revoked. If it was revoked or
pruned, Brewlet denies the rollback Pods and lists the ReplicaSet in
`status.unavailableRollbackTargets`; roll forward instead.

The old ReplicaSet must also still exist. Keep it within the controller's
`spec.revisionHistoryLimit`; Git history alone does not retain its runtime pin.
If the ReplicaSet is pruned or deleted and reverting the workload manifest
creates a new revision, admission selects the currently approved generation
rather than the old pin, subject to the normal admission rules. For example,
closed admission denies the new revision if the controller no longer has a
retained qualifying pin. A history limit does not prevent manual deletion.

For automated use, serialize source changes and re-read the current RuntimeImage
for each attempt; the RuntimeImage read and Rollout patch are not one atomic
transaction. The resource-version precondition prevents overwriting a
concurrent Rollout edit; on conflict, re-read and re-evaluate. This script
patches the live object; for a Git-managed Rollout, update and revert the
trigger through Git instead.

Argo's `rollouts restart` is different: it recreates Pods without following
the normal canary or blue-green steps and does not create a new
ReplicaSet, so restarted Pods keep their ReplicaSet's pinned generation. See [Argo's restart behavior](https://argo-rollouts.readthedocs.io/en/stable/features/restart/).
