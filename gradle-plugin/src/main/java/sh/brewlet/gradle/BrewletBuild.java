package sh.brewlet.gradle;

import java.io.File;
import java.io.IOException;
import java.nio.file.Files;
import java.nio.file.Path;
import java.util.List;
import java.util.UUID;
import javax.inject.Inject;
import org.gradle.api.DefaultTask;
import org.gradle.api.GradleException;
import org.gradle.api.file.ConfigurableFileCollection;
import org.gradle.api.file.DirectoryProperty;
import org.gradle.api.file.FileSystemOperations;
import org.gradle.api.file.RegularFileProperty;
import org.gradle.api.provider.ListProperty;
import org.gradle.api.provider.Property;
import org.gradle.api.tasks.Input;
import org.gradle.api.tasks.InputFile;
import org.gradle.api.tasks.InputFiles;
import org.gradle.api.tasks.Internal;
import org.gradle.api.tasks.Nested;
import org.gradle.api.tasks.Optional;
import org.gradle.api.tasks.OutputDirectory;
import org.gradle.api.tasks.PathSensitive;
import org.gradle.api.tasks.PathSensitivity;
import org.gradle.api.tasks.TaskAction;
import org.gradle.api.tasks.UntrackedTask;
import org.gradle.process.ExecOperations;

@UntrackedTask(because = "The Brewlet CLI owns the OCI layout, which several images can share")
public abstract class BrewletBuild extends DefaultTask {
    @InputFile
    @PathSensitive(PathSensitivity.NONE)
    public abstract RegularFileProperty getJar();

    @InputFiles
    @PathSensitive(PathSensitivity.NAME_ONLY)
    public abstract ConfigurableFileCollection getLibraries();

    // Image and platforms are required, but checked in the action to report the contract's reason code.
    @Input
    @Optional
    public abstract Property<String> getImage();

    @Input
    public abstract ListProperty<String> getPlatforms();

    @Input
    @Optional
    public abstract Property<String> getMainClass();

    @Input
    @Optional
    public abstract Property<String> getModule();

    @InputFile
    @Optional
    @PathSensitive(PathSensitivity.NONE)
    public abstract RegularFileProperty getLaunch();

    @Input
    public abstract Property<String> getExecutable();

    @Input
    public abstract Property<Boolean> getVerbose();

    @Nested
    public abstract BrewletExtension.ProcessConfiguration getProcess();

    @OutputDirectory
    public abstract DirectoryProperty getStore();

    @Internal
    public abstract DirectoryProperty getWorkDirectory();

    @Inject
    protected abstract ExecOperations getExecOperations();

    @Inject
    protected abstract FileSystemOperations getFileSystemOperations();

    @TaskAction
    void build() {
        List<String> platforms = getPlatforms().getOrElse(List.of());
        String image = getImage().getOrNull();
        if (platforms.isEmpty() || image == null || image.isBlank()) {
            throw new GradleException("InvalidPlatform: brewlet.image and explicit brewlet.platforms are required");
        }
        Path output = getWorkDirectory().get().getAsFile().toPath().resolve("producer-" + UUID.randomUUID());
        try {
            for (String platform : platforms) {
                ArtifactContract.parsePlatform(platform);
            }
            Files.createDirectories(output);
            Path jar = getJar().get().getAsFile().toPath();
            List<Path> libraries = getLibraries().getFiles().stream().map(File::toPath).toList();
            Path launch = getLaunch().isPresent() ? getLaunch().get().getAsFile().toPath() : null;
            List<ArtifactContract.Env> env = getProcess().getEnv().get().entrySet().stream()
                    .map(entry -> new ArtifactContract.Env(entry.getKey(), entry.getValue()))
                    .toList();
            JavaProducer.Prepared prepared = JavaProducer.prepare(new JavaProducer.Inputs(
                    jar, libraries, launch, getMainClass().getOrNull(), getModule().getOrNull(),
                    getProcess().getCommand().get(), getProcess().getArgs().get(),
                    getProcess().getWorkingDir().get(), env), output);
            List<String> command = JavaProducer.command(getExecutable().get(), image,
                    getStore().get().getAsFile().toPath(), platforms, prepared);
            Cli.run(getExecOperations(), getLogger(), getVerbose().get(), output.toFile(), command);
        } catch (IOException | IllegalArgumentException failure) {
            throw new GradleException("Brewlet Java producer failed: " + failure.getMessage(), failure);
        } finally {
            // The CLI copies the staged files into the OCI layout, so they are not needed afterwards.
            getFileSystemOperations().delete(spec -> spec.delete(output));
        }
    }
}
