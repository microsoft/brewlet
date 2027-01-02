# Gradle plugin reference

The optional `sh.brewlet` Gradle plugin packages a Java project's application
JAR and resolved runtime libraries as Brewlet application layers. Like the
[Maven plugin](maven-plugin.md), it invokes the language-neutral Brewlet CLI
through an argument list, not a shell; it does not install a runtime, select a
Pod runtime image, generate Kubernetes manifests or deploy workloads. It
handles JAR projects only; package other Java artifacts with the generic CLI.
For a walkthrough and framework-specific alternatives, see
[Java applications](java.md).

## Requirements

- Java 17 or later to run Gradle and the plugin. The plugin is built and tested
  with Gradle 9.9.
- The `java` plugin (or a plugin that applies it, such as `java-library` or
  `application`) for `brewletBuild`.
- A Brewlet CLI matching the plugin version, available on `PATH` or specified
  with `executable`.
- An explicit image reference and platforms for `brewletBuild`.

## Installation

The plugin is not published yet. Use it from a source checkout that matches the
CLI version, as an included build in `settings.gradle.kts`:

```kotlin
pluginManagement {
    includeBuild("/path/to/brewlet/gradle-plugin")
}
```

Then apply it in `build.gradle.kts`:

```kotlin
plugins {
    java
    id("sh.brewlet")
}
```

## End-to-end example

This example builds the CLI from a source checkout, packages a small
application and publishes it to a local registry. It needs Docker in addition
to the [development prerequisites](https://github.com/microsoft/brewlet/blob/main/CONTRIBUTING.md#prerequisites).
Run every block in the same shell, starting at the root of the checkout.

Build the CLI and start a registry that is reachable only from this host:

```sh
make build
BREWLET="$PWD"
docker run --detach --rm --name brewlet-example-registry \
  --publish 127.0.0.1::5000 registry:2
REGISTRY="$(docker port brewlet-example-registry 5000/tcp)"
```

Create the project:

```sh
cd "$(mktemp -d)"
mkdir -p src/main/java/com/example
cat > src/main/java/com/example/Main.java <<'EOF'
package com.example;

public final class Main {
    public static void main(String[] args) {
        System.out.println("Hello from Brewlet");
    }
}
EOF
cat > settings.gradle.kts <<EOF
pluginManagement { includeBuild("$BREWLET/gradle-plugin") }
rootProject.name = "hello"
EOF
cat > build.gradle.kts <<EOF
plugins {
    java
    id("sh.brewlet")
}

brewlet {
    executable = "$BREWLET/bin/brewlet"
    image = "$REGISTRY/apps/hello:v1"
    platforms = listOf("linux/amd64", "linux/arm64")
    mainClass = "com.example.Main"
}
EOF
```

Build and publish it, then inspect the published artifact. The digest that
`brewlet inspect` reports is the one `brewletBuild` printed. An existing
project runs its own `./gradlew` instead of the checkout's wrapper:

```sh
"$BREWLET/gradle-plugin/gradlew" -p . brewletBuild brewletPush
"$BREWLET/bin/brewlet" inspect "$REGISTRY/apps/hello:v1"
```

The CLI uses plain HTTP only because the registry is on a loopback address.
Stop the registry when you are done:

```sh
docker stop brewlet-example-registry
```

## Tasks

| Task | Purpose |
| --- | --- |
| `brewletBuild` | Prepare the Java layers and launch descriptor and run `brewlet build` to write a local OCI layout. Never contacts a registry. Depends on `jar` and on the tasks that produce the runtime classpath. Registered only when the `java` plugin is applied. |
| `brewletPush` | Run `brewlet push` to upload the layout written by `brewletBuild`, byte for byte. Does not depend on or trigger `brewletBuild`; fails if no build exists. |

The tasks mirror the CLI's [`build` and `push`](cli-reference.md#build-and-publish)
commands. Build and publish in one Gradle command:

```sh
./gradlew brewletBuild brewletPush
```

When both are requested, `brewletBuild` runs first regardless of the order on
the command line. Request only `brewletBuild` to build locally. Both tasks use
the OCI layout `build/brewlet/oci` unless `store` names another one, so
`./gradlew clean` removes it. Pass `--store build/brewlet/oci` when you use that
build with the CLI, for example with `brewlet run` or `brewlet inspect`.

Both tasks always run when requested; Gradle never reports them up to date,
because the CLI owns the OCI layout and several images can share it. They
support the configuration cache.

Set `verbose = true` to log every external command before it runs, including
the executable and all arguments. This applies to both tasks and defaults to
`false`. Arguments containing spaces or shell-special characters are quoted for
readability; execution still uses an argument array, not a shell. Environment
variables, including registry credentials, are not logged.

## Configuration

Configure both tasks through the `brewlet` extension:

```kotlin
brewlet {
    image = "registry.example.com/apps/orders:v2"
    platforms = listOf("linux/amd64", "linux/arm64")
    mainClass = "com.example.Main"
}
```

| Property | Optional | Default | Meaning |
| --- | --- | --- | --- |
| `image` | No | None | Image reference. `brewletPush` must use the one `brewletBuild` used. |
| `platforms` | No, for `brewletBuild` | None | Explicit platform list, such as `listOf("linux/amd64", "linux/arm64")`. |
| `executable` | Yes | `brewlet` | CLI executable or path. Relative paths start at the project directory; a bare name is looked up in `PATH`. |
| `verbose` | Yes | `false` | Log external commands before execution. |
| `store` | Yes | `build/brewlet/oci` | OCI layout written by `brewletBuild` and read by `brewletPush`. |
| `launch` | Yes | Generated descriptor | Path to an authoritative version-1 launch descriptor. The plugin validates it but does not rewrite it. |
| `mainClass` | Yes | JAR's `Main-Class`, if present | Main class for the generated descriptor. |
| `module` | Yes | None | Root module of a [modular application](#modular-applications-jpms); moves the libraries from `/app/lib` to `/app/mods`. |
| `process.command` | Yes | Empty list | Downstream command tokens before `args`, appended after the runtime image's `ENTRYPOINT`. |
| `process.args` | Yes | Empty list | Ordered launcher arguments placed before the generated classpath or module arguments. |
| `process.workingDir` | Yes | `/app` | Absolute working directory in the runtime filesystem. |
| `process.env` | Yes | Empty map | Environment defaults, in insertion order. |

The producer never supplies a platform default, and no JVM tuning or runtime ID
is inferred from the Gradle JVM. The plugin never detects a module by itself:
without `module`, a JAR that contains `module-info.class` is launched from the
classpath.

### `brewletBuild`

The task places the output of the `jar` task at `/app/app.jar` and the files of
the resolved `runtimeClasspath` configuration in a separate layer at
`/app/lib` (`/app/mods` when `module` is set), so libraries and the application can be cached independently.
Gradle builds the JAR and any project dependencies first. `compileOnly`
dependencies are not packaged. Inputs must be regular files, not symlinks or
directories; duplicate library filenames fail the build and name both files.
The files are staged in a temporary directory under `build/brewlet`, which the
task deletes once the CLI has copied them into the OCI layout. Staged files are
made readable by any user (`0644`, directories `0755`) whatever the umask or the
input modes, because the runtime may run the application as an arbitrary UID;
the input files are not modified. The JARs keep their modification times, which
AppCDS archives check and which are part of the image digest.

Unless `launch` is supplied, the plugin generates a descriptor with an empty
`command` list and `/app` as the working directory. The runtime image's
`ENTRYPOINT` is always the argv prefix. Application teams must match the
selected runtime's documented invocation: leave `command` empty when its
entrypoint launches Java, or configure `process.command` with `java` or the
appropriate executable path when required. This list does not replace the runtime
`ENTRYPOINT`. The generated arguments suppress the runtime image's `CMD`.

The plugin uses `mainClass` or, if it is not set, the JAR's `Main-Class`
manifest attribute; it does not read the `application` plugin's `mainClass`.
The arguments include `--class-path /app/app.jar:/app/lib/*` followed by the
main class. A main class, a `module` or an explicit launch descriptor is
required. Java's
classpath wildcard only includes files ending in `.jar` or `.JAR`, so the
generated descriptor rejects any other library filename; supply `launch` to
name such files explicitly. It also rejects library filenames that contain a
colon, which Java reads as a classpath separator; rename those files.

For a runtime that expects the application to name `java`, configure the
process settings as follows. Omit `command` when the runtime's entrypoint
already launches Java.

```kotlin
java {
    toolchain { languageVersion = JavaLanguageVersion.of(21) }
}

brewlet {
    image = "registry.example.com/apps/orders:v2"
    platforms = listOf("linux/amd64", "linux/arm64")
    mainClass = "com.example.Main"
    process {
        command.add("java")
        args.add("-Xmx512m")
        workingDir = "/app"
        env.put("APP_MODE", "production")
    }
}
```

Each list element is one token, even when it contains spaces or commas. Use an
empty string for an empty environment value. Names cannot be `PATH`, contain
`=`, or be empty. Values are baked into the application artifact and serve as
defaults that Kubernetes environment variables can override, so do not put
secrets there. The configured working directory must be an absolute path.
Kubernetes `workingDir` overrides it when set on the Pod.

An explicit `launch` overrides generated launch configuration, including
all `process` settings, `mainClass` and the module arguments. `module` still
selects `/app/mods` for the libraries:

```kotlin
brewlet {
    launch = layout.projectDirectory.file("launch.json")
}
```

The Pod must select an approved, compatible runtime ID.

Configured `process.args` precede the main class or module; they are not trailing
arguments passed to `main`. Use a hand-written `launch.json` for a complete
argument vector, including application arguments.

Platforms, the launch descriptor and the generated process fields are
validated before the CLI runs, and failures report the CLI's reason codes, for
example `InvalidPlatform: ...` or `InvalidLaunchConfig: ...`.

The plugin packages only the project JAR and resolved libraries. To ship
additional files such as CDS archives or agents, use the generic CLI's
`--layer` option and configure their paths and arguments in `launch.json`.

#### Modular applications (JPMS)

Set `module` to the name of the application's root module:

```kotlin
brewlet {
    image = "registry.example.com/apps/orders:v2"
    platforms = listOf("linux/amd64", "linux/arm64")
    module = "com.example.orders"
    mainClass = "com.example.orders.Main"
}
```

The libraries go to `/app/mods` instead of `/app/lib`, and the generated
arguments are `process.args` followed by
`--module-path /app/app.jar:/app/mods --module com.example.orders/com.example.orders.Main`.
A blank `module` counts as unset.

- **Main class.** It comes from `mainClass` or the JAR's `Main-Class`, as on
  the classpath. Without either, the argument is only the module name, and Java
  starts it only if the JAR's module descriptor has the `ModuleMainClass`
  attribute. Gradle writes that attribute when you set it on the compile task:

    ```kotlin
    tasks.compileJava { options.javaModuleMainClass = "com.example.orders.Main" }
    ```

- **Library filenames.** Java silently ignores files in a module path directory
  unless their names end in lowercase `.jar`, so the generated descriptor
  rejects any other name, including `.JAR`. Colons are accepted, because the
  module path names the directory and not each file.
- **Automatic modules.** Java derives the module name of a library without
  `module-info.class` from its `Automatic-Module-Name` manifest attribute or
  else from its filename. A filename such as `1-2.jar` gives no valid name, and
  Java fails at startup; rename the file or add the attribute.
- **Duplicate modules.** Two JARs that declare the same module, for example two
  versions of one library under different filenames, make Java fail at startup
  with `Two versions of module`. Exclude one of them from `runtimeClasspath`.

The plugin does not read module descriptors, so it does not report the last two
problems at build time.

### `brewletPush`

```sh
./gradlew brewletPush
```

`brewletPush` uses `image`, `executable`, `verbose` and `store` from the
extension. It runs `brewlet push IMAGE --store STORE --source IMAGE`, which
verifies the layout and copies its bytes unchanged, so the pushed digest equals
the built digest. It never rebuilds, and it fails when the layout has no
`index.json` or holds no build for `image`, rather than uploading another
reference's build under that tag.

#### Registry access

Only `brewletPush` contacts a registry. The plugin has no credential or TLS
options: the task runs `brewlet push` as a child process that inherits Gradle's
environment, so it uses the same Docker configuration, helpers and environment
variables as the [CLI](cli-reference.md#registry-access). `brewletBuild` does
not contact a registry.

| Variable | Meaning |
| --- | --- |
| `BREWLET_REGISTRY_USERNAME` | Username for registry basic or token authentication. |
| `BREWLET_REGISTRY_PASSWORD` | Password or access token. Set it together with the username. |
| `DOCKER_CONFIG` | Optional directory containing Docker's `config.json`; defaults to `~/.docker`. |
| `SSL_CERT_FILE` | PEM file of additional CA certificates trusted for the registry. Use it for a registry with a private or self-signed CA. |

Credentials are not read from Gradle properties or `settings.gradle.kts`.
Supply them from your secret store and keep them out of source control; see
[Registry access and certificate trust](registry-trust.md#producer-access).

Registries on `localhost` or a loopback address are reached over plain HTTP; all
other registries use HTTPS. The plugin cannot pass the CLI's `--insecure` or
`--registry-scheme` flags. To push to a plain-HTTP registry on another host, run
only `brewletBuild` and then `brewlet push --store build/brewlet/oci` with those
flags yourself.

## Continuous integration

Install the CLI that matches the plugin version, check out the matching Brewlet
source for the included build, and provide registry credentials only to the step
that publishes:

```sh
./gradlew --no-daemon --console=plain brewletBuild
```

```sh
export BREWLET_REGISTRY_USERNAME=ci-bot
export BREWLET_REGISTRY_PASSWORD="$REGISTRY_TOKEN"
./gradlew --no-daemon --console=plain brewletPush
```

Both steps must share the project's `build` directory, because `brewletPush`
uploads the layout that `brewletBuild` wrote and never rebuilds it. Running
`brewletPush` again is safe: it uploads the same bytes and the digest does not
change. Equal application and library JARs, including their modification times,
platforms and launch settings give the same digest when built with the same CLI
version. Rebuilding a JAR, for example after `clean`, changes its modification
time and therefore the digest.

## Automation and coding agents

The tasks never prompt, so scripts and coding agents can run them unattended:

- Any failure makes Gradle exit with a nonzero status. Contract violations
  include the CLI's reason code, such as `InvalidPlatform: ...` or
  `InvalidLaunchConfig: ...`, and the message names the setting or file to fix.
- `brewletBuild` only writes under the project's `build` directory (or `store`),
  so it is the safe task for checking a change. `brewletPush` publishes to a
  registry; run it only when publication is intended.
- `brewlet inspect IMAGE --store build/brewlet/oci -o json` reports the digest,
  platforms, launch descriptor and layers as JSON.
- Set `image` and `platforms` explicitly; the plugin never guesses them. It also
  never detects the main class from source, a Java module or a runtime ID.

## Limits

- Only JAR projects are supported. Package Spring Boot and Quarkus applications
  and WAR or EAR archives with the [generic CLI](java.md).
- Android and Kotlin Multiplatform projects are not supported.
- Java modules must be named with `module`; they are never detected.
- There are no credential, TLS or `--insecure` options.
- The plugin does not select a runtime image, generate Kubernetes manifests or
  deploy workloads.

## Local development

Work on the plugin itself from `gradle-plugin/` in a Brewlet checkout:

```sh
./gradlew test validatePlugins
```

An included build picks up source changes the next time the consuming project
runs. To check the plugin with the real CLI, the shared conformance fixtures and
a local registry, build the CLI and run the producer checks from the root of the
checkout. They need Docker and Maven:

```sh
make build
python3 acceptance/producer_check.py fixtures
python3 acceptance/producer_check.py registry
```
