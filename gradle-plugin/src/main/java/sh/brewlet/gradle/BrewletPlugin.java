package sh.brewlet.gradle;

import java.nio.file.Path;
import org.gradle.api.Plugin;
import org.gradle.api.Project;
import org.gradle.api.file.Directory;
import org.gradle.api.plugins.JavaPlugin;
import org.gradle.api.provider.Provider;
import org.gradle.jvm.tasks.Jar;

public final class BrewletPlugin implements Plugin<Project> {
    @Override
    public void apply(Project project) {
        BrewletExtension brewlet = project.getExtensions().create("brewlet", BrewletExtension.class);
        project.getPluginManager().withPlugin("java", java -> registerBuild(project, brewlet));
        registerPush(project, brewlet);
    }

    private static void registerBuild(Project project, BrewletExtension brewlet) {
        project.getTasks().register("brewletBuild", BrewletBuild.class, task -> {
            task.setGroup("brewlet");
            task.setDescription("Packages the project JAR and runtime libraries into a local OCI layout.");
            task.getJar().set(project.getTasks().named(JavaPlugin.JAR_TASK_NAME, Jar.class)
                    .flatMap(Jar::getArchiveFile));
            task.getLibraries().from(project.getConfigurations()
                    .named(JavaPlugin.RUNTIME_CLASSPATH_CONFIGURATION_NAME));
            task.getImage().set(brewlet.getImage());
            task.getPlatforms().set(brewlet.getPlatforms());
            task.getMainClass().set(brewlet.getMainClass());
            task.getModule().set(brewlet.getModule());
            task.getLaunch().set(brewlet.getLaunch());
            task.getExecutable().set(executable(project, brewlet));
            task.getVerbose().set(brewlet.getVerbose());
            task.getStore().set(brewlet.getStore());
            task.getProcess().getCommand().set(brewlet.getProcess().getCommand());
            task.getProcess().getArgs().set(brewlet.getProcess().getArgs());
            task.getProcess().getWorkingDir().set(brewlet.getProcess().getWorkingDir());
            task.getProcess().getEnv().set(brewlet.getProcess().getEnv());
            task.getWorkDirectory().set(project.getLayout().getBuildDirectory().dir("brewlet"));
        });
    }

    private static void registerPush(Project project, BrewletExtension brewlet) {
        project.getTasks().register("brewletPush", BrewletPush.class, task -> {
            task.setGroup("brewlet");
            task.setDescription("Uploads the OCI layout written by brewletBuild, unchanged.");
            task.getImage().set(brewlet.getImage());
            task.getExecutable().set(executable(project, brewlet));
            task.getVerbose().set(brewlet.getVerbose());
            task.getStore().set(brewlet.getStore());
            task.getProjectDirectory().set(project.getLayout().getProjectDirectory());
            task.mustRunAfter(project.getTasks().withType(BrewletBuild.class));
        });
    }

    /** Resolves relative paths against the project directory; a bare name is still looked up in PATH. */
    private static Provider<String> executable(Project project, BrewletExtension brewlet) {
        Directory directory = project.getLayout().getProjectDirectory();
        return brewlet.getExecutable().map(value -> Path.of(value).getNameCount() > 1
                ? directory.file(value).getAsFile().getPath() : value);
    }
}
