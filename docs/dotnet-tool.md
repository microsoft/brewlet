# .NET tool reference

The optional `Brewlet.Tool` package is a .NET local tool, run as
`dotnet brewlet`. It packages framework-dependent `dotnet publish` output as
Brewlet application layers and delegates every OCI operation to the
language-neutral Brewlet CLI. It does not run `dotnet publish`, install a
runtime, select a Pod runtime image, generate Kubernetes manifests or deploy
workloads. For the manual steps it automates, see
[.NET workloads](dotnet.md).

## Requirements

- A .NET 10 or later runtime to run the tool.
- A Brewlet CLI matching the tool version, available on `PATH` or specified
  with `--executable`.
- Output of `dotnet publish --self-contained false`, and an explicit image
  reference and platforms for `build`.
- Registry credentials for `push`, as for `brewlet push`.

## Install

The version in `release.json` does not by itself establish that the package
has been published. Until a release carries `Brewlet.Tool.<version>.nupkg`,
pack it from matching source and install it as a local tool from that folder:

```sh
make dotnet-tool    # writes dist/dotnet-tool/Brewlet.Tool.0.14.6.nupkg
dotnet new tool-manifest
dotnet tool install Brewlet.Tool --version 0.14.6 --add-source dist/dotnet-tool
```

A local tool is recorded in the tool manifest (`dotnet-tools.json`), so `dotnet tool restore`
gives every developer and CI job the same version. Use the tool version
matching the CLI; the examples below use `0.14.6`.

Distribution compared:

| Source | Setup |
| --- | --- |
| A `.nupkg` attached to a GitHub release | Download the file (no token for a public repository) and pass its folder with `--add-source`. |
| GitHub Packages NuGet feed | Every consumer, CI included, needs a token with `read:packages`, even for a public package, in a `nuget.config` package source. |

## Build and push

```sh
dotnet publish App/App.csproj --configuration Release \
  --output published --self-contained false
dotnet brewlet build registry.example.com/apps/dotnet-demo:v1 \
  --publish-dir published \
  --platform linux/amd64 --platform linux/arm64
dotnet brewlet push registry.example.com/apps/dotnet-demo:v1
```

`build` writes the same layout as `brewlet build` (`.brewlet/images/<REF>`
unless `--store` names another) and never contacts a registry. `push` uploads
that layout unchanged; with `--store` it also passes `--source REF`, so a
shared layout never publishes another reference's build.

What `build` does:

1. Finds the entry assembly from the single `*.runtimeconfig.json` (use
   `--entry NAME` when the directory holds several applications).
2. Refuses self-contained output (`includedFrameworks` in the runtime
   configuration) and output without a runtime configuration, such as Native
   AOT or single-file; package a Native AOT executable as a
   [native workload](native.md). Also refuses a staging directory, `--store`
   or `--result` inside the publish directory, because those files would be
   packaged too: run the tool from outside it. Symbolic links in these paths
   are resolved first, so a publish directory that links to the working
   directory is caught too.
3. Copies every file byte for byte into two layers that both map to `/app`:
   the runtime, native and resource assets of NuGet packages listed in
   `*.deps.json`, and everything else (the application's assemblies,
   `.deps.json`, `.runtimeconfig.json`, configuration and content). Package
   assets change less often, so the layers cache separately. Symbolic links
   are refused; files become `0644` (`0755` when any execute bit is set) and
   directories `0755` with a fixed time, so the same publish output gives the
   same digest.
4. Writes `launch.json` with an empty `command` and `args` starting with
   `/app/<Entry>.dll`, because the runtime image's `ENTRYPOINT`
   (`/usr/bin/dotnet` in Microsoft's images) prefixes argv.
5. Runs `brewlet build` with the layers and descriptor, then removes its
   staging directory under `.brewlet/dotnet/`.

## Options

| `build` option | Contract |
| --- | --- |
| `REF` | Image reference; required. |
| `--publish-dir DIR` | `dotnet publish` output; required. |
| `--platform OS/ARCH[/VARIANT]` | Required; repeat for a multi-platform index. No default is taken from the host. |
| `--entry NAME` | Entry assembly name, with or without `.dll`, when several applications share the directory. |
| `--launch FILE` | Authoritative hand-written descriptor, passed unchanged; cannot be combined with the process options below. |
| `--command TOKEN` | Repeatable. Tokens after the runtime `ENTRYPOINT`, before the entry assembly. Use `--command /usr/bin/dotnet` for a runtime image without an `ENTRYPOINT`. |
| `--arg VALUE` | Repeatable. Application arguments after the entry assembly. |
| `--working-dir PATH` | Absolute process working directory; default `/app`. |
| `--env NAME=VALUE` | Repeatable, ordered environment defaults. Stored in the image, so never secrets; `PATH` belongs to the runtime image. |
| `--result FILE` | Also write the CLI's JSON build result. |

| Shared option | Contract |
| --- | --- |
| `--store DIR` | OCI layout for `build` and `push`. |
| `--executable PATH` | The Brewlet CLI to run; default `brewlet`. |
| `--verbose` | Print each CLI command, quoted, before it runs. Environment variables are not printed. |
| `--push-result FILE` | `push` only: also write the CLI's JSON push result. |
| `--insecure` | `push` only: explicitly permit plain HTTP, for a local test registry. |

Refusals, and files the tool can't read or write (permissions, a full disk),
print `dotnet-brewlet: <reason>` and exit 1 before the CLI runs; usage
errors exit 2; a CLI failure passes its exit status through. Launch contract
violations keep the CLI's reason codes, such as `InvalidLaunchConfig` and
`InvalidPlatform`, and the CLI validates the descriptor again when it builds.

## CI

```yaml
- uses: actions/setup-dotnet@v4
  with:
    dotnet-version: "10.0.x"
- name: Install the Brewlet CLI and the matching .NET tool
  run: |
    # Install the Brewlet CLI as described in docs/installation.md, then:
    dotnet tool restore
- run: dotnet publish App/App.csproj -c Release -o published --self-contained false
- run: dotnet brewlet build "$IMAGE" --publish-dir published --platform linux/amd64 --platform linux/arm64 --result build.json
- run: dotnet brewlet push "$IMAGE" --push-result push.json
```

Keep `.brewlet/` out of version control and out of Docker build contexts.

## Coding agents

Every input is a flag and nothing prompts, so an agent can run the same
commands. Ask it to publish with `--self-contained false`, to pass the image
reference and platforms your platform team gave you rather than guessing, and
to stop on a nonzero exit instead of retrying with other options.

## Limits

- Framework-dependent output only; self-contained, single-file and Native AOT
  output are refused.
- RID-specific assets, P/Invoke and native libraries still need compatible
  Linux targets; the tool does not filter `runtimes/<rid>/` folders.
- ASP.NET Core applications need a runtime image that includes the ASP.NET
  Core shared framework.
