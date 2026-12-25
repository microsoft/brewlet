package sh.brewlet.gradle;

import java.io.IOException;
import java.nio.charset.StandardCharsets;
import java.nio.file.Files;
import java.nio.file.LinkOption;
import java.nio.file.Path;
import java.nio.file.StandardCopyOption;
import java.nio.file.attribute.FileTime;
import java.nio.file.attribute.PosixFilePermissions;
import java.util.ArrayList;
import java.util.Comparator;
import java.util.HashMap;
import java.util.List;
import java.util.Map;
import java.util.jar.JarFile;
import java.util.stream.Collectors;

final class JavaProducer {
    record Inputs(Path jar, List<Path> libraries, Path launch, String mainClass,
                  List<String> command, List<String> args, String workingDir,
                  List<ArtifactContract.Env> env) {}
    record Prepared(Path launch, Path application, Path libraries) {}

    static Prepared prepare(Inputs inputs, Path output) throws IOException {
        Path application = stageApplication(inputs.jar(), output);
        Path libraries = inputs.libraries().isEmpty() ? null : stageLibraries(inputs.libraries(), output);
        Path launch = inputs.launch() == null ? generateLaunch(inputs, output) : suppliedLaunch(inputs.launch());
        return new Prepared(launch, application, libraries);
    }

    private static Path stageApplication(Path jar, Path output) throws IOException {
        requireFile(jar);
        Path app = Files.createDirectory(output.resolve("application"));
        stage(jar, app.resolve("app.jar"));
        readableByAnyUser(app, "rwxr-xr-x");
        Files.setLastModifiedTime(app, FileTime.fromMillis(0));
        return app;
    }

    private static Path stageLibraries(List<Path> sources, Path output) throws IOException {
        Path libraries = Files.createDirectory(output.resolve("libraries"));
        Map<String, Path> names = new HashMap<>();
        for (Path source : sources.stream()
                .sorted(Comparator.comparing(path -> path.getFileName().toString())).toList()) {
            requireFile(source);
            String name = source.getFileName().toString();
            Path previous = names.putIfAbsent(name, source);
            if (previous != null) {
                throw new IOException("Duplicate library filename " + name + " in /app/lib: "
                        + previous + " and " + source);
            }
            stage(source, libraries.resolve(name));
        }
        readableByAnyUser(libraries, "rwxr-xr-x");
        Files.setLastModifiedTime(libraries, FileTime.fromMillis(0));
        return libraries;
    }

    private static void stage(Path source, Path target) throws IOException {
        Files.copy(source, target, StandardCopyOption.COPY_ATTRIBUTES);
        readableByAnyUser(target, "rw-r--r--");
    }

    // The CLI rejects layer entries that an arbitrary runtime UID cannot read, so staged modes must not
    // depend on the umask or on the modes of the inputs, which stay unchanged.
    private static void readableByAnyUser(Path path, String permissions) throws IOException {
        if (Files.getFileStore(path).supportsFileAttributeView("posix")) {
            Files.setPosixFilePermissions(path, PosixFilePermissions.fromString(permissions));
        }
    }

    private static Path suppliedLaunch(Path launch) throws IOException {
        requireFile(launch);
        ArtifactContract.parseLaunch(Files.readString(launch, StandardCharsets.UTF_8));
        return launch;
    }

    private static Path generateLaunch(Inputs inputs, Path output) throws IOException {
        // A Java classpath wildcard only matches files ending in .jar or .JAR.
        for (Path library : inputs.libraries()) {
            String name = library.getFileName().toString();
            if (!name.endsWith(".jar") && !name.endsWith(".JAR")) {
                throw new IOException("Generated launch classpath requires .jar or .JAR library filenames: "
                        + library + "; set brewlet.launch to supply an explicit classpath");
            }
        }
        List<String> args = new ArrayList<>(inputs.args());
        args.addAll(List.of("--class-path", "/app/app.jar:/app/lib/*", mainClass(inputs)));
        Path launch = output.resolve("launch.json");
        Files.writeString(launch, descriptor(inputs.command(), args, inputs.workingDir(), inputs.env()),
                StandardCharsets.UTF_8);
        ArtifactContract.parseLaunch(Files.readString(launch, StandardCharsets.UTF_8));
        return launch;
    }

    private static String mainClass(Inputs inputs) throws IOException {
        String mainClass = inputs.mainClass();
        if (mainClass == null || mainClass.isBlank()) {
            try (JarFile jar = new JarFile(inputs.jar().toFile())) {
                mainClass = jar.getManifest() == null ? null
                        : jar.getManifest().getMainAttributes().getValue("Main-Class");
            }
        }
        if (mainClass == null || mainClass.isBlank()) {
            throw new IOException("Set brewlet.mainClass or brewlet.launch; the project JAR "
                    + inputs.jar().getFileName() + " has no Main-Class manifest attribute");
        }
        return mainClass;
    }

    static List<String> command(String executable, String image, Path store,
                                List<String> platforms, Prepared prepared) {
        List<String> command = new ArrayList<>(List.of(executable, "build", image, "--store", store.toString()));
        for (String platform : platforms) {
            command.addAll(List.of("--platform", platform));
        }
        command.addAll(List.of("--launch", prepared.launch().toString()));
        // Layer sources are relative to the staging directory, where the CLI runs: the CLI reads anything
        // before the first colon of a --layer value as a platform, so an absolute path must not reach it.
        if (prepared.libraries() != null) {
            command.addAll(List.of("--layer", prepared.libraries().getFileName() + ":/app/lib"));
        }
        command.addAll(List.of("--layer", prepared.application().getFileName() + ":/app"));
        return command;
    }

    /** Version-1 descriptor with keys in sorted order, as the Maven producer writes it. */
    private static String descriptor(List<String> command, List<String> args, String workingDir,
                                     List<ArtifactContract.Env> env) {
        StringBuilder json = new StringBuilder("{\n  \"process\": {\n    \"args\": ").append(array(args))
                .append(",\n    \"command\": ").append(array(command));
        if (!env.isEmpty()) {
            json.append(",\n    \"env\": [").append(env.stream()
                    .map(variable -> "{\"name\": " + string(variable.name()) + ", \"value\": "
                            + string(variable.value()) + "}")
                    .collect(Collectors.joining(", "))).append("]");
        }
        return json.append(",\n    \"workingDir\": ").append(string(workingDir))
                .append("\n  },\n  \"schemaVersion\": 1\n}\n").toString();
    }

    private static String array(List<String> values) {
        return values.stream().map(JavaProducer::string).collect(Collectors.joining(", ", "[", "]"));
    }

    private static String string(String value) {
        StringBuilder out = new StringBuilder("\"");
        for (char c : value.toCharArray()) {
            switch (c) {
                case '"' -> out.append("\\\"");
                case '\\' -> out.append("\\\\");
                default -> {
                    if (c < 0x20) {
                        out.append(String.format("\\u%04x", (int) c));
                    } else {
                        out.append(c);
                    }
                }
            }
        }
        return out.append('"').toString();
    }

    private static void requireFile(Path file) throws IOException {
        if (Files.isSymbolicLink(file)) {
            throw new IOException("Symlinks are not accepted as producer inputs: " + file);
        }
        if (!Files.isRegularFile(file, LinkOption.NOFOLLOW_LINKS)) {
            throw new IOException("Expected a regular file as producer input: " + file);
        }
    }

    private JavaProducer() {}
}
