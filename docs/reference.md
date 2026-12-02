# Contracts and glossary

This is a reader's map of the implemented contract. The
[specification](../specs/SPECIFICATION.md), current
CRDs and [CLI reference](cli-reference.md) remain authoritative.

## Launch descriptor

| Field | Contract |
| --- | --- |
| `schemaVersion` | Exactly 1. |
| `process` | Required object; may be empty. |
| `process.command` | Optional application argv; `command[0]` must be nonempty. No language detection. |
| `process.args` | Optional ordered arguments appended after `command`, not shell text. |
| `process.workingDir` | Optional canonical absolute path; default `/app`. |
| `process.env` | Optional ordered `{name,value}` entries with unique names; PATH forbidden. |

The runtime image `ENTRYPOINT` always prefixes argv. A nonempty Pod `command`
replaces the launch command and ignores launch args; Pod `args` supplies the
replacement args when set. Pod `args` alone replaces launch args while
preserving launch command. With no Pod override, declared launch fields replace
the runtime `CMD`; if both launch fields are omitted, the runtime `CMD` is
inherited.

Unknown/duplicate fields, invalid paths and config-mirror drift fail validation.
The final launch layer contains exactly one regular `launch.json`. The OCI
config must canonically mirror the placeholder `Entrypoint`
`["/.brewlet/runtime-entrypoint"]`, `Cmd` (`command`+`args`), Env and working
directory, with empty User.
The manifest carries `brewlet.sh/artifact-version=1`.

Brewlet's artifact and launch versions are independent of OCI image manifests
and indexes, whose external `schemaVersion` remains `2`.

Application layers remain under `/app`; unsafe links, private
permissions, set-ID entries, devices and extended attributes are rejected. On
macOS, `brewlet build` ignores only the host-local `com.apple.provenance` and
`com.apple.quarantine` attributes, which are never written into layers.
Allowed whiteout/opaque semantics are validated as metadata, not ordinary files.
Explicit OCI platforms are producer assertions; they do not schedule Pods.

## Public workload annotations

| Annotation | Location | Meaning |
| --- | --- | --- |
| `runtime-image.brewlet.sh/<container-name>` | Pod metadata | Optional explicit approved runtime ID for that container; absent means ordinary OCI. |
| `runtime-generation.brewlet.sh/<id>` | Pod and workload revision metadata (admission-owned) | JSON `{id,inventoryUID,generation,digest}` exact generation pin for the selected runtime ID. Written only by admission; user values are discarded and changes are denied. |
| `runtime-rollout.brewlet.sh/<id>` | Pod template metadata (operator-owned) | JSON `{id,inventoryUID,generation}` rollout trigger written by rotation restarts; it creates a new revision but does not select a generation itself. |
| `brewlet.sh/restart-on-rotation` | Native workload controller metadata | Opt-in `"true"` when restart coordination is enabled cluster-wide. |

Selections are immutable after a container is declared. A future managed
ephemeral name may be reserved before adding it through the ephemeral-container
subresource. Every Pod of a ReplicaSet, ControllerRevision or Job reuses the pin
admission recorded on that revision; standalone Pods pin the current allocated
generation when it is not revoked.
A pin's epoch must match, its generation must be retained in
`status.history` and not revoked, and its digest must match the approved
generation. Duplicate/escaped duplicate JSON members are rejected.

Node capability labels and the startup fence are described in
[provider configuration](providers.md). Owner claims, runtime-binding
observations and revocation ledgers are protected infrastructure state, not
application inputs to patch.

## Failure boundaries

| Reason/category | Meaning |
| --- | --- |
| `InvalidRuntimeImageID`, `UnknownRuntimeImage`, `RuntimeImageRequired` | Invalid runtime ID, missing inventory entry, or managed container without a runtime selection. |
| `UnsupportedArtifact`, `InvalidPlatform`, `LaunchConfigMismatch`, `LayerPathViolation` | Invalid app graph, platform, launch configuration or confinement. |
| `NoCompatibleRuntime`, `RuntimeImageNotInstalled`, `UnsupportedWorkloadController` | No eligible profile offers the selection, the node profile does not offer the ID, or admission cannot resolve a supported workload controller/revision. |
| `RuntimeImageInstalling`, `RuntimeImageInstallFailed`, `RuntimeImageUpdating` | Exact generation is being installed, installation is in backoff, or local authorization/publication is awaiting the approved target. |
| `RuntimePATHRequired` | Relative executable without a runtime PATH. |
| `LaunchCommandRequired` | Runtime `ENTRYPOINT` and effective `CMD` are both empty. |
| `RootNotSupported`, `PrivilegeEscalationNotSupported` | Prohibited process identity/security. |
| `ReadOnlyRootRequired` | A writable container root was requested or reached the shim. |
| `RuntimeMountNotAllowed` | Mount/device destination is unapproved, aliases runtime paths or overlaps another workload mount. |
| `InvalidRuntimeMountPolicy` | Invalid platform data/configuration mount declarations. |
| `RuntimeImageClosed`, `RuntimeImageReferenced` | Admission is closed to this new pin, or revocation/deletion is blocked by retained references. |
| `RuntimeImageRevoked`, `RuntimeImageAuthorizationExpired` | The pinned generation was revoked, or local authority to start has expired. |
| `RuntimeImageEpochMismatch`, `InvalidRuntimeGeneration`, `RuntimeGenerationUnavailable`, `RuntimeGenerationPinMissing` | The pin has a foreign inventory UID, malformed/contradictory values, a generation no longer authorized or retained, or is missing. |
| `StartupTaintTolerationNotSupported` | Application Pod tolerates Brewlet's startup fence. |
| `node-advertisement-failed`, `ownership-fence-failed` | Provisioning cannot safely withdraw/publish node capability or prove current ownership. |
| `ExecStateUnavailable` | Protected initial state is missing or unusable. |

`InventoryUnavailable` is an admission HTTP 503 response, not a rejection
reason. Observe stable reason codes separately from free-form details. Actual
source, webhook, controller, Kubernetes API and host failures may carry
additional diagnostics; see the [specification's observability catalogue](../specs/SPECIFICATION.md#13-observability).
[Troubleshooting](troubleshooting.md) supplies actions rather than a reason list alone.

## Host and protocol names

| Name/path | Purpose |
| --- | --- |
| `RuntimeClass/brewlet` | Selects containerd handler `brewlet`. |
| `io.containerd.brewlet.v2` | Containerd runtime identifier; not a product release selector. |
| `containerd-shim-brewlet-v2` | Shim executable name that containerd derives from the runtime identifier. |
| `/opt/brewlet/runtimes` | Root-owned runtime generations, authority and task lease state. |
| `/var/lib/brewlet/layers` | Immutable verified application-layer cache. |

Do not expose or modify protected host state through workload mounts.
The executable's `-v2` is a Runtime v2 naming convention, not a claim that the
task wire protocol must be version 2.

## Glossary

**Artifact:** the application OCI graph, including launch metadata and payloads.
**Runtime ID:** administrator-owned compatibility name, not a version range.
**Inventory epoch:** the RuntimeImage's Kubernetes UID.
**Generation:** monotonic allocated target within that epoch.
**Current:** atomically published validated root/metadata, not every task's runtime.
**Authorization:** short-lived separately renewed local permission for new starts.
**Lease:** durable binding protecting a task's exact runtime generation.
**Capability:** scheduling information, not authorization by itself.
**Golden:** approved runtime image, not necessarily custom-built.
