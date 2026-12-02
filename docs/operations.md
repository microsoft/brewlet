# Rotation, security and cleanup

## Runtime identity and authorization

A runtime ID is a compatibility promise. Across digest rotations, keep the
runtime version line, ABI, numeric user and group, account behavior, PATH
layout and tools the same. Use a new ID for an incompatible change, or to hold
some workloads on an older source.

The `RuntimeImage`'s Kubernetes UID identifies its inventory epoch. If you
delete and recreate a `RuntimeImage` with the same name, it gets a new epoch;
old installed roots and old generation pins are not reused. Generations
increase monotonically within an epoch.

Each generation is installed read-only under
`/opt/brewlet/runtimes/<id>/<inventory-uid>/<generation>/`. A `current`
pointer selects the validated generation. Each node holds a local
authorization for every runtime it offers; it expires after five minutes and
is renewed only after the node rechecks approval and ownership.

## Rotate without rebuilding application bytes

1. Update `spec.source.image` on the `RuntimeImage` to the new digest, keeping
   the same ID.
2. Each node validates and installs the new generation.
3. New workload revisions pin the new generation. Pods of an existing
   revision—including replacements and scale-out Pods—keep that revision's
   pin, and a rollback reuses the previous revision's pin while it remains
   retained and authorized. Running containers keep their generation until
   they exit.

Rotation alone does not restart running applications. To have Brewlet restart
them, enable `operator.rotationRestarts.enabled` in the chart and opt in each
workload:

```yaml
# On the Deployment/StatefulSet/DaemonSet metadata, not its Pod template:
metadata:
  annotations:
    brewlet.sh/restart-on-rotation: "true"
```

The operator restarts a workload by setting the
`runtime-rollout.brewlet.sh/<id>` trigger annotation on its Pod template, so
the workload's own rollout strategy creates a new revision that admission pins
to the new generation. It does not delete Pods
or change update strategies. By default it restarts up to five workloads at
once, with a ten-minute progress deadline per workload. Workloads using
`OnDelete` are reported as not applicable. Paused or partitioned rollouts, and
Pods on nodes still installing or excluded from rotation, can stay deferred.
A patched template does not mean the restart succeeded; check the rollout.

For Argo Rollouts, which Brewlet does not restart automatically, use the
[progressive delivery recipe](argo-rollouts.md) to coordinate runtime changes
without coupling the Brewlet operator to Argo.

A workload is restarted when one of its running Pods uses an older generation,
or started before the rotation completed and its node has not reported a
fresh, complete view. If a node's report is missing or stale, Brewlet restarts
the workload to be safe.

The annotation is the workload owner's consent, so platform operators need no
patch rights in application namespaces. The chart pairs the operator's patch
RBAC with a `ValidatingAdmissionPolicy` that only lets the operator advance one
selected runtime rollout trigger on opted-in Brewlet workloads. It denies all other changes,
creates and deletes, workloads without the annotation, and the
`kube-system`, `kube-public` and `kube-node-lease` namespaces. The policy
requires Kubernetes 1.30 or later. To limit restarts to specific namespaces, list
them; patch rights then come from a Role in each namespace instead of a
ClusterRole:

```yaml
operator:
  rotationRestarts:
    enabled: true
    namespaces: [payments, storefront]
```

### Revision pins, rollback and revocation

Admission pins each workload revision (ReplicaSet, StatefulSet/DaemonSet
ControllerRevision or Job) to one runtime generation when its first Pod is
created. Scale-out, replacement and rollback Pods of that revision reuse the
pin, so a rotation never mixes generations inside one revision. `kubectl
rollout undo` returns to the previous revision's generation, which nodes
reinstall on demand if needed. kubectl copies the restored ReplicaSet's pin
and owner annotations onto the Deployment; Brewlet admission removes them from
the Deployment and prints a warning, while the ReplicaSet keeps its pin.
`status.history` retains the latest 32
generations plus every older generation referenced by a retained workload
revision or a non-terminal Pod pin in the same inventory epoch. Older
unreferenced entries may be pruned and can no longer be newly pinned or started.
`status.unavailableRollbackTargets` lists up to 256 unavailable revisions. If
the list is incomplete, `status.unavailableRollbackTargetsTruncated` is true
and `status.unavailableRollbackTargetCounts` plus the
`brewlet_runtime_unavailable_rollback_targets` metric report the full counts.

To withdraw a bad generation without removing the ID, append it to
`spec.revokedGenerations`. Admission refuses the change with
`RuntimeImageReferenced` while any retained ReplicaSet, ControllerRevision,
Job or running Pod still pins that generation, and lists the referencing
objects; roll those workloads forward and delete the old revisions first.
Generations that were never allocated cannot be revoked. Once accepted,
revocation is permanent: new Pods pinned to it are denied with
`RuntimeImageRevoked`, running Pods keep running, and entries cannot be
removed. Revoking the allocated target blocks admission of new revisions until
you roll forward; admission never falls back to an older generation for a new
pin. A node may move its local `current` pointer to the newest authorized,
unrevoked retained generation so existing revisions pinned to it can start;
that publication fallback does not rewrite pins or authorize new ones.
The node stays schedulable for other runtimes, and the runtime's label stays
`available` while older generations can still start. Eager roots remain
available for authorized, unrevoked generations; an OnDemand root may be
reclaimed after its idle TTL and reinstalled from retained history for an
existing pin. To reapprove the same digest,
increase `spec.approvalRevision`; this allocates a new generation rather than
un-revoking the old one.

```sh
kubectl get rs,controllerrevisions,jobs,pods -A -o json | \
  jq -r '.items[] | select(.metadata.annotations["runtime-generation.brewlet.sh/java-21"]) |
    "\(.kind) \(.metadata.namespace)/\(.metadata.name) \(.metadata.annotations["runtime-generation.brewlet.sh/java-21"])"'
(
  set -eu
  runtime=java-21
  generation=7
  snapshot=$(kubectl get runtimeimage "$runtime" -o json)
  patch=$(printf '%s\n' "$snapshot" | jq -ce --argjson generation "$generation" '
    [
      {op: "test", path: "/metadata/uid", value: .metadata.uid},
      {op: "test", path: "/metadata/resourceVersion",
       value: .metadata.resourceVersion},
      {op: "add", path: "/spec/revokedGenerations",
       value: ((.spec.revokedGenerations // []) + [$generation] | unique)}
    ]')
  kubectl patch runtimeimage "$runtime" --type=json -p "$patch"
)
kubectl get runtimeimage java-21 -o jsonpath='{.status.unavailableRollbackTargets}'
```

The patch preserves prior entries and avoids adding duplicates, including when
`spec.revokedGenerations` is absent. Its UID and resource-version tests reject
the update if the RuntimeImage was recreated or changed after the read. If a
test fails, inspect the latest object and references, confirm that the target
generation still belongs to the intended RuntimeImage UID, then rerun the
read-and-patch block. Do not retry the stale patch or remove its tests.

`status.unavailableRollbackTargets`, `RollbackTargetUnavailable` events and
`brewlet_runtime_unavailable_rollback_targets` list retained revisions whose
pin is revoked, pruned or from an old epoch. Because referenced generations
cannot be revoked or pruned and a referenced `RuntimeImage` cannot be deleted,
this list normally stays empty; entries indicate that admission was bypassed.
Rolling back to one of them is denied; roll forward instead.

To stop unrelated workloads from selecting a runtime while keeping it usable by
workloads that already have a retained pin, close admission:

```sh
kubectl patch runtimeimage java-21 --type merge \
  -p '{"spec":{"admission":"Closed"}}'
kubectl get runtimeimage java-21 -o jsonpath='{.spec.admission}{"\n"}'
```

while admission is `Closed`, Pods of revisions that already carry a valid
same-epoch pin are allowed only when the stored owner binding matches the
current workload UID. ReplicaSets owned by any controller (including
Deployments and Argo Rollouts), StatefulSets and DaemonSets may create a new
revision on the closed runtime only when a retained revision of that same
controller UID has a pin for the same runtime ID and inventory epoch. New
workloads, standalone Pods, new Jobs, and recreated controllers are denied
with `RuntimeImageClosed`. Revisions
without an owner binding cannot be reused while closed; reopen admission
before restarting or rolling those workloads to record their owner.
Ownership is stored separately in
`runtime-owner.brewlet.sh/<runtime-id>` on the revision, so rebinding after
adoption preserves the exact generation pin, even if a newer generation is
available. Generation pins cannot be changed or removed, including by the
admission service account. If all retained revisions carrying a valid pin are
deleted, the workload is treated as new. Reopen admission with:

```sh
kubectl patch runtimeimage java-21 --type merge \
  -p '{"spec":{"admission":"Open"}}'
```

Closing admission is reversible and does not change node labels, installed
generations or running workloads. It is not a hard freeze for workloads already
using the runtime; they can continue to roll out revisions under the same
controller identity. If a retained pin refers to a revoked or unavailable
generation while admission is closed, reopen admission to allow a new revision
to pin the approved target generation. To retire a runtime, move those
workloads to another runtime, remove the old revisions, then remove the runtime
from profiles and delete its `RuntimeImage`.

Deleting a `RuntimeImage` (directly or with `brewlet k8s runtime remove`) is
likewise refused while any revision or Pod pins one of its generations, even
with `--force`. The required `RuntimeImage` webhook fails closed: creates,
updates (including revocations) and deletes wait for admission to be available,
even when the `NodeProfile` webhook is configured to fail open.

### Admission webhook outage

An admission outage means the Kubernetes API server cannot call Brewlet's
admission service, for example because it has no ready endpoints or its TLS
certificate is invalid. With the installed fail-closed webhooks, new Brewlet
Pods cannot be admitted; existing running containers are not stopped by the
outage. `RuntimeImage` creates, updates and deletes also fail, including
revocations, closing admission and operator writes to finalizers and the
allocation journal. Status updates use a separate subresource and are not
blocked by the `RuntimeImage` webhook itself.

After the service recovers, controllers may retry Pod creation immediately;
applying a pending revocation or closure is not atomic with recovery. Take
separate workload-level precautions if those retries must not occur before
the runtime is safe. Closing admission does not stop existing workloads from
using their valid pins, and revocation still requires removing references to
the generation as described above.

## Observe actual bindings

Use Kubernetes resources, runtime status and node metrics:

```sh
kubectl get runtimeimages.node.brewlet.sh
kubectl get nodeprofiles.node.brewlet.sh
kubectl get nodes -L brewlet.sh/runtime
kubectl rollout status deployment/api --namespace apps
```

### Find workloads still on an older generation

`status.taskObservations` on each `RuntimeImage` lists running containers that
use an older generation or a previous inventory epoch, with their Pod
namespace, name and UID. You need only read access to the `RuntimeImage`; no
metrics stack or node access is required:

```sh
kubectl get runtimeimage python-3.12 \
  -o jsonpath='{.status.conditions[?(@.type=="OldGenerationTasks")].message}{"\n"}'
kubectl get runtimeimage python-3.12 -o json | jq -r '
  .status.taskObservations[]
  | "\(.nodeName)\tcurrent=\(.current)\t\(.observedAt)" as $node
  | .bindings[]?
  | [$node, .podNamespace, .podName, .containerName, (.generation|tostring)]
  | @tsv' | sort -u
```

An observation with `current=false` means that node has stopped reporting.
Its last bindings are kept rather than assumed gone, so investigate the node
before treating its Pods as updated. These observations are for diagnosis
only; Brewlet does not use them to decide cleanup. For rotation restart
selection, a retained older-generation or foreign-epoch binding for a running
Pod UID is evidence of actual execution and takes precedence over a
current-looking Pod pin. Pins are immutable under the chart's admission
policy; a disagreement therefore indicates bypassed or inconsistent state.

Node metrics are optional (`metrics.enabled=true`); see
[observability](observability.md). Useful metrics include
`brewlet_container_runtime_image_info`, `brewlet_runtime_image_generations`,
`brewlet_runtime_image_install_requests_total`,
`brewlet_runtime_image_install_duration_seconds` and
`brewlet_shared_storage_bytes`. Binding metrics identify the Pod and
container, inventory epoch, generation and digest.

`taskObservations` is a current snapshot, not history. To find which generation
a workload used at a past time, query retained binding metrics; see
[look up historical runtime bindings](observability.md#look-up-historical-runtime-bindings).

## Security boundary

Brewlet uses runc isolation and a privileged provisioner that you must trust.
It is not gVisor or Kata and adds no isolation between hostile tenants. Every
application process runs as non-root, with non-root groups, no capabilities
and no privilege escalation. The same rules, and the runtime-owned PATH, apply
to Exec sessions, probes and hooks. A runtime image without PATH or account
files is still run as a numeric non-root user, and CRI's default PATH is not
used.

Application files are confined to `/app`, so they cannot
replace runtime files. This does not control how the application loads its own
libraries or what volumes contain. Rotating the runtime does not fix
vulnerable libraries packaged with the application. Never package secrets into
application layers; they are world-readable. Any `/app` content in the runtime
image is hidden from the application; if the node cannot hide it, the
container fails to start rather than mixing runtime and application files.
See [security and hardening](security.md).

## Cleanup and revocation

When you remove a runtime ID from a pool or delete its `RuntimeImage`, new
containers can no longer start with it, while running containers keep their
runtime files. A disconnected node loses its authorization when it expires
after five minutes; node labels alone never authorize a start.

Cleanup removes each installed runtime, reverses the host configuration
Brewlet changed and stops the workers. Only then does it release its
finalizers. If a step fails, the runtime stays revoked and cleanup retries.

Delete resources and uninstall the chart normally. Uninstall waits for cleanup
and fails if it cannot complete. Do not force-delete finalizers, runtime
roots, leases or startup fences to make it succeed. Change Helm- or
GitOps-managed objects in their source.

The provisioner collects unused layers from the cache under
`/var/lib/brewlet/layers` after the `provisioner.gc.grace` period. If it
cannot confirm that no container, Exec session or mount still uses a layer, it
keeps the layer, even when no Pods appear to use it.

A node that was deleted or recreated keeps its original cleanup pending. A
replacement node does not clear it. To resolve it, follow the retirement
evidence process in [safe removal](uninstallation.md).

See the [node runbook](https://github.com/microsoft/brewlet/blob/main/provisioner/README.md)
for details.
