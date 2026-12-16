# Why not just an Operator and CRDs?

An Operator and its custom resources are a good way to describe and reconcile
desired state. Brewlet uses Kubernetes APIs for runtime approval, node-pool
placement and workload policy. Those APIs do not, on their own, change how a
container runtime constructs a container or starts its processes.

That distinction matters because Brewlet's central operation happens at
container creation: combine application files with a separately approved runtime
root, then start the process inside that combined filesystem. Kubernetes
admission can validate or mutate a Pod before it is scheduled, but it does not
assemble the container root filesystem or control later `exec` requests.

## What the Operator and APIs handle

Brewlet's control plane defines and reconciles declarative intent:

- `RuntimeImage` records which runtime image and identity the platform approves.
- `NodeProfile` declares which runtime IDs are offered on which node pools and
  whether they are installed eagerly or on demand.
- Admission validates runtime selections, applies workload defaults, steers
  scheduling toward compatible nodes and pins each workload revision to a
  runtime generation.
- The operator coordinates node provisioning, observes status and supports
  lifecycle actions such as rotation and cleanup.

These are Kubernetes-native responsibilities. Workloads remain Deployments,
StatefulSets and DaemonSets; Brewlet does not replace them with a workload CRD.

## What needs node-level execution support

The selected container's runtime is resolved after scheduling, when the
container runtime creates its task. Brewlet's shim participates in that path,
and its provisioner prepares and authorizes runtime roots on nodes. Together
they provide behavior an Operator cannot get from reconciliation alone:

| Behavior | Why Kubernetes objects alone are insufficient |
| --- | --- |
| Compose the runtime root with application layers | A Pod manifest can select images and mounts, but it cannot make application layers become `/` over a different, complete runtime root. |
| Share a read-only runtime root on a node | A controller can distribute files, but it does not make the container runtime use that shared root as each selected container's filesystem. |
| Install an OnDemand runtime during first use | A controller can request installation, but the node's container-create path must wait for the exact generation or return a clear failure. |
| Enforce the pinned generation and current authorization at start | Admission records the revision's pin; the shim checks that pin and local authorization when creating each task, including restarts. |
| Keep a generation leased while a task uses it | Rotation and garbage collection must coordinate with actual container and mount references, which are visible at the node. |
| Apply the same process environment and identity to `exec` | `kubectl exec`, exec probes and lifecycle hooks create additional processes after Pod admission; the shim restores the container's protected runtime state. |
| Enforce runtime-specific filesystem and privilege boundaries | Admission validates submitted Pods, while the shim independently checks the effective OCI root, identity, capabilities and mounts before execution. |
| Handle managed and ordinary containers in one Pod | The shim can classify each container, composing selected containers while delegating unselected ones unchanged to runc. |

These controls complement admission rather than replace it. Admission gives
users early validation and useful scheduling behavior. Node-side checks protect
the execution boundary if a Pod bypasses admission or if state changes between
admission and container creation.

## Could another Operator implement this?

Yes. An Operator could coordinate the same APIs and lifecycle. But to provide
Brewlet's execution behavior, it would also need node software that integrates
with the container runtime: for example, a privileged provisioner plus a
containerd shim or an equivalent runtime extension. That node integration is
the part that assembles the root filesystem and enforces the start-time
contract; it is not supplied by CRDs.

There are also native alternatives when those guarantees are not needed. A
conventional image can bundle the runtime and application. Kubernetes image
volumes can publish them separately and mount one into the other, while an
Operator can manage catalog selection or template updates. Those approaches
can be a better fit, but mounting a runtime image is not the same as making its
root filesystem the container's root, sharing Brewlet's node-local runtime
root, or applying Brewlet's start and `exec` checks. See
[when to use Brewlet](choosing-brewlet.md) for the trade-offs.

The short version: **CRDs describe and govern the runtime; node-level runtime
integration makes it the environment the process actually runs in.** Brewlet
uses both because the control plane and the container execution path solve
different parts of the problem.
