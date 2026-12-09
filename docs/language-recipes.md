# Workload guides

Brewlet has no built-in language modes. For every language you:

1. Build your program and resolve its dependencies with your usual tools.
2. Write a `launch.json` with explicit file paths. If the runtime does not
   supply an entrypoint, specify the executable.
3. Package and push with `brewlet build` and `brewlet push`, declaring only
   platforms on which your files actually work.
4. Deploy with an approved runtime ID that provides a compatible execution
   environment.

Brewlet infers no paths. Check that the executable path in your launch
descriptor exists in the runtime image you select or in your packaged
application under `/app`.

This page shows a launch descriptor for each language. Use the dedicated guides
for a complete workflow.

| Workload | Guide focus |
| --- | --- |
| [Java](java.md) | Executable, thin and framework JAR layouts, WARs and EARs on a platform-provided servlet container or application server, Maven, classpath/module choices and packaged dependencies. |
| [Python](python.md) | Import layout, resolved dependencies, interpreter ABI and read-only execution. |
| [Node.js](nodejs.md) | ES modules/CommonJS, dependency paths and native addons. |
| [.NET](dotnet.md) | Framework-dependent publishing, managed/native assets and runtime compatibility. |
| [Native (Go, Rust, etc)](native.md) | Platform-managed golden userspace, native compatibility and direct executable launch, with a Rust example. |
| [PHP](php.md) | Composer dependencies, runtime-owned extensions and patching PHP without rebuilding. |
| [WebAssembly](webassembly.md) | Explicit Wasmtime/Spin hosts, guest interfaces, capabilities and cache isolation. |

Other languages work the same way. The tested
[fixtures](https://github.com/microsoft/brewlet/tree/main/integration-tests/fixtures)
cover Java, Python, Node.js and .NET. Unmodified distroless runtime images are
also tested for Java, Python, Node.js and static binaries on arm64. Resolve
dependencies with your ecosystem tools and package them as application files.

## Python

Read the [complete Python guide](python.md). A distroless Python runtime image's
`ENTRYPOINT` is already `/usr/bin/python3.13`, so the descriptor supplies only
the script as its `CMD`:

```json
{
  "schemaVersion": 1,
  "process": {
    "args": [
      "/app/src/main.py"
    ],
    "workingDir": "/app",
    "env": [
      {
        "name": "PYTHONPATH",
        "value": "/app/dependencies"
      },
      {
        "name": "PYTHONDONTWRITEBYTECODE",
        "value": "1"
      }
    ]
  }
}
```

```sh
brewlet build registry.example.com/apps/python:v1 --platform linux/arm64 \
  --launch launch.json --layer ./dependencies:/app/dependencies \
  --layer ./src:/app/src
brewlet push registry.example.com/apps/python:v1
```

Resolve compatible dependencies before packaging. A native wheel is not made
portable by repeating platform flags. The [local tutorial](local-kubernetes.md)
uses stdlib Python and needs no host Python package installation.

## Java

Read the [complete Java guide](java.md). The Microsoft Build of OpenJDK image
`mcr.microsoft.com/openjdk/jdk:25-distroless` sets
`ENTRYPOINT ["/usr/jdk/bin/java"]`, so a thin-JAR classpath descriptor only
supplies arguments:

```json
{
  "schemaVersion": 1,
  "process": {
    "args": [
      "--class-path",
      "/app/app.jar:/app/lib/*",
      "sh.brewlet.fixture.Main"
    ],
    "workingDir": "/app"
  }
}
```

Package a directory containing `app.jar` at `/app` and dependency files at
`/app/lib`, or use the optional Maven producer described in
[application packaging](applications.md#optional-maven-producer). The plugin
generates the Java launch arguments; it does not deploy Kubernetes resources.

The artifact is not limited to JARs. A WAR or EAR can run on an application server
supplied by the runtime image; see
[WAR and EAR applications](java.md#war-and-ear-applications-on-a-platform-provided-application-server).

JPMS modules, AppCDS archives and Java agents work when you package the files
and write the matching JVM arguments in `launch.json`. Brewlet does not rewrite
Java launch arguments for you.

## Node.js

Read the [complete Node.js guide](nodejs.md). The distroless Node.js image's
`ENTRYPOINT` is already `/nodejs/bin/node`, so the descriptor supplies only the
module as its `CMD`:

```json
{
  "schemaVersion": 1,
  "process": {
    "args": [
      "/app/src/main.mjs"
    ],
    "workingDir": "/app"
  }
}
```

This example imports its dependencies from `/app/dependencies` by relative
ES-module path; `NODE_PATH` does not apply to ES modules. Resolve dependencies for the
runtime/architecture outside Brewlet and package the actual layout explicitly.

## .NET

Read the [complete .NET guide](dotnet.md). Microsoft's chiseled images, such
as `mcr.microsoft.com/dotnet/runtime:10.0-noble-chiseled`, are distroless,
non-root and set `ENTRYPOINT ["/usr/bin/dotnet"]`, so the launch descriptor
supplies only the assembly:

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

For a runtime image without that `ENTRYPOINT`, add
`"command": ["/usr/bin/dotnet"]`.

Publish compatible framework-dependent application bytes and preserve the
required managed/native assets. Package all of these files in app layers under
`/app` and select an approved runtime with
the matching .NET major version. Check actual file paths and native ABI.

## PHP

Read the [complete PHP guide](php.md). The Docker Official PHP images provide
`/usr/local/bin/php`; this descriptor uses PHP's built-in server:

```json
{
  "schemaVersion": 1,
  "process": {
    "command": [
      "/usr/local/bin/php"
    ],
    "args": [
      "-S",
      "0.0.0.0:8000",
      "/app/index.php"
    ],
    "workingDir": "/app"
  }
}
```

Run `composer install` in your build pipeline and package `vendor/`. The PHP
extensions come from the runtime image.

## Static/native binaries

Read the [native workload guide](native.md) for platform-managed golden images
and native executable requirements across languages, with a basic Rust HTTP
application as a worked example.

Package the correct Linux binary at an explicit path such as `/app/bin/server`.
A compatible static root may have no shell, account files or PATH.
Dynamically linked native binaries additionally require a compatible loader
and libraries. Static binaries still need correct platform declarations and run as a non-root
numeric user and group.

## Deploy and verify

All recipes use ordinary Kubernetes resources, the `brewlet` RuntimeClass and
an explicit approved runtime ID (see the
[workload example](applications.md#native-workload-example)). After deploying,
check HTTP endpoints and dependencies, `kubectl exec` and probes, the process
identity, writable volumes and [resource limits](resources.md). A successful
`brewlet push` does not prove the workload runs.

For WebAssembly with explicit Wasmtime or Spin hosts, see the
[WebAssembly guide](webassembly.md).
