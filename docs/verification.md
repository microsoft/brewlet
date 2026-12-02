# Verification and limitations

This page explains what has been verified, what Brewlet does not claim, and
how to read fail-closed runtime errors. The sections on validation workflows
are for maintainers and contributors.

## What has been verified

Brewlet is validated on real Linux nodes with containerd 2, runc and cgroup v2,
using private [kind](https://kind.sigs.k8s.io/) clusters on native amd64 and
arm64 runners. The real-node end-to-end suite covers:

- Java, Python, Node.js and .NET applications packaged as v1 artifacts and run
  against pinned upstream runtime images, including shell-free images.
- Admission, startup fencing, cold OnDemand installation and Eager installation.
- Runtime source rotation, retention of old-generation Pods and opt-in workload
  restarts.
- Exec, non-root numeric identity, read-only root and `/app`, runtime-owned
  PATH, and retention across worker and containerd restarts.
- CRI filesystem accounting and eviction, revocation, uninstall and normal host
  cleanup.
- WebAssembly with Wasmtime and Spin.

The PR E2E's revoked-start probe covers **runtime-ID-level revocation** during
RuntimeImage deletion: after admission is bypassed, a bound Pod with an
explicit generation pin must fail to start with `RuntimeImageRevoked`. It
does not exercise **generation-specific revocation** through
`spec.revokedGenerations`. Go component tests separately cover rejection of a
revoked revision pin in admission and node-side resolution of a revoked
generation; those tests are not real-node end-to-end evidence.

Python is the only native-language qualification fixture. The Java (with the
Maven producer), Node.js, .NET and PHP example fixtures each run the real-node
runtime contract and a runtime rotation weekly against `main` in the
non-gating `language-e2e.yml` workflow; their results are not qualification evidence.

The [first local deployment](local-kubernetes.md) guide is also executed end to
end as part of the real-node suite.

Detailed requirements and recorded results are in the
[requirements ledger](https://github.com/microsoft/brewlet/blob/main/acceptance/requirements.json)
and the [validation status report](https://github.com/microsoft/brewlet/blob/main/acceptance/RESULTS.md).

## What Brewlet does not claim

- A stable (1.0.0) release. Versions below 1.0.0 are betas; see
  [release distribution](supported-release.md).
- Cloud-provider scale-from-zero. No EKS, Karpenter or AKS autoscaling has been
  executed; see [providers and fencing](providers.md).
- Better throughput, memory use or startup time than conventional containers.
- Shared application processes or heaps, or automatic JVM/interpreter tuning.
- Signature verification of application images or application dependency
  inventories; see [security](security.md#supply-chain-scope).
- Compatibility with descriptors, artifact formats, workload APIs, or
  persisted state from previous releases.
- A built-in vulnerability (CVE) scanner or package inventory.

## Interpreting failures

`RuntimeImageInstalling` means container creation is waiting for a cold
runtime to be installed and validated. `RuntimeImageInstallFailed` means the
installation failed. Neither lets workload code run before the runtime is
published.

`RuntimeImageClosed`, `RuntimeImageRevoked`, `RuntimeImageAuthorizationExpired`,
`RuntimeImageEpochMismatch` and `RuntimeImageUpdating` are deliberate
fail-closed checks. For `RuntimeImageClosed`, use an already-pinned workload
revision or ask the platform team to reopen the runtime. For the others, restore
valid approval or provisioning, or let the workload owner perform a normal
rollout. Do not bypass the check.

`RuntimePATHRequired` means a relative executable was requested and the runtime
has no approved PATH. Use the runtime's absolute executable path in the
application descriptor or the Exec/probe command. Do not add a Pod PATH
override or rely on an inferred shell or entrypoint.

If cleanup is blocked, inspect its original Node, profile and inventory
identity, its durable receipt and the actual task and mount references. An
attempted removal is not proof of absence. Preserve the diagnostics and follow
the [cleanup contract](operations.md#cleanup-and-revocation).

## Maintainers: validation workflows

| Workflow | Trigger | What it runs |
| --- | --- | --- |
| `PR validation` (`pr.yml`) | Pull requests | Only the checks, CodeQL languages, website build and real E2E impacted by the changed files. Native checks and E2E run on amd64; E2E uses the Python fixture; Node.js, .NET and PHP fixture changes are left to the weekly language workflow. Unknown paths and workflow changes select everything. |
| `Release Gate Tests` (`release-gate-tests.yml`) | Weekly on `main`, manual dispatch, and every release | Every check, every CodeQL language and the Python real E2E on native amd64 and arm64. |
| [`Kubernetes E2E`](https://github.com/microsoft/brewlet/actions/workflows/e2e.yml) (`e2e.yml`) | Wednesdays at 04:17 UTC on `main`, or manual dispatch | All nine native Kubernetes suites on both amd64 and arm64. PR validation and Release Gate Tests call the shorter `pr` scenario; those jobs appear under the caller's run. |
| `Language Example E2E` (`language-e2e.yml`) | Weekly on `main`, manual dispatch for any branch, architecture and language (or all) | One matrix job per fixture (Python, Java, Node.js, .NET, PHP, WebAssembly) running its real-node runtime contract and rotation; Java also runs the Maven producer and WebAssembly runs the Wasmtime and Spin examples. Non-gating. |

To run the same full suite on demand, select **Kubernetes E2E → Run workflow**,
choose `main`, and enter `main` as `expected_sha`. Leave `scenario` at `complete`
and `architecture` at `both`. The run uses the immutable commit GitHub captures
at dispatch. To test a previously selected commit or another branch, enter its
full 40-character commit SHA instead; a mismatch fails before checkout.

The [release workflow](supported-release.md#maintainers-cutting-a-release)
runs Release Gate Tests, including the Python real E2E on both architectures, for
the tagged commit before publishing. Strict promotion qualification
(`make acceptance` over fetched evidence) runs locally. Evidence handling is described in the
[acceptance README](https://github.com/microsoft/brewlet/blob/main/acceptance/README.md).

## Contributors: local checks

The revision-pin policy has API-server CEL evaluation tests in the Go suite.
To exercise the installed policy on a dedicated Kubernetes cluster, including
service-account impersonation, immutable pins, owner rebinding and Deployment
rollback annotation stripping, run:

```sh
python3 integration-tests/pin_policy.py \
  --kubeconfig /path/to/isolated-kubeconfig --admission-namespace brewlet
```

This requires Brewlet admission installed from the checkout and permission to
impersonate its service account. It creates and removes an invocation-owned
namespace; it verifies API enforcement, not node execution.

Set up a development checkout as described in
[CONTRIBUTING.md](../CONTRIBUTING.md), then run:

```sh
make test
make acceptance
python3 site/scripts/tutorial_check.py
```

`make test` runs the Go, Maven and offline Python checks. It does not prove
Linux mounts, real scheduling or provider behavior. `make acceptance` checks
recorded evidence; it does not create a cluster. `tutorial_check.py` checks the
local deployment guide's shell structure. With `--run` it executes the guide on
one new private kind cluster with a random `brewlet-` name, including HTTP, source rotation,
old-generation Pod retention and normal cleanup. Native kernel tests need
isolated Linux privileges; a skipped kernel test is not real-node proof.
