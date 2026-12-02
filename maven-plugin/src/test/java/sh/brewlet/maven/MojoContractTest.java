package sh.brewlet.maven;

import static org.junit.jupiter.api.Assertions.*;

import java.io.File;
import java.io.IOException;
import java.lang.reflect.Field;
import java.nio.file.Files;
import java.nio.file.Path;
import java.util.ArrayList;
import java.util.LinkedHashSet;
import java.util.List;
import java.util.function.Consumer;
import java.util.jar.JarOutputStream;
import org.apache.maven.artifact.Artifact;
import org.apache.maven.artifact.DefaultArtifact;
import org.apache.maven.artifact.handler.DefaultArtifactHandler;
import org.apache.maven.model.Build;
import org.apache.maven.plugin.MojoExecutionException;
import org.apache.maven.plugin.logging.SystemStreamLog;
import org.apache.maven.project.DefaultProjectBuildingRequest;
import org.apache.maven.project.MavenProject;
import org.codehaus.plexus.classworlds.ClassWorld;
import org.codehaus.plexus.component.configurator.BasicComponentConfigurator;
import org.codehaus.plexus.component.configurator.expression.ExpressionEvaluator;
import org.codehaus.plexus.configuration.DefaultPlexusConfiguration;
import org.codehaus.plexus.configuration.PlexusConfiguration;
import org.junit.jupiter.api.Test;
import org.junit.jupiter.api.io.TempDir;

class MojoContractTest {
    @TempDir Path temp;

    private static class RecordingLog extends SystemStreamLog {
        final List<String> messages = new ArrayList<>();

        @Override public void info(CharSequence message) {
            messages.add(message.toString());
        }
    }

    private static void set(Object target, String name, Object value) throws Exception {
        Class<?> type = target.getClass();
        while (type != null) {
            try {
                Field field = type.getDeclaredField(name);
                field.setAccessible(true);
                field.set(target, value);
                return;
            } catch (NoSuchFieldException ignored) {
                type = type.getSuperclass();
            }
        }
        throw new NoSuchFieldException(name);
    }

    private Artifact artifact(String name, String scope, Path file) {
        Artifact artifact = new DefaultArtifact("example", name, "1", scope,
                "jar", null, new DefaultArtifactHandler("jar"));
        artifact.setFile(file.toFile());
        return artifact;
    }

    private MavenProject project() throws Exception {
        MavenProject project = new MavenProject();
        project.setFile(temp.resolve("pom.xml").toFile());
        project.setProjectBuildingRequest(new DefaultProjectBuildingRequest());
        Build build = new Build();
        build.setDirectory(temp.resolve("target").toString());
        project.setBuild(build);
        Path dependency = temp.resolve("library.jar");
        Files.writeString(dependency, "dependency");
        project.setArtifacts(new LinkedHashSet<>(List.of(artifact("library", "runtime", dependency))));
        Path jar = temp.resolve("application.jar");
        try (JarOutputStream ignored = new JarOutputStream(Files.newOutputStream(jar))) {}
        project.setArtifact(artifact("application", "compile", jar));
        return project;
    }

    private void initialize(AbstractJavaMojo mojo, MavenProject project) throws Exception {
        mojo.project = project;
        Path cli = temp.resolve("fake brewlet");
        Files.writeString(cli, "#!/bin/sh\nprintf '%s\\n' \"$@\" >> " + quote(temp.resolve("argv")) + "\n");
        assertTrue(cli.toFile().setExecutable(true));
        mojo.executable = cli.toString();
    }

    private static String quote(Path path) {
        return "'" + path.toString().replace("'", "'\\''") + "'";
    }

    private static void addEnvironment(PlexusConfiguration process, String name, String value) {
        var entry = new DefaultPlexusConfiguration("entry");
        if (name != null) {
            entry.addChild("name", name);
        }
        if (value != null) {
            entry.addChild("value", value);
        }
        process.getChild("env").addChild(entry);
    }

    @Test void verboseLogsCommandsForBothGoalsWithoutChangingArguments() throws Exception {
        MavenProject project = project();
        for (AbstractJavaMojo mojo : List.of(new BuildMojo(), new PushMojo())) {
            initialize(mojo, project);
            RecordingLog log = new RecordingLog();
            mojo.setLog(log);
            List<String> arguments = List.of("build", "an argument", "it's literal", "", "$(pwd)");
            List<String> command = new ArrayList<>(List.of(mojo.executable));
            command.addAll(arguments);
            Files.deleteIfExists(temp.resolve("argv"));
            mojo.run(command);
            assertTrue(log.messages.isEmpty(), "commands are not logged by default");
            assertEquals(arguments, Files.readAllLines(temp.resolve("argv")));

            mojo.verbose = true;
            Files.delete(temp.resolve("argv"));
            mojo.run(command);
            assertEquals(List.of("Executing: " + quote(Path.of(mojo.executable))
                    + " build 'an argument' 'it'\\''s literal' '' '$(pwd)'"), log.messages);
            assertEquals(arguments, Files.readAllLines(temp.resolve("argv")));
        }
    }

    @Test void verboseLogsCommandEvenWhenTheExecutableCannotStart() throws Exception {
        PushMojo mojo = new PushMojo();
        mojo.project = project();
        mojo.verbose = true;
        RecordingLog log = new RecordingLog();
        mojo.setLog(log);
        String missing = temp.resolve("missing-cli").toString();
        assertThrows(IOException.class, () -> mojo.run(List.of(missing, "push")));
        assertEquals(List.of("Executing: " + missing + " push"), log.messages);
    }

    @Test void conformanceEvaluatesFixturesInJavaWithoutCliAndPreservesNormalizedResults() throws Exception {
        ConformanceMojo mojo = new ConformanceMojo();
        Path fixtures = temp.resolve("shared fixtures.json");
        Files.writeString(fixtures, "{\"schemaVersion\":1,\"cases\":[{\"name\":\"unsafe-layer\",\"kind\":\"layer\","
                + "\"entries\":[{\"path\":\"etc/passwd\",\"type\":\"file\",\"mode\":420}],"
                + "\"reason\":\"LayerPathViolation\"}]}");
        Path result = temp.resolve("results/conformance.json");
        set(mojo, "fixtures", fixtures.toFile());
        set(mojo, "result", result.toFile());
        mojo.execute();
        String normalized = "[{\"name\":\"unsafe-layer\",\"reason\":\"LayerPathViolation\",\"passed\":true}]";
        assertEquals(normalized, Files.readString(result).strip());
        Files.writeString(fixtures, Files.readString(fixtures).replace("etc/passwd", "app/passwd"));
        assertThrows(MojoExecutionException.class, mojo::execute);
        assertEquals(normalized, Files.readString(result).strip(), "failed validation must not replace prior evidence");
    }

    @Test void conformanceRequiresExplicitExistingFixturesAndResult() {
        ConformanceMojo mojo = new ConformanceMojo();
        assertThrows(MojoExecutionException.class, mojo::execute);
    }

    @Test void buildPackagesRuntimeLibrariesAndApplicationAsSeparateAppLayers() throws Exception {
        BuildMojo mojo = new BuildMojo();
        MavenProject project = project();
        Path provided = Files.writeString(temp.resolve("provided.jar"), "provided");
        project.getArtifacts().add(artifact("provided", "provided", provided));
        initialize(mojo, project);
        set(mojo, "image", "registry.test/app:v2");
        set(mojo, "platforms", List.of("linux/arm64"));
        set(mojo, "mainClass", "example.Main");
        mojo.execute();
        List<String> argv = Files.readAllLines(temp.resolve("argv"));
        var launch = ArtifactContract.parseLaunch(Files.readString(Path.of(argv.get(argv.indexOf("--launch") + 1))));
        assertEquals(List.of(), launch.process().command());
        assertEquals(List.of("--class-path", "/app/app.jar:/app/lib/*", "example.Main"),
                launch.process().args());
        assertEquals("/app", launch.process().workingDir());
        assertEquals(List.of(), launch.process().env());
        assertEquals(List.of("build", "registry.test/app:v2", "--store",
                temp.resolve("target/brewlet/oci").toString()), argv.subList(0, 4));
        assertFalse(argv.contains("push"), "build must not publish");
        assertEquals(2, argv.stream().filter("--layer"::equals).count());
        String libraryLayer = argv.get(argv.indexOf("--layer") + 1);
        assertTrue(libraryLayer.endsWith(":/app/lib"));
        Path libraries = Path.of(libraryLayer.substring(0, libraryLayer.length() - ":/app/lib".length()));
        assertEquals("dependency", Files.readString(libraries.resolve("library.jar")));
        assertFalse(Files.exists(libraries.resolve("provided.jar")));
        String appLayer = argv.get(argv.lastIndexOf("--layer") + 1);
        assertTrue(appLayer.endsWith(":/app"));
        Path application = Path.of(appLayer.substring(0, appLayer.length() - ":/app".length()));
        assertTrue(Files.isRegularFile(application.resolve("app.jar")));
    }

    @Test void buildUsesConfiguredProcessCommandAndArgs() throws Exception {
        BuildMojo mojo = new BuildMojo();
        initialize(mojo, project());
        set(mojo, "image", "registry.test/app:v2");
        set(mojo, "platforms", List.of("linux/arm64"));
        set(mojo, "mainClass", "example.Main");
        var configuration = new DefaultPlexusConfiguration("configuration");
        var process = configuration.getChild("process");
        var command = process.getChild("command");
        command.addChild("arg", "/usr/bin/java");
        command.addChild("arg", "-Dcommand=two words");
        var args = process.getChild("args");
        args.addChild("arg", "-Xmx64m");
        args.addChild("arg", "-Dmessage=two words");
        process.getChild("workingDir").setValue("/app/work");
        var env = process.getChild("env");
        var mode = new DefaultPlexusConfiguration("entry");
        mode.addChild("name", "APP_MODE");
        mode.addChild("value", "production, blue");
        env.addChild(mode);
        var empty = new DefaultPlexusConfiguration("entry");
        empty.addChild("name", "EMPTY");
        empty.addChild("value", null);
        env.addChild(empty);
        try (var world = new ClassWorld("test", getClass().getClassLoader())) {
            new BasicComponentConfigurator().configureComponent(mojo, configuration, world.getRealm("test"));
        }
        mojo.execute();
        List<String> argv = Files.readAllLines(temp.resolve("argv"));
        var launch = ArtifactContract.parseLaunch(Files.readString(Path.of(argv.get(argv.indexOf("--launch") + 1))));
        assertEquals(List.of("/usr/bin/java", "-Dcommand=two words"), launch.process().command());
        assertEquals(List.of("-Xmx64m", "-Dmessage=two words",
                "--class-path", "/app/app.jar:/app/lib/*", "example.Main"), launch.process().args());
        assertEquals("/app/work", launch.process().workingDir());
        assertEquals(List.of(new ArtifactContract.Env("APP_MODE", "production, blue"),
                new ArtifactContract.Env("EMPTY", "")), launch.process().env());
    }

    @Test void buildTreatsScalarProcessValuesAsSingleTokens() throws Exception {
        BuildMojo mojo = new BuildMojo();
        initialize(mojo, project());
        set(mojo, "image", "registry.test/app:v2");
        set(mojo, "platforms", List.of("linux/arm64"));
        set(mojo, "mainClass", "example.Main");
        var configuration = new DefaultPlexusConfiguration("configuration");
        var process = configuration.getChild("process");
        process.getChild("command").setValue("/opt/jdk,21/bin/java");
        process.getChild("args").setValue("-Dname=two words,three");
        try (var world = new ClassWorld("test", getClass().getClassLoader())) {
            new BasicComponentConfigurator().configureComponent(mojo, configuration, world.getRealm("test"));
        }
        mojo.execute();
        List<String> argv = Files.readAllLines(temp.resolve("argv"));
        var launch = ArtifactContract.parseLaunch(Files.readString(Path.of(argv.get(argv.indexOf("--launch") + 1))));
        assertEquals(List.of("/opt/jdk,21/bin/java"), launch.process().command());
        assertEquals(List.of("-Dname=two words,three", "--class-path",
                "/app/app.jar:/app/lib/*", "example.Main"), launch.process().args());
    }

    @Test void buildInterpolatesScalarAndListProcessValues() throws Exception {
        BuildMojo mojo = new BuildMojo();
        initialize(mojo, project());
        set(mojo, "image", "registry.test/app:v2");
        set(mojo, "platforms", List.of("linux/arm64"));
        set(mojo, "mainClass", "example.Main");
        var configuration = new DefaultPlexusConfiguration("configuration");
        var process = configuration.getChild("process");
        process.getChild("command").setValue("${runtime.executable}");
        process.getChild("args").addChild("arg", "${jvm.option}");
        process.getChild("args").addChild("arg", "-Xmx64m");
        process.getChild("workingDir").setValue("${app.dir}");
        addEnvironment(process, "${app.env.name}", "${app.env.value}");
        ExpressionEvaluator evaluator = new ExpressionEvaluator() {
            @Override public Object evaluate(String expression) {
                if ("${runtime.executable}".equals(expression)) {
                    return "/opt/jdk,21/bin/java";
                }
                if ("${jvm.option}".equals(expression)) {
                    return "-Dname=two words,three";
                }
                if ("${app.dir}".equals(expression)) {
                    return "/var/opt/app";
                }
                if ("${app.env.name}".equals(expression)) {
                    return "APP_MODE";
                }
                if ("${app.env.value}".equals(expression)) {
                    return "production, blue";
                }
                return expression;
            }

            @Override public File alignToBaseDirectory(File file) {
                return file;
            }
        };
        try (var world = new ClassWorld("test", getClass().getClassLoader())) {
            new BasicComponentConfigurator().configureComponent(mojo, configuration, evaluator, world.getRealm("test"));
        }
        mojo.execute();
        List<String> argv = Files.readAllLines(temp.resolve("argv"));
        var launch = ArtifactContract.parseLaunch(Files.readString(Path.of(argv.get(argv.indexOf("--launch") + 1))));
        assertEquals(List.of("/opt/jdk,21/bin/java"), launch.process().command());
        assertEquals(List.of("-Dname=two words,three", "-Xmx64m",
                "--class-path", "/app/app.jar:/app/lib/*", "example.Main"), launch.process().args());
        assertEquals("/var/opt/app", launch.process().workingDir());
        assertEquals(List.of(new ArtifactContract.Env("APP_MODE", "production, blue")), launch.process().env());
    }

    @Test void buildPreservesEmptyArgumentElements() throws Exception {
        BuildMojo mojo = new BuildMojo();
        initialize(mojo, project());
        set(mojo, "image", "registry.test/app:v2");
        set(mojo, "platforms", List.of("linux/arm64"));
        set(mojo, "mainClass", "example.Main");
        var configuration = new DefaultPlexusConfiguration("configuration");
        configuration.getChild("process").getChild("args").addChild("arg", null);
        try (var world = new ClassWorld("test", getClass().getClassLoader())) {
            new BasicComponentConfigurator().configureComponent(mojo, configuration, world.getRealm("test"));
        }
        mojo.execute();
        List<String> argv = Files.readAllLines(temp.resolve("argv"));
        var launch = ArtifactContract.parseLaunch(Files.readString(Path.of(argv.get(argv.indexOf("--launch") + 1))));
        assertEquals(List.of("", "--class-path", "/app/app.jar:/app/lib/*", "example.Main"),
                launch.process().args());
    }

    @Test void buildRejectsInvalidGeneratedProcessFieldsBeforeCallingCli() throws Exception {
        record InvalidProcess(String name, Consumer<PlexusConfiguration> configure, String detail) {}
        List<InvalidProcess> invalid = List.of(
                new InvalidProcess("empty command executable",
                        process -> process.getChild("command").addChild("arg", null),
                        "command executable must not be empty"),
                new InvalidProcess("relative working directory",
                        process -> process.getChild("workingDir").setValue("app"),
                        "workingDir must be absolute"),
                new InvalidProcess("empty working directory",
                        process -> process.getChild("workingDir").setValue(null),
                        "workingDir must be absolute"),
                new InvalidProcess("missing environment value",
                        process -> addEnvironment(process, "APP_MODE", null),
                        "environment value is required"),
                new InvalidProcess("missing environment name",
                        process -> addEnvironment(process, null, "production"),
                        "invalid or duplicate env"),
                new InvalidProcess("empty environment entry",
                        process -> addEnvironment(process, null, null),
                        "environment value is required"),
                new InvalidProcess("reserved environment name",
                        process -> addEnvironment(process, "PATH", "/bin"),
                        "invalid or duplicate env"),
                new InvalidProcess("duplicate environment names", process -> {
                    addEnvironment(process, "APP_MODE", "first");
                    addEnvironment(process, "APP_MODE", "second");
                }, "invalid or duplicate env"));
        for (InvalidProcess test : invalid) {
            BuildMojo mojo = new BuildMojo();
            initialize(mojo, project());
            set(mojo, "image", "registry.test/app:v2");
            set(mojo, "platforms", List.of("linux/arm64"));
            set(mojo, "mainClass", "example.Main");
            var configuration = new DefaultPlexusConfiguration("configuration");
            test.configure().accept(configuration.getChild("process"));
            try (var world = new ClassWorld("test", getClass().getClassLoader())) {
                new BasicComponentConfigurator().configureComponent(mojo, configuration, world.getRealm("test"));
            }
            MojoExecutionException error = assertThrows(MojoExecutionException.class, mojo::execute, test.name());
            assertTrue(error.getMessage().contains("InvalidLaunchConfig"), error.getMessage());
            assertTrue(error.getMessage().contains(test.detail()), test.name() + ": " + error.getMessage());
            assertFalse(Files.exists(temp.resolve("argv")), test.name());
        }
    }

    @Test void buildIgnoresGeneratedProcessFieldsWhenLaunchIsSupplied() throws Exception {
        BuildMojo mojo = new BuildMojo();
        initialize(mojo, project());
        set(mojo, "image", "registry.test/app:v2");
        set(mojo, "platforms", List.of("linux/arm64"));
        Path descriptor = temp.resolve("custom.json");
        String content = "{\"schemaVersion\":1,\"process\":{\"command\":[\"java\"]}}";
        Files.writeString(descriptor, content);
        set(mojo, "launch", descriptor.toFile());
        var configuration = new DefaultPlexusConfiguration("configuration");
        var process = configuration.getChild("process");
        process.getChild("workingDir").setValue("relative");
        addEnvironment(process, "PATH", null);
        try (var world = new ClassWorld("test", getClass().getClassLoader())) {
            new BasicComponentConfigurator().configureComponent(mojo, configuration, world.getRealm("test"));
        }
        mojo.execute();
        List<String> argv = Files.readAllLines(temp.resolve("argv"));
        assertEquals(descriptor.toString(), argv.get(argv.indexOf("--launch") + 1));
        assertEquals(content, Files.readString(descriptor));
    }

    @Test void buildValidatesPlatformsBeforeTheCli() throws Exception {
        BuildMojo mojo = new BuildMojo();
        MavenProject project = project();
        project.getProperties().setProperty("maven.compiler.release", "21");
        initialize(mojo, project);
        set(mojo, "image", "app");
        set(mojo, "platforms", List.of("Linux/amd64"));
        set(mojo, "mainClass", "example.Main");
        MojoExecutionException platform = assertThrows(MojoExecutionException.class, mojo::execute);
        assertTrue(platform.getMessage().contains("InvalidPlatform"), platform.getMessage());
        assertFalse(Files.exists(temp.resolve("argv")));
        set(mojo, "platforms", List.of("linux/amd64"));
        mojo.execute();
    }

    @Test void buildRejectsUnresolvedRuntimeDependenciesBeforeCallingCli() throws Exception {
        BuildMojo mojo = new BuildMojo();
        MavenProject project = project();
        project.getArtifacts().add(artifact("unresolved", "compile", temp.resolve("unused.jar")));
        project.getArtifacts().stream().filter(a -> a.getArtifactId().equals("unresolved"))
                .findFirst().orElseThrow().setFile(null);
        initialize(mojo, project);
        set(mojo, "image", "app");
        set(mojo, "platforms", List.of("linux/amd64"));
        set(mojo, "mainClass", "example.Main");
        MojoExecutionException error = assertThrows(MojoExecutionException.class, mojo::execute);
        assertTrue(error.getMessage().contains("Unresolved runtime dependency"), error.getMessage());
        assertFalse(Files.exists(temp.resolve("argv")));
    }

    @Test void pushUploadsTheExistingBuildLayoutOnly() throws Exception {
        PushMojo mojo = new PushMojo();
        initialize(mojo, project());
        set(mojo, "image", "registry.test/app:v2");
        MojoExecutionException missing = assertThrows(MojoExecutionException.class, mojo::execute);
        assertTrue(missing.getMessage().contains("brewlet:build"), missing.getMessage());
        assertFalse(Files.exists(temp.resolve("argv")));
        Path layout = Files.createDirectories(temp.resolve("target/brewlet/oci"));
        Files.writeString(layout.resolve("index.json"), "{}");
        mojo.execute();
        assertEquals(List.of("push", "registry.test/app:v2", "--store", layout.toString(),
                "--source", "registry.test/app:v2"), Files.readAllLines(temp.resolve("argv")));
    }
}
