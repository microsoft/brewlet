# Security and hardening

Brewlet preserves the container isolation runc already provides, and it does
not add a gVisor or Kata sandbox, a shared process model, or another
boundary for a hostile tenant.

## Trust boundaries

Each row names a boundary, the trusted authority for that boundary, and what
an application cannot authorize.

| Boundary | Trusted authority | What an application cannot authorize |
| --- | --- | --- |
| Runtime source | Reviewed RuntimeImage, digest and inventory UID. | A Pod-supplied runtime digest or a label alone. |
| Host mutation | UID-bound NodeProfile, node claim and fenced provisioner. | A first-use request marker or generated worker edit. |
| Application publication | Verified OCI graph, strict launch/config mirror and `/app` confinement. | Runtime path replacement through app layers. |
| Initial/Exec process | Non-root numeric identity and protected initial state. | Root groups, capabilities, privilege escalation or a CRI PATH fallback. |
| Reclamation | Complete task, Exec and cross-process mount evidence. | A Pod list that merely appears empty. |

The provisioner is privileged and changes host containerd configuration, so
who may approve runtime sources, create profiles, and edit offering pools
has to be limited. A minimally packaged but malicious approved runtime is
still trusted code, and image minimalism does not replace approval.

## Immutable code, explicit writable data

Application files, including libraries and dependencies, are confined to
read-only, world-readable `/app`. Use separate volumes for writable data.
Runtime `/app` content is hidden from the application, which does not
inherit it.

The entire runtime-visible root is also required to be read-only. Admission
defaults that root to read-only and validates the requirement. The shim
refuses a writable root independently of admission. There is no
writable-root escape hatch based on ordinary file permissions.

Workload volume/device destinations outside `/app/` require the immutable,
platform-owned `RuntimeImage.spec.volumeMountPaths` policy. Both read-only
and read-write overlays are constrained. Symlink aliases and overlapping
workload mounts are rejected. Narrow CRI/system mount exceptions remain.
Administrators must designate data/configuration zones in that policy, not
executable/library installations.

Intentionally mounted data/system zones are excluded from this protection,
and the application can still execute its own code. Dynamic-library
environment and explicit volumes remain application behavior, and
confinement does not sanitize malicious application code.

Optional account databases and PATH do not weaken numeric non-root
enforcement. Runtime set-ID binaries and file capabilities remain
prohibited. An incompatible source needs a reviewed derived image or a
different runtime, not a policy bypass.

## Supply-chain scope

Digests provide integrity, and a digest is not a statement about who built
an image or whether it is safe. Brewlet does not verify application image
signatures at admission, so enforce any application signature or admission
policy with separate platform tooling, because that verification is not
built into the shim.

## Operational checklist

- Review source provenance, platforms, numeric identity, and compatibility
  IDs.
- Limit profile pools and component/recovery RBAC; separate developer
  publishing from runtime approval.
- Preserve runtime-owned PATH, non-root groups, no capabilities, and no
  privilege escalation.
- Configure registry and application trust independently; do not disable TLS
  verification.
- Verify actual bindings and completed rollouts rather than desired targets.
- Keep startup fences until independently validated readiness.
- Preserve original identities, leases, journals, and receipts during
  recovery.

Because a runtime update remediates only runtime-root content, libraries
packaged under `/app` are outside that remediation, so updating them
requires rebuilding and republishing the application. For missing hosts and
unresolved cleanup, use [safe removal](uninstallation.md).
