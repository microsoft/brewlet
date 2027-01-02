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
and classpath arguments for `mainClass` or the JAR's `Main-Class`. For a JPMS
application, set `module` to its root module: the libraries go to `/app/mods`
and the arguments use the module path. Configure
`process.command`, `process.args`, `process.workingDir` and `process.env` in
the `brewlet` extension, or set `launch` to an authoritative hand-written
descriptor. The producer never supplies a platform default.

No JVM tuning or runtime ID is inferred from the Gradle JVM. Duplicate library
filenames, symlinks, directories on the runtime classpath and, without `module`,
a missing main class are rejected, as are library filenames not ending in `.jar` or `.JAR`
when the descriptor is generated, because Java's classpath wildcard ignores
them. A generated module path only accepts lowercase `.jar`. The plugin does not
build Java beyond Gradle's own `jar` task, install a runtime, generate workload
manifests, access Kubernetes or apply deployments. See the
[Gradle plugin reference](../docs/gradle-plugin.md) for every option.

## Packaging

The `version` in `build.gradle.kts` must match `release.json`; release
validation rejects any difference. The release candidate contains the plugin,
sources and Javadoc JARs, the POM, the Gradle module metadata and the marker POM
that `plugins { id("sh.brewlet") version "..." }` resolves. To inspect them
locally, publish to a throwaway repository:

```sh
./gradlew publishToMavenLocal -Dmaven.repo.local=/tmp/brewlet-gradle-plugin
```

## Validation

Build and test with `./gradlew test validatePlugins` in this directory.
`BrewletBuildTest` and `BrewletPushTest` run the tasks through Gradle TestKit
with a recording CLI, covering split app layers, automatic task dependencies,
launch generation and validation, rejected inputs, task ordering and the
configuration cache. `BrewletExtensionTest` covers the extension defaults, and
`ModuleLaunchTest` starts modular applications with the generated descriptor.
`ConformanceTest` evaluates the launch and platform cases of the shared
[conformance suite](../conformance/artifact-v1.json); the other cases are rules
the CLI applies. `integration-tests/gradle_conformance.py` and
`integration-tests/registry.py` run the plugin with the real CLI.
`Json` and the launch and platform rules in `ArtifactContract` are copied from
the Maven producer, so both producers report the same reason codes.
