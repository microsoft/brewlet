# Julia on Brewlet

This example packages a small Julia HTTP service as an application artifact.
The service uses Julia's `Sockets` and `Statistics` standard libraries to
return a sample mean and standard deviation. Julia itself comes from a
separately chosen runtime image, not the application artifact.

## Build and run locally

With Docker and the Brewlet CLI on `PATH`, run:

```sh
cd examples/julia
bash build.sh
docker build -f Dockerfile.golden -t brewlet-julia-golden:1 .
brewlet run example.local/julia:1 \
  --store build/image \
  --runtime julia-1.10=brewlet-julia-golden:1 \
  --name brewlet-julia-example -p 127.0.0.1:18080:8080
```

In another terminal:

```sh
curl http://127.0.0.1:18080/
```

For Julia 1.10.14, the response is:

```json
{"julia":"1.10.14","sample_size":5,"mean":21.0,"sample_stddev":2.37}
```

Stop the container with `docker stop brewlet-julia-example`.

The application layer contains only `src/server.jl`; `launch.json` invokes
Julia directly and disables startup files and compiled-module caching, so this
example needs no writable directory or third-party packages. `build.sh` targets
the Docker engine's architecture.

`Dockerfile.golden` derives a non-root runtime from the pinned official Julia
image, removes set-ID bits, and removes file capabilities when `getcap` is
available. This is an example of preparing a runtime for Brewlet's checks, not
a production-hardening claim.

## Deploy to Kubernetes

With Docker buildx and a Brewlet-enabled cluster, publish and approve the
golden runtime in a registry accessible to your nodes:

```sh
ARCH="$(docker info --format '{{.Architecture}}' | sed 's/x86_64/amd64/; s/aarch64/arm64/')"
RUNTIME_REPO=registry.example.com/golden/julia
docker buildx build --platform "linux/$ARCH" -f Dockerfile.golden \
  --output type=oci,dest=build/golden.tar .
mkdir -p build/golden
tar -xf build/golden.tar -C build/golden
brewlet push "$RUNTIME_REPO:1.10" --store build/golden
brewlet k8s runtime add julia-1.10 --image "$RUNTIME_REPO:1.10" \
  --uid 65532 --gid 65532 --platform "linux/$ARCH"
```

Add `julia-1.10` to a `NodeProfile` for the target nodes and wait for that
profile to become Ready; see [runtime images](../../docs/runtime-images.md).

Publish the application artifact and substitute its registry reference in the
deployment. This uses Python 3 to read the pushed digest:

```sh
APP_REPO=registry.example.com/apps/julia
brewlet push "$APP_REPO:1" --source example.local/julia:1 \
  --store build/image --push-result build/app-push.json
APP_IMAGE="$APP_REPO@$(python3 -c 'import json; print(json.load(open("build/app-push.json"))["digest"])')"
sed "s|APP_IMAGE|$APP_IMAGE|g" deployment.yaml | kubectl apply -f -
kubectl rollout status deployment/julia-example
kubectl port-forward service/julia-example 18080:8080
```

The deployment uses a read-only root filesystem and a readiness probe against
the service; run the same `curl` command in another terminal. Registry
credentials and cluster access depend on your setup. For a disposable local
HTTP registry, add `--insecure` to the Brewlet push and runtime-add commands.

The local run and Kubernetes deployment were exercised on Linux arm64, using
Julia 1.10.14, a CLI built from that checkout, and the Brewlet 0.14.0 Helm
chart. For a rerun, use the 0.14.1 chart; other architectures have not been
tested.
