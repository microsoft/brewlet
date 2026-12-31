# .NET workloads

## How it works

Brewlet delivers your application separately from the .NET runtime. For a
framework-dependent .NET application, you publish assemblies, required
configuration and an explicit launch descriptor as an OCI image, without the
.NET runtime. The platform approves and provisions a compatible
[runtime image](runtime-images.md), and your Kubernetes Deployment selects it
by runtime ID. Brewlet runs the declared `dotnet` command with your
application files mounted read-only under `/app`.

Self-contained builds carry their own runtime, so they do not get this
separation of the .NET runtime. Their Linux userspace can still be
platform-managed.

.NET Native AOT applications are considered native workloads: they launch a
compiled executable directly rather than using a platform-supplied `dotnet`
runtime. See [Native (Go, Rust, etc)](native.md) for the platform-managed golden
image model and its maintenance boundaries.

Dependencies must be included as ordinary files in the application image.
Brewlet does not run NuGet or infer your publishing model.

New workload revisions pin the current approved runtime generation; replacement
Pods of an existing revision keep its pin. A runtime rotation never patches a
running CLR process. See [concepts](concepts.md) and the
[launch descriptor](reference.md#launch-descriptor) for the execution model.
The runtime root is also read-only, so temporary files and caches need
[explicit writable volumes](resources.md#probes-exec-files-and-shutdown).

## Runtime images

This guide uses Microsoft's Ubuntu chiseled image,
`mcr.microsoft.com/dotnet/runtime:10.0-noble-chiseled`, which can be approved
unchanged. It is distroless, has no shell or set-ID binaries, and runs as the
non-root `app` user (UID 1654). Its `ENTRYPOINT` is `/usr/bin/dotnet`, which
shapes the [launch descriptor](#write-the-launch-descriptor) below.

The default Debian-based `mcr.microsoft.com/dotnet/runtime` tags are rejected:
they contain setuid tools such as `chage`, `su` and `mount`. The provisioner
logs `runtime setuid/setgid entry usr/bin/chage` and the NodeProfile stays
`Provisioning`. If you need such an image, remove the set-ID bits in your
golden image pipeline, as the
[fixture Dockerfiles](https://github.com/microsoft/brewlet/tree/main/integration-tests/fixtures/runtimes)
do.

The .NET example fixture runs weekly against `main` in the
[language example workflow](https://github.com/microsoft/brewlet/blob/main/.github/workflows/language-e2e.yml),
using those adapted Debian-based 10.0 images
([fixture digests](../integration-tests/fixtures/runtimes/rotation.json)). It
does not gate pull requests or releases; Python is the only qualification
fixture (see [verification](verification.md)). These images are test inputs,
not a security recommendation.

Always use the runtime ID and platforms supplied by your platform team. This
guide assumes the chiseled runtime under the example ID `dotnet-10`.

## Publish the application

This guide uses the sample application from the Brewlet repository. It has a
main `App.dll` and a separate `Greeting.dll` dependency, and pins .NET SDK
10.0.401 in `global.json`.

1. Get the sample and publish it framework-dependent. Run `dotnet publish`
   from the project directory so the pinned SDK is used:

    ```sh
    git clone --depth 1 --branch v0.14.6 https://github.com/microsoft/brewlet.git
    cp -R brewlet/integration-tests/fixtures/dotnet dotnet-demo
    cd dotnet-demo
    dotnet publish App/App.csproj --configuration Release \
      --output published --self-contained false --nologo
    ```

2. Split the output into two application layers:

    ```sh
    mkdir application dependencies
    chmod 0755 application dependencies
    install -m 0644 published/App.dll published/App.deps.json \
      published/App.runtimeconfig.json application/
    install -m 0644 published/Greeting.dll dependencies/
    ```

The `.deps.json` and `.runtimeconfig.json` files belong with the application.
This sample deliberately moves one assembly into its own layer; do not split
arbitrary publish directories blindly. For a real application, include every
required native, configuration and content file.

The optional [.NET tool](dotnet-tool.md) automates the layer split, the
launch descriptor and the build below from the same publish output:

```sh
dotnet brewlet build registry.example.com/apps/dotnet-demo:v1 \
  --publish-dir published --platform linux/arm64
dotnet brewlet push registry.example.com/apps/dotnet-demo:v1
```

The manual steps follow.

## Write the launch descriptor

Save as `launch.json`:

```json
{
  "schemaVersion": 1,
  "process": {
    "args": [
      "/app/App.dll"
    ],
    "workingDir": "/app"
  }
}
```

The descriptor has no `command`, because the runtime image `ENTRYPOINT`
(`/usr/bin/dotnet`) always prefixes argv. Adding `"command": ["dotnet"]`
would start `dotnet dotnet /app/App.dll`, and the Pod would crash with
`The application 'dotnet' does not exist`. A runtime image without an
`ENTRYPOINT`, such as the Debian-based tags, needs
`"command": ["/usr/bin/dotnet"]` instead.

`Greeting.dll` must resolve beside `App.dll`, so both layers map to `/app`.

## Build and push

Run on Linux or macOS. On macOS, follow the
[producer filesystem requirements](applications.md#producer-filesystem).
Replace the registry with your own:

```sh
brewlet build registry.example.com/apps/dotnet-demo:v1 \
  --platform linux/arm64 \
  --launch launch.json \
  --layer "./dependencies:/app" \
  --layer "./application:/app"
brewlet push registry.example.com/apps/dotnet-demo:v1 --push-result push.json
```

A .NET assembly is not automatically platform-independent: RID-specific
assets, P/Invoke and native libraries still need compatible Linux targets.
Dependencies are assembled into the application when you build the image;
Brewlet never runs NuGet restore at container startup.

## Approve the runtime

The platform team approves the chiseled runtime by digest, with its non-root
user, and offers it on a pool:

```yaml
apiVersion: node.brewlet.sh/v1alpha1
kind: RuntimeImage
metadata:
  name: dotnet-10
spec:
  source:
    image: mcr.microsoft.com/dotnet/runtime@sha256:<10.0-noble-chiseled-digest>
  volumeMountPaths: ["/tmp"]
  user: {uid: 1654, gid: 1654}
```

Add `dotnet-10` to a NodeProfile's `runtimeImages`, as described in
[runtime images and pools](runtime-images.md). A .NET patch release is then a
platform change: approve the new chiseled digest and replace Pods, without
rebuilding the application (see
[rotate without rebuilding](operations.md#rotate-without-rebuilding-application-bytes)).

## Deploy

Replace the image digest, runtime ID, platform and namespace with values from
your platform team. Resource values are examples, not a CLR memory budget.

```yaml
apiVersion: apps/v1
kind: Deployment
metadata:
  name: dotnet-demo
  namespace: apps
spec:
  replicas: 1
  selector:
    matchLabels: {app: dotnet-demo}
  template:
    metadata:
      labels: {app: dotnet-demo}
      annotations:
        runtime-image.brewlet.sh/app: dotnet-10
    spec:
      runtimeClassName: brewlet
      nodeSelector: {kubernetes.io/arch: arm64}
      containers:
        - name: app
          image: registry.example.com/apps/dotnet-demo@sha256:<application-digest>
          securityContext: {readOnlyRootFilesystem: true}
          resources:
            requests: {cpu: 100m, memory: 128Mi}
            limits: {cpu: "1", memory: 768Mi}
          readinessProbe:
            httpGet: {path: /, port: 8000}
```

Registry credentials, non-root defaults and volumes work as described in
[Package and deploy](applications.md#native-workload-example).

The sample has its own HTTP listener and does not need ASP.NET Core. An
ASP.NET Core application must select a runtime image that includes the
ASP.NET Core framework, such as `mcr.microsoft.com/dotnet/aspnet:10.0-noble-chiseled`;
a plain .NET runtime image is not interchangeable with it.

## Verify

1. Wait for the rollout and run the probe through `kubectl exec`:

    ```sh
    kubectl -n apps rollout status deployment/dotnet-demo --timeout=5m
    kubectl -n apps exec deployment/dotnet-demo -- /usr/bin/dotnet \
      /app/App.dll --probe "two words"
    ```

    The output includes `"arguments":["--probe","two words"]` and the chiseled
    image's non-root `"uid":1654`. `kubectl exec` does not pass through the
    runtime `ENTRYPOINT`, so it names `/usr/bin/dotnet` explicitly.

2. Forward the port and query the service from another terminal:

    ```sh
    kubectl -n apps port-forward deployment/dotnet-demo 18080:8000
    curl --fail http://127.0.0.1:18080/
    ```

    Expect `"language":"dotnet"`, the actual CLR version and
    `"dependency":"shared-contract"`. Stop the port-forward afterwards.

3. Check the [actual runtime binding](observability.md#logs-and-actual-bindings)
   to confirm which runtime image the Pod uses.

## Pitfalls and limits

- The SDK used to publish and the runtime used to deploy are separate choices.
  Pin the SDK and select a compatible runtime ID explicitly.
- Chiseled images set `DOTNET_SYSTEM_GLOBALIZATION_INVARIANT=true` and omit
  ICU and time zone data. If your application needs culture-specific
  formatting or time zones, approve the `10.0-noble-chiseled-extra` variant.
- Framework-dependent, self-contained, single-file and Native AOT outputs have
  different loader and native-asset needs. This guide covers only the
  framework-dependent case.
- Shared runtime files do not mean a shared CLR heap. Brewlet injects no
  CLR or GC tuning. Size memory from your own tests (the sample's process plus
  `kubectl exec` probes ran out of memory at a 256Mi limit), and mount writable
  data and temp locations explicitly.
