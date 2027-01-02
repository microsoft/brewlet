package sh.brewlet.gradle;

import javax.inject.Inject;
import org.gradle.api.Action;
import org.gradle.api.file.DirectoryProperty;
import org.gradle.api.file.ProjectLayout;
import org.gradle.api.file.RegularFileProperty;
import org.gradle.api.provider.ListProperty;
import org.gradle.api.provider.MapProperty;
import org.gradle.api.provider.Property;
import org.gradle.api.tasks.Input;
import org.gradle.api.tasks.Nested;

public abstract class BrewletExtension {
    public abstract Property<String> getImage();

    public abstract ListProperty<String> getPlatforms();

    /** Main class for the generated descriptor; defaults to the JAR's {@code Main-Class}. */
    public abstract Property<String> getMainClass();

    /** Root module of a JPMS application; packages libraries on the module path instead of the classpath. */
    public abstract Property<String> getModule();

    /** Authoritative version-1 launch descriptor; overrides {@code mainClass} and {@code process}. */
    public abstract RegularFileProperty getLaunch();

    public abstract Property<String> getExecutable();

    public abstract DirectoryProperty getStore();

    public abstract Property<Boolean> getVerbose();

    @Nested
    public abstract ProcessConfiguration getProcess();

    @Inject
    protected abstract ProjectLayout getLayout();

    @SuppressWarnings("java:S5993") // Gradle instantiates extensions only through public constructors.
    public BrewletExtension() {
        getExecutable().convention("brewlet");
        getStore().convention(getLayout().getBuildDirectory().dir("brewlet/oci"));
        getVerbose().convention(false);
        getProcess().getWorkingDir().convention("/app");
    }

    public void process(Action<? super ProcessConfiguration> action) {
        action.execute(getProcess());
    }

    public interface ProcessConfiguration {
        /** Tokens after the runtime image ENTRYPOINT, not a replacement for it. */
        @Input
        ListProperty<String> getCommand();

        @Input
        ListProperty<String> getArgs();

        @Input
        Property<String> getWorkingDir();

        @Input
        MapProperty<String, String> getEnv();
    }
}
