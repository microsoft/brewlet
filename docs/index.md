# Ship the app. Not the runtime.

Brewlet manages golden image runtimes for workloads published as OCI artifacts,
bringing those runtimes back to the infrastructure level, like the OS or
Kubernetes. A runtime is most often a language runtime, but it can be anything
the application needs and does not carry itself, such as an application server,
a WebAssembly engine, shared native libraries or a hardened userland. The application remains the workload; its runtime is supplied
by infrastructure instead of being bundled into every application image.

Publish code, libraries, other application files and an explicit launch
descriptor as an OCI application image. Infrastructure provisions approved, digest-pinned runtime
roots on the node, and Brewlet composes the application with its selected runtime
when a container is created.

**Start here:** [run your first local service](local-kubernetes.md),
[package an application](applications.md), or
[enable runtime infrastructure](installation.md).

For a quick command and deployment reference, see the
[Brewlet cheat sheet](cheat-sheet.md).
Operators can inspect runtime approvals, placement, node evidence and events in
the [Brewlet Dashboard](dashboard.md), installed on the cluster or run locally.

Choose a [workload guide](language-recipes.md) for complete Java, Python,
Node.js, .NET, PHP and WebAssembly workflows. These are tested examples under one
generic execution contract, not an exhaustive built-in runtime catalog.

Read
[when to use Brewlet](choosing-brewlet.md) before selecting it for a workload.

## One mechanism, any runtime

Java, Python, Node.js, .NET, PHP and WebAssembly use the same generic artifact,
inventory, provisioning and execution path. Core does not detect languages, infer
entrypoints, select interpreters or inject VM tuning.

| Application workload | Runtime infrastructure |
| --- | --- |
| Application files, including libraries, under `/app`. | Runtime image root, userland and authoritative PATH. |
| Optional command, arguments, environment and working directory in `launch.json`. | Runtime image `ENTRYPOINT`/`CMD`, approved IDs and digest sources. |
| Supported OCI platforms. | Pool placement, Eager/OnDemand policy and runtime compatibility. |
| Reviewed native Kubernetes workloads and resources. | Node provisioning, authorization, fencing and cleanup. |

The application image does not contain the platform runtime root. Standard OCI
registries and kubelet pulls still deliver application layers. Each workload
retains its own process and resources; shared files do not imply shared heaps.

## Native Kubernetes, deliberately

Opt in using `runtimeClassName: brewlet` and select each managed container with
`runtime-image.brewlet.sh/<container-name>: <id>` in Pod annotations. Unselected
containers, including sidecars and debug containers, keep ordinary OCI
behavior. Use ordinary Deployments, StatefulSets, DaemonSets, Services and
HPAs. Brewlet has no language-specific or replacement workload CRD.
Existing non-Brewlet workloads continue to use their ordinary runtime.

## Know what is verified

Brewlet is pre-GA beta software. The workload guides and the local
tutorial are tested examples, not a cloud-provider autoscaling certification
or a performance benchmark. Read the
[verification and limitations](verification.md) before evaluating the system
on an isolated node.
