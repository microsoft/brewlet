package sh.brewlet.maven;

import java.io.File;
import java.io.IOException;
import java.nio.file.Path;
import java.util.ArrayList;
import java.util.List;
import org.apache.maven.artifact.Artifact;
import org.apache.maven.plugin.MojoExecutionException;
import org.apache.maven.plugins.annotations.LifecyclePhase;
import org.apache.maven.plugins.annotations.Mojo;
import org.apache.maven.plugins.annotations.Parameter;
import org.apache.maven.plugins.annotations.ResolutionScope;

/** Packages the Java layers into a local OCI layout, like {@code brewlet build}. */
@Mojo(name = "build", defaultPhase = LifecyclePhase.PACKAGE,
        requiresDependencyResolution = ResolutionScope.RUNTIME, threadSafe = true)
public final class BuildMojo extends AbstractJavaMojo {
    @Parameter(property = "brewlet.platforms")
    private List<String> platforms;

    @Parameter(property = "brewlet.module")
    private String module;

    @Parameter(property = "brewlet.launch")
    private File launch;

    @Parameter(property = "brewlet.mainClass")
    private String mainClass;

    /** Process configuration for the generated launch descriptor. */
    @Parameter
    private ProcessConfiguration process = new ProcessConfiguration();

    /** Maven configuration matching the launch descriptor's process object. */
    public static final class ProcessConfiguration {
        /** Downstream command tokens after the runtime image ENTRYPOINT; empty by default. */
        private ArgumentList command = new ArgumentList();

        /** Launcher arguments before the generated classpath or module arguments. */
        private ArgumentList args = new ArgumentList();

        /** Absolute working directory for the application process. */
        private TextValue workingDir = new TextValue("/app");

        /** Ordered environment defaults for the application process. */
        private List<EnvironmentEntry> env = new ArrayList<>();
    }

    /** One environment variable in the generated launch descriptor. */
    public static final class EnvironmentEntry {
        private String name;
        private TextValue value;
    }

    /** Accepts a scalar or repeated arg elements without splitting individual tokens. */
    public static final class ArgumentList {
        private final List<String> values = new ArrayList<>();

        public ArgumentList() {}

        public ArgumentList(String value) {
            values.add(value);
        }

        public void setArg(TextValue value) {
            values.add(value.text);
        }
    }

    /** Retains explicitly empty values when Maven binds the configuration. */
    public static final class TextValue {
        private final String text;

        public TextValue() {
            this("");
        }

        public TextValue(String text) {
            this.text = text;
        }
    }

    @Override
    public void execute() throws MojoExecutionException {
        if (platforms == null || platforms.isEmpty() || image == null || image.isBlank()) {
            throw new MojoExecutionException("InvalidPlatform: brewlet.image and explicit brewlet.platforms are required");
        }
        Artifact application = project.getArtifact();
        if (application == null || application.getFile() == null) {
            throw new MojoExecutionException("Package the project before brewlet:build");
        }
        try {
            for (String platform : platforms) {
                ArtifactContract.parsePlatform(platform);
            }
            Path output = output();
            List<Path> dependencies = new ArrayList<>();
            for (Artifact artifact : project.getArtifacts()) {
                if (List.of("compile", "runtime").contains(artifact.getScope())) {
                    if (artifact.getFile() == null) {
                        throw new IOException("Unresolved runtime dependency: " + artifact);
                    }
                    dependencies.add(artifact.getFile().toPath());
                }
            }
            List<ArtifactContract.Env> environment = process.env.stream()
                    .map(entry -> new ArtifactContract.Env(entry.name,
                            entry.value == null ? null : entry.value.text))
                    .toList();
            JavaProducer.Prepared prepared = JavaProducer.prepare(new JavaProducer.Inputs(
                    application.getFile().toPath(), dependencies,
                    launch == null ? null : launch.toPath(), mainClass, module,
                    process.command.values, process.args.values,
                    process.workingDir.text, environment), output);
            run(JavaProducer.command(executable, image, layout(), platforms, prepared));
        } catch (IOException | IllegalArgumentException failure) {
            throw new MojoExecutionException("Brewlet Java producer failed: " + failure.getMessage(), failure);
        }
    }
}
