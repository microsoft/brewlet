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

The plugin is not published yet. Use it from a matching source checkout as an
included build in `settings.gradle.kts`:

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
| `process.command` | Yes | Empty list | Downstream command tokens before `args`, appended after the runtime image's `ENTRYPOINT`. |
| `process.args` | Yes | Empty list | Ordered launcher arguments placed before the generated classpath arguments. |
| `process.workingDir` | Yes | `/app` | Absolute working directory in the runtime filesystem. |
| `process.env` | Yes | Empty map | Environment defaults, in insertion order. |

The producer never supplies a platform default, and no JVM tuning or runtime ID
is inferred from the Gradle JVM. JPMS modules are not supported; use a
hand-written `launch.json` with the generic CLI for a module application.

### `brewletBuild`

The task places the output of the `jar` task at `/app/app.jar` and the files of
the resolved `runtimeClasspath` configuration in a separate layer at
`/app/lib`, so libraries and the application can be cached independently.
Gradle builds the JAR and any project dependencies first. `compileOnly`
dependencies are not packaged. Inputs must be regular files, not symlinks or
directories; duplicate library filenames fail the build and name both files.
The files are staged in a temporary directory under `build/brewlet`, which the
task deletes once the CLI has copied them into the OCI layout. Staged files are
made readable by any user (`0644`, directories `0755`) whatever the umask or the
input modes, because the runtime may run the application as an arbitrary UID;
the input files are not modified.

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
main class. A main class or an explicit launch descriptor is required. Java's
classpath wildcard only includes files ending in `.jar` or `.JAR`, so the
generated descriptor rejects any other library filename; supply `launch` to
name such files explicitly.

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
all `process` settings and `mainClass`:

```kotlin
brewlet {
    launch = layout.projectDirectory.file("launch.json")
}
```

The Pod must select an approved, compatible runtime ID.

Configured `process.args` precede the main class; they are not trailing
arguments passed to `main`. Use a hand-written `launch.json` for a complete
argument vector, including application arguments.

Platforms, the launch descriptor and the generated process fields are
validated before the CLI runs, and failures report the CLI's reason codes, for
example `InvalidPlatform: ...` or `InvalidLaunchConfig: ...`.

The plugin packages only the project JAR and resolved libraries. To ship
additional files such as CDS archives or agents, use the generic CLI's
`--layer` option and configure their paths and arguments in `launch.json`.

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
environment, so it uses the same Docker configuration and environment variables
as the [CLI](cli-reference.md#registry-access). `brewletBuild` does not contact
a registry.
