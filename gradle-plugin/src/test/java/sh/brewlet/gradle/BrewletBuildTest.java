package sh.brewlet.gradle;

import static org.junit.jupiter.api.Assertions.*;

import java.io.IOException;
import java.nio.file.Files;
import java.nio.file.Path;
import java.nio.file.attribute.FileTime;
import java.nio.file.attribute.PosixFilePermissions;
import java.util.List;
import java.util.jar.JarOutputStream;
import org.gradle.testkit.runner.BuildResult;
import org.gradle.testkit.runner.TaskOutcome;
import org.junit.jupiter.api.Test;

class BrewletBuildTest extends TestKitProject {
    private String option(List<String> argv, String name) {
        return argv.get(argv.indexOf(name) + 1);
    }

    private ArtifactContract.Launch launch() throws IOException {
        return ArtifactContract.parseLaunch(Files.readString(staged(option(argv(), "--launch"))));
    }

    private Path layer(String value, String target) {
        assertTrue(value.endsWith(":" + target), value);
        return staged(value.substring(0, value.length() - target.length() - 1));
    }

    private Path jar(String name) throws IOException {
        Path jar = Files.createDirectories(project.resolve("libs")).resolve(name);
        new JarOutputStream(Files.newOutputStream(jar)).close();
        return jar;
    }

    private void assertRejectedBeforeCli(String... messages) throws IOException {
        BuildResult result = runner("brewletBuild").buildAndFail();
        for (String message : messages) {
            assertTrue(result.getOutput().contains(message), message);
        }
        assertFalse(Files.exists(argv), "the CLI must not run");
        assertNoStagingLeft();
    }

    private void assertNoStagingLeft() throws IOException {
        Path brewlet = project.resolve("build/brewlet");
        if (Files.isDirectory(brewlet)) {
            try (var files = Files.list(brewlet)) {
                assertEquals(List.of(), files.map(path -> path.getFileName().toString())
                        .filter(name -> name.startsWith("producer-")).toList());
            }
        }
    }

    @Test void buildPackagesTheJarAndRuntimeLibrariesAsSeparateLayers() throws IOException {
        jar("extra.jar");
        jar("compile-only.jar");
        buildScript("""
                dependencies {
                    implementation(files("libs/extra.jar"))
                    compileOnly(files("libs/compile-only.jar"))
                }
                """);
        BuildResult result = runner("brewletBuild").build();
        assertEquals(TaskOutcome.SUCCESS, outcome(result, ":jar"));
        assertEquals(TaskOutcome.SUCCESS, outcome(result, ":lib:jar"));
        List<String> argv = argv();
        assertEquals(List.of("build", "registry.test/app:v2", "--store",
                project.resolve("build/brewlet/oci").toString(),
                "--platform", "linux/arm64", "--platform", "linux/amd64", "--launch"), argv.subList(0, 9));
        assertFalse(argv.contains("push"), "build must not publish");
        assertEquals(2, argv.stream().filter("--layer"::equals).count());
        assertEquals("libraries:/app/lib", option(argv, "--layer"));
        assertEquals("application:/app", argv.get(argv.lastIndexOf("--layer") + 1));
        Path libraries = layer(option(argv, "--layer"), "/app/lib");
        try (var files = Files.list(libraries)) {
            assertEquals(List.of("extra.jar", "lib.jar"),
                    files.map(path -> path.getFileName().toString()).sorted().toList());
        }
        Path application = layer(argv.get(argv.lastIndexOf("--layer") + 1), "/app");
        assertArrayEquals(Files.readAllBytes(project.resolve("build/libs/app.jar")),
                Files.readAllBytes(application.resolve("app.jar")));
        var process = launch().process();
        assertEquals(List.of(), process.command());
        assertEquals(List.of("--class-path", "/app/app.jar:/app/lib/*", "example.Main"), process.args());
        assertEquals("/app", process.workingDir());
        assertEquals(List.of(), process.env());
        assertNoStagingLeft();
    }

    @Test void stagedFilesAreReadableByAnyUserWhateverTheInputModes() throws IOException {
        Path library = jar("private.jar");
        Files.setPosixFilePermissions(library, PosixFilePermissions.fromString("rw-------"));
        buildScript("dependencies { implementation(files(\"libs/private.jar\")) }");
        runner("brewletBuild").build();
        Path libraries = layer(option(argv(), "--layer"), "/app/lib");
        Path application = layer(argv().get(argv().lastIndexOf("--layer") + 1), "/app");
        assertEquals("rwxr-xr-x", mode(libraries));
        assertEquals("rwxr-xr-x", mode(application));
        assertEquals("rw-r--r--", mode(libraries.resolve("private.jar")));
        assertEquals("rw-r--r--", mode(application.resolve("app.jar")));
        assertEquals("rw-------", mode(library), "inputs must not be modified");
    }

    @Test void stagedJarsKeepTheirModificationTimes() throws IOException {
        // An AppCDS archive is rejected when a JAR's modification time differs from the one it recorded.
        Path library = jar("extra.jar");
        FileTime modified = FileTime.fromMillis(1_000_000_000_000L);
        Files.setLastModifiedTime(library, modified);
        buildScript("dependencies { implementation(files(\"libs/extra.jar\")) }");
        runner("brewletBuild").build();
        Path libraries = layer(option(argv(), "--layer"), "/app/lib");
        Path application = layer(argv().get(argv().lastIndexOf("--layer") + 1), "/app");
        assertEquals(modified, Files.getLastModifiedTime(libraries.resolve("extra.jar")));
        // Java 21 and earlier copy the time with microsecond precision.
        assertEquals(Files.getLastModifiedTime(project.resolve("build/libs/app.jar")).toMillis(),
                Files.getLastModifiedTime(application.resolve("app.jar")).toMillis());
    }

    private static String mode(Path path) throws IOException {
        return PosixFilePermissions.toString(Files.getPosixFilePermissions(path));
    }

    @Test void buildWithoutLibrariesHasOnlyTheApplicationLayer() throws IOException {
        buildScript("configurations.implementation { dependencies.clear() }");
        runner("brewletBuild").build();
        List<String> argv = argv();
        assertEquals(1, argv.stream().filter("--layer"::equals).count());
        layer(option(argv, "--layer"), "/app");
    }

    @Test void mainClassFallsBackToTheJarManifest() throws IOException {
        buildScript("""
                brewlet.mainClass.unset()
                tasks.jar { manifest { attributes("Main-Class" to "example.FromManifest") } }
                """);
        runner("brewletBuild").build();
        assertEquals(List.of("--class-path", "/app/app.jar:/app/lib/*", "example.FromManifest"),
                launch().process().args());
    }

    @Test void processSettingsGoIntoTheGeneratedDescriptor() throws IOException {
        buildScript("""
                brewlet.process {
                    command.add("/usr/bin/java")
                    args.addAll("-Xmx64m", "-Dmessage=two \\"quoted\\" words\\\\")
                    workingDir = "/app/work"
                    env.put("B_MODE", "production, blue")
                    env.put("A_EMPTY", "")
                }
                """);
        runner("brewletBuild").build();
        var process = launch().process();
        assertEquals(List.of("/usr/bin/java"), process.command());
        assertEquals(List.of("-Xmx64m", "-Dmessage=two \"quoted\" words\\",
                "--class-path", "/app/app.jar:/app/lib/*", "example.Main"), process.args());
        assertEquals("/app/work", process.workingDir());
        assertEquals(List.of(new ArtifactContract.Env("B_MODE", "production, blue"),
                new ArtifactContract.Env("A_EMPTY", "")), process.env());
    }

    @Test void suppliedLaunchIsUsedUnchangedAndOverridesProcessSettings() throws IOException {
        String content = "{\"schemaVersion\":1,\"process\":{\"command\":[\"java\"]}}";
        Files.writeString(project.resolve("launch.json"), content);
        buildScript("""
                brewlet {
                    mainClass.unset()
                    launch = layout.projectDirectory.file("launch.json")
                    process {
                        workingDir = "relative"
                        env.put("PATH", "/bin")
                    }
                }
                """);
        runner("brewletBuild").build();
        assertEquals(project.resolve("launch.json").toString(), option(argv(), "--launch"));
        assertEquals(content, Files.readString(project.resolve("launch.json")));
    }

    @Test void invalidSuppliedLaunchIsRejectedBeforeTheCli() throws IOException {
        Files.writeString(project.resolve("launch.json"), "{\"schemaVersion\":2,\"process\":{}}");
        buildScript("brewlet.launch = layout.projectDirectory.file(\"launch.json\")");
        assertRejectedBeforeCli("InvalidLaunchConfig: schemaVersion 1 required");
    }

    @Test void invalidGeneratedProcessIsRejectedBeforeTheCli() throws IOException {
        buildScript("brewlet.process.env.put(\"PATH\", \"/bin\")");
        assertRejectedBeforeCli("InvalidLaunchConfig: invalid or duplicate env \"PATH\"");
    }

    @Test void duplicateLibraryFilenamesAreRejected() throws IOException {
        Path first = jar("lib.jar");
        buildScript("dependencies { implementation(files(\"libs/lib.jar\")) }");
        assertRejectedBeforeCli("Duplicate library filename lib.jar in /app/lib", first.toString(),
                project.resolve("lib/build/libs/lib.jar").toString());
    }

    @Test void nonJarLibrariesAreRejectedForTheGeneratedClasspath() throws IOException {
        Path zip = Files.createDirectories(project.resolve("libs")).resolve("dependency.zip");
        Files.write(zip, new byte[0]);
        buildScript("dependencies { runtimeOnly(files(\"libs/dependency.zip\")) }");
        assertRejectedBeforeCli("Generated launch classpath requires .jar or .JAR library filenames: " + zip,
                "set brewlet.launch to supply an explicit classpath");
    }

    @Test void librariesWithAColonAreRejectedForTheGeneratedClasspath() throws IOException {
        Path library = jar("library:extra.jar");
        buildScript("dependencies { runtimeOnly(files(\"libs/library:extra.jar\")) }");
        assertRejectedBeforeCli("Generated launch classpath cannot contain a library filename with a colon: "
                + library + "; rename the file");
    }

    @Test void symlinkLibrariesAreRejected() throws IOException {
        Path target = jar("real.jar");
        Files.createSymbolicLink(project.resolve("libs/link.jar"), target);
        buildScript("dependencies { implementation(files(\"libs/link.jar\")) }");
        assertRejectedBeforeCli("Symlinks are not accepted as producer inputs: "
                + project.resolve("libs/link.jar"));
    }

    @Test void missingMainClassIsRejected() throws IOException {
        buildScript("brewlet.mainClass.unset()");
        assertRejectedBeforeCli("Set brewlet.mainClass, brewlet.module or brewlet.launch; the project JAR app.jar "
                + "has no Main-Class manifest attribute");
    }

    @Test void moduleUsesTheModulePathAndMainClass() throws IOException {
        jar("gr:eet.jar");
        buildScript("""
                dependencies { implementation(files("libs/gr:eet.jar")) }
                brewlet {
                    module = "example.app"
                    process { args.add("-Xmx64m") }
                }
                """);
        runner("brewletBuild").build();
        List<String> argv = argv();
        assertEquals("libraries:/app/mods", option(argv, "--layer"));
        assertEquals("application:/app", argv.get(argv.lastIndexOf("--layer") + 1));
        try (var files = Files.list(layer(option(argv, "--layer"), "/app/mods"))) {
            assertEquals(List.of("gr:eet.jar", "lib.jar"),
                    files.map(path -> path.getFileName().toString()).sorted().toList());
        }
        assertEquals(List.of("-Xmx64m", "--module-path", "/app/app.jar:/app/mods", "--module",
                "example.app/example.Main"), launch().process().args());
    }

    @Test void moduleMainClassFallsBackToTheJarManifest() throws IOException {
        buildScript("""
                brewlet {
                    module = "example.app"
                    mainClass.unset()
                }
                tasks.jar { manifest { attributes("Main-Class" to "example.FromManifest") } }
                """);
        runner("brewletBuild").build();
        assertEquals(List.of("--module-path", "/app/app.jar:/app/mods", "--module",
                "example.app/example.FromManifest"), launch().process().args());
    }

    @Test void moduleWithoutAMainClassNamesOnlyTheModule() throws IOException {
        // A blank main class counts as absent, in the extension as well as in the manifest.
        buildScript("""
                brewlet {
                    module = "example.app"
                    mainClass = " "
                }
                tasks.jar { manifest { attributes("Main-Class" to " ") } }
                """);
        runner("brewletBuild").build();
        assertEquals(List.of("--module-path", "/app/app.jar:/app/mods", "--module", "example.app"),
                launch().process().args());
    }

    @Test void moduleWithoutLibrariesHasOnlyTheApplicationLayer() throws IOException {
        buildScript("""
                brewlet.module = "example.app"
                configurations.implementation { dependencies.clear() }
                """);
        runner("brewletBuild").build();
        assertEquals(1, argv().stream().filter("--layer"::equals).count());
        layer(option(argv(), "--layer"), "/app");
        assertEquals(List.of("--module-path", "/app/app.jar:/app/mods", "--module", "example.app/example.Main"),
                launch().process().args());
    }

    @Test void suppliedLaunchWithAModuleOnlyMovesTheLibraries() throws IOException {
        Files.createDirectories(project.resolve("libs"));
        Files.write(project.resolve("libs/data.zip"), new byte[0]);
        String content = "{\"schemaVersion\":1,\"process\":{\"command\":[\"java\"]}}";
        Files.writeString(project.resolve("launch.json"), content);
        buildScript("""
                dependencies { runtimeOnly(files("libs/data.zip")) }
                brewlet {
                    module = "example.app"
                    launch = layout.projectDirectory.file("launch.json")
                }
                """);
        runner("brewletBuild").build();
        assertEquals(project.resolve("launch.json").toString(), option(argv(), "--launch"));
        assertEquals(content, Files.readString(project.resolve("launch.json")));
        assertTrue(Files.exists(layer(option(argv(), "--layer"), "/app/mods").resolve("data.zip")));
    }

    @Test void blankModuleCountsAsUnset() throws IOException {
        buildScript("brewlet.module = \" \"");
        runner("brewletBuild").build();
        assertEquals("libraries:/app/lib", option(argv(), "--layer"));
        assertEquals(List.of("--class-path", "/app/app.jar:/app/lib/*", "example.Main"), launch().process().args());
    }

    @Test void onlyLowercaseJarLibrariesAreAcceptedForTheGeneratedModulePath() throws IOException {
        Files.createDirectories(project.resolve("libs"));
        for (String name : List.of("greet.JAR", "extra.zip")) {
            Path library = Files.write(project.resolve("libs").resolve(name), new byte[0]);
            buildScript("""
                    dependencies { runtimeOnly(files("libs/%s")) }
                    brewlet.module = "example.app"
                    """.formatted(name));
            assertRejectedBeforeCli("Generated launch module path requires .jar library filenames: " + library,
                    "rename the file or set brewlet.launch");
        }
    }

    @Test void duplicateModuleLibrariesNameTheModuleDirectory() throws IOException {
        jar("lib.jar");
        buildScript("""
                dependencies { implementation(files("libs/lib.jar")) }
                brewlet.module = "example.app"
                """);
        assertRejectedBeforeCli("Duplicate library filename lib.jar in /app/mods");
    }

    @Test void moduleBuildReusesTheConfigurationCache() throws IOException {
        buildScript("brewlet.module = \"example.app\"");
        runner("brewletBuild", "--configuration-cache").build();
        assertTrue(runner("brewletBuild", "--configuration-cache").build().getOutput()
                .contains("Reusing configuration cache."));
    }

    @Test void imageAndPlatformsAreRequired() throws IOException {
        buildScript("brewlet.platforms.empty()");
        assertRejectedBeforeCli("InvalidPlatform: brewlet.image and explicit brewlet.platforms are required");
        buildScript("brewlet.image.unset()");
        assertRejectedBeforeCli("InvalidPlatform: brewlet.image and explicit brewlet.platforms are required");
    }

    @Test void invalidPlatformsAreRejectedBeforeTheCli() throws IOException {
        buildScript("brewlet.platforms = listOf(\"Linux/amd64\")");
        assertRejectedBeforeCli("InvalidPlatform: invalid component \"Linux\"");
    }

    @Test void relativeExecutableIsResolvedAgainstTheProjectDirectory() throws IOException {
        Files.move(cli, Files.createDirectories(project.resolve("tools")).resolve("brewlet"));
        buildScript("brewlet.executable = \"./tools/brewlet\"");
        runner("brewletBuild", "brewletPush").build();
        assertEquals(1, argv().stream().filter("build"::equals).count());
        assertEquals(1, argv().stream().filter("push"::equals).count());
    }

    @Test void bareExecutableNameIsLookedUpInPath() throws IOException {
        buildScript("""
                brewlet.executable = "sh"
                brewlet.verbose = true
                """);
        // The shell rejects "build" as a script, but the logged command shows the name was not resolved.
        assertTrue(runner("brewletBuild").buildAndFail().getOutput().contains("Executing: sh build "));
    }

    @Test void cliFailureFailsTheTask() throws IOException {
        Files.writeString(cli, "#!/bin/sh\nexit 3\n");
        buildScript("");
        assertTrue(runner("brewletBuild").buildAndFail().getOutput()
                .contains("Brewlet CLI rejected operation (exit 3)"));
        assertNoStagingLeft();
    }

    @Test void verboseLogsTheCommandWithoutChangingArguments() throws IOException {
        buildScript("brewlet.verbose = true");
        String output = runner("brewletBuild").build().getOutput();
        List<String> argv = argv();
        assertTrue(output.contains("Executing: '" + cli + "' build registry.test/app:v2 --store "), output);
        assertTrue(output.contains(" --layer " + argv.get(argv.lastIndexOf("--layer") + 1)), output);
        buildScript("");
        assertFalse(runner("brewletBuild").build().getOutput().contains("Executing:"));
    }

    @Test void configurationCacheIsReused() throws IOException {
        buildScript("");
        runner("brewletBuild", "--configuration-cache").build();
        BuildResult again = runner("brewletBuild", "--configuration-cache").build();
        assertTrue(again.getOutput().contains("Reusing configuration cache."), again.getOutput());
        assertEquals(TaskOutcome.SUCCESS, outcome(again, ":brewletBuild"), "the CLI always runs");
        assertEquals(2, argv().stream().filter("build"::equals).count());
    }
}
