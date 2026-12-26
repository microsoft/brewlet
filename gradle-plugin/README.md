# Optional Gradle producer

This independently packaged Gradle plugin contains Brewlet's Java project
knowledge for Gradle builds. It invokes the language-neutral `brewlet`
executable through an argv array, not a shell. Launch descriptors and
platforms are validated before the CLI runs; failures report the same reason
codes as the CLI (for example `InvalidLaunchConfig: ...`). The matching
Brewlet CLI must be installed explicitly. The plugin is not published yet; use
it from a matching source checkout as an included build. Java 17 or later is
required.

```kotlin
// settings.gradle.kts
pluginManagement {
    includeBuild("/path/to/brewlet/gradle-plugin")
}
```

```kotlin
// build.gradle.kts
plugins {
    java
    id("sh.brewlet")
}

brewlet {
    image = "registry.example.com/apps/example:v2"
    platforms = listOf("linux/amd64", "linux/arm64")
    mainClass = "example.Main"
}
```

The `brewletBuild` and `brewletPush` tasks mirror `brewlet build` and
`brewlet push`. `brewletBuild` writes an OCI layout (default
`build/brewlet/oci`) and never contacts a registry; `brewletPush` uploads that
layout unchanged and never triggers a build. Build and publish in one
invocation; the build always runs first:

```sh
./gradlew brewletBuild brewletPush
```

The producer packages the output of the `jar` task as `/app/app.jar` and copies
the resolved `runtimeClasspath` byte-for-byte into `/app/lib`, in separate app
layers so that libraries and the application are cached independently.
`compileOnly` dependencies are not packaged. The generated descriptor has an
empty `command`, leaving Java execution to the runtime image's `ENTRYPOINT`,
and classpath arguments for `mainClass` or the JAR's `Main-Class`. Configure
`process.command`, `process.args`, `process.workingDir` and `process.env` in
the `brewlet` extension, or set `launch` to an authoritative hand-written
descriptor. The producer never supplies a platform default.

No JVM tuning or runtime ID is inferred from the Gradle JVM. Duplicate library
filenames, symlinks, directories on the runtime classpath and a missing main
class are rejected, as are library filenames not ending in `.jar` or `.JAR`
when the descriptor is generated, because Java's classpath wildcard ignores
them. JPMS modules are not supported. The plugin does not build
Java beyond Gradle's own `jar` task, install a runtime, generate workload
manifests, access Kubernetes or apply deployments. See the
[Gradle plugin reference](../docs/gradle-plugin.md) for every option.

## Validation

Build and test with `./gradlew test validatePlugins` in this directory.
`BrewletBuildTest` and `BrewletPushTest` run the tasks through Gradle TestKit
with a recording CLI, covering split app layers, automatic task dependencies,
launch generation and validation, rejected inputs, task ordering and the
configuration cache. `BrewletExtensionTest` covers the extension defaults.
`Json` and the launch and platform rules in `ArtifactContract` are copied from
the Maven producer, so both producers report the same reason codes.
