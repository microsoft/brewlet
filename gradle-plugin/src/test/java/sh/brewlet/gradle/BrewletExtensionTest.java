package sh.brewlet.gradle;

import static org.junit.jupiter.api.Assertions.*;

import java.io.File;
import java.util.List;
import java.util.Map;
import org.gradle.api.Project;
import org.gradle.testfixtures.ProjectBuilder;
import org.junit.jupiter.api.Test;
import org.junit.jupiter.api.io.TempDir;

class BrewletExtensionTest {
    @TempDir File temp;

    private BrewletExtension extension(Project project) {
        project.getPluginManager().apply("sh.brewlet");
        return project.getExtensions().getByType(BrewletExtension.class);
    }

    @Test void defaultsMatchTheMavenPlugin() {
        Project project = ProjectBuilder.builder().withProjectDir(temp).build();
        BrewletExtension brewlet = extension(project);
        assertEquals("brewlet", brewlet.getExecutable().get());
        assertEquals(new File(project.getLayout().getBuildDirectory().get().getAsFile(), "brewlet/oci"),
                brewlet.getStore().get().getAsFile());
        assertFalse(brewlet.getVerbose().get());
        assertEquals(List.of(), brewlet.getProcess().getCommand().get());
        assertEquals(List.of(), brewlet.getProcess().getArgs().get());
        assertEquals("/app", brewlet.getProcess().getWorkingDir().get());
        assertEquals(Map.of(), brewlet.getProcess().getEnv().get());
    }

    @Test void requiredValuesAndOptionalInputsHaveNoInventedDefault() {
        BrewletExtension brewlet = extension(ProjectBuilder.builder().withProjectDir(temp).build());
        assertFalse(brewlet.getImage().isPresent());
        assertEquals(List.of(), brewlet.getPlatforms().getOrElse(List.of()));
        assertFalse(brewlet.getMainClass().isPresent());
        assertFalse(brewlet.getLaunch().isPresent());
        assertFalse(brewlet.getModule().isPresent());
    }

    @Test void storeFollowsARelocatedBuildDirectory() {
        Project project = ProjectBuilder.builder().withProjectDir(temp).build();
        BrewletExtension brewlet = extension(project);
        project.getLayout().getBuildDirectory().set(new File(temp, "out"));
        assertEquals(new File(temp, "out/brewlet/oci"), brewlet.getStore().get().getAsFile());
    }

    @Test void processBlockConfiguresTheNestedValues() {
        BrewletExtension brewlet = extension(ProjectBuilder.builder().withProjectDir(temp).build());
        brewlet.process(process -> {
            process.getCommand().add("java");
            process.getArgs().addAll("-Xmx64m", "-Dmessage=two words");
            process.getWorkingDir().set("/app/work");
            process.getEnv().put("B_MODE", "blue");
            process.getEnv().put("A_MODE", "");
        });
        assertEquals(List.of("java"), brewlet.getProcess().getCommand().get());
        assertEquals(List.of("-Xmx64m", "-Dmessage=two words"), brewlet.getProcess().getArgs().get());
        assertEquals("/app/work", brewlet.getProcess().getWorkingDir().get());
        assertEquals(List.of("B_MODE", "A_MODE"), List.copyOf(brewlet.getProcess().getEnv().get().keySet()),
                "environment keeps insertion order");
    }
}
