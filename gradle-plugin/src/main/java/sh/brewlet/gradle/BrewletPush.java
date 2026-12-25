package sh.brewlet.gradle;

import java.nio.file.Files;
import java.nio.file.Path;
import java.util.List;
import javax.inject.Inject;
import org.gradle.api.DefaultTask;
import org.gradle.api.GradleException;
import org.gradle.api.file.DirectoryProperty;
import org.gradle.api.provider.Property;
import org.gradle.api.tasks.Input;
import org.gradle.api.tasks.Internal;
import org.gradle.api.tasks.Optional;
import org.gradle.api.tasks.TaskAction;
import org.gradle.api.tasks.UntrackedTask;
import org.gradle.process.ExecOperations;

@UntrackedTask(because = "Publishing contacts a registry and must run whenever requested")
public abstract class BrewletPush extends DefaultTask {
    @Input
    @Optional
    public abstract Property<String> getImage();

    @Input
    public abstract Property<String> getExecutable();

    @Input
    public abstract Property<Boolean> getVerbose();

    /** Source OCI layout. Internal so that it never makes this task depend on the build. */
    @Internal
    public abstract DirectoryProperty getStore();

    @Internal
    public abstract DirectoryProperty getProjectDirectory();

    @Inject
    protected abstract ExecOperations getExecOperations();

    @TaskAction
    void push() {
        String image = getImage().getOrNull();
        if (image == null || image.isBlank()) {
            throw new GradleException("brewlet.image is required");
        }
        Path layout = getStore().get().getAsFile().toPath();
        if (!Files.isRegularFile(layout.resolve("index.json"))) {
            throw new GradleException("No Brewlet build in " + layout + " (index.json is missing); run brewletBuild first");
        }
        // --source stops the CLI from falling back to another reference's build left in the shared layout.
        Cli.run(getExecOperations(), getLogger(), getVerbose().get(), getProjectDirectory().get().getAsFile(),
                List.of(getExecutable().get(), "push", image, "--store", layout.toString(), "--source", image));
    }
}
