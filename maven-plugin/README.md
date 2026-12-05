# Optional Java producer

This independently packaged Maven plugin contains Brewlet's Java project
knowledge. It invokes the language-neutral `brewlet` executable through an argv
array, not a shell. Launch descriptors, runtime image IDs and platforms are
validated independently before the CLI runs; failures report the same reason
codes (for example `InvalidLaunchConfig: ...`). The matching Brewlet CLI must
be installed explicitly. The candidate version is governed by `release.json`;
it is not a claim that these coordinates have been published. Build/install
from matching source until a qualified prerelease is available. Java 17 or
later is required.

The `conformance` goal evaluates the published fixture matrix (launch, ID,
platform, compatibility, mirror, layer and composition cases, including
links, permissions and whiteouts) independently in Java. It does not need the
`brewlet` executable:

```sh
mvn sh.brewlet:brewlet-maven-plugin:0.14.1:conformance \
  -Dbrewlet.fixtures=/path/to/conformance/artifact-v1.json \
  -Dbrewlet.conformanceResult=/path/to/results.json
```

The result file contains normalized process fields and reason codes per case.
Any failing case fails Maven without replacing an existing result. The
integration harness checks every fixture and also publishes the applicable
launch, runtime-ID and platform cases through the `build` goal and the actual CLI.

The `build` and `push` goals mirror `brewlet build` and `brewlet push`.
`build` writes an OCI layout (default `target/brewlet/oci`) and never
contacts a registry; `push` uploads that layout unchanged. Package, build and
publish in the same Maven invocation:

```sh
mvn package sh.brewlet:brewlet-maven-plugin:0.14.1:build \
  sh.brewlet:brewlet-maven-plugin:0.14.1:push \
  -Dbrewlet.image=registry.example.com/apps/example:v2 \
  -Dbrewlet.platforms=linux/amd64,linux/arm64 \
  -Dbrewlet.mainClass=example.Main
```

Omit `push` to build locally only. Use `-Dbrewlet.store=/absolute/path/to/oci`
to select another layout for both goals,
`-Dbrewlet.executable=/absolute/path/to/brewlet` to select the installed CLI,
or `-Dbrewlet.launch=/path/to/launch.json` for an authoritative hand-written
descriptor. The producer never supplies a platform default.

Set `-Dbrewlet.verbose=true` or configure `<verbose>true</verbose>` in the
plugin's POM configuration to log each external command, with its executable
and arguments, before it runs. This is disabled by default and applies to
both `build` and `push`. Environment variables are not logged.

The producer packages the project JAR as `/app/app.jar`, copies resolved
compile/runtime dependencies byte-for-byte into `/app/lib`, and generates
ordinary Java classpath argv. Both libraries and the application are ordinary
app payload, staged in separate app layers to allow independent caching.
`brewlet.module` selects a JPMS module and uses `/app/mods` for libraries.
The generated `command` defaults to an empty list, leaving Java execution to
the runtime image's `ENTRYPOINT`. Application teams must match that runtime's
documented invocation. Configure the POM's `process.command` list explicitly
(for example `java`) when the runtime requires an executable in the application
command; this does not replace the runtime `ENTRYPOINT`.

The optional POM `process.args` list supplies launcher arguments before the
generated classpath/module arguments. Both lists belong under `<process>`,
default to empty and are ignored when `brewlet.launch` is supplied. Each accepts
either repeated `<arg>` elements or a scalar for one token, such as
`<command>java</command>`. Configure an absolute `process.workingDir` (default
`/app`) and ordered `process.env` entries with `<name>` and `<value>` to set
the process working directory and environment defaults. Environment names
must be unique and cannot be `PATH`; Kubernetes environment variables can
override them. These defaults are stored in the application artifact, so do
not use them for secrets. All process settings are ignored when
`brewlet.launch` is supplied. See the [Maven plugin reference](../docs/maven-plugin.md)
for a complete POM example.

No JVM tuning or runtime ID is inferred from the Maven JVM. Duplicate library
filenames, unresolved artifacts and symlink producer inputs are rejected. For
additional files such as CDS archives or agents, use the generic CLI's
`--layer` option and configure `launch.json` explicitly.

The plugin does not build Java, install a runtime, generate workload manifests,
choose pod annotations, access Kubernetes, or apply deployments.
Applications still declare their runtime image ID in reviewed Kubernetes YAML.

## Validation

Build and test with `mvn -B -q -f maven-plugin/pom.xml verify`.
`JavaProducerTest` and `MojoContractTest` cover split app layers, duplicate
filenames, launch configuration, descriptor authority and goal execution with
a recording CLI.
`ConformanceTest` requires every case in `../conformance/artifact-v1.json`
to pass the Java evaluator.

For real CLI integration, install the matching plugin and use `package ...:build`
as above. The executable is selectable with
`-Dbrewlet.executable=/absolute/path/to/cli-wrapper`; on hosts that attach
unremovable filesystem xattrs, package inside the existing Linux integration
environment rather than stripping metadata or weakening the CLI's file policy.
