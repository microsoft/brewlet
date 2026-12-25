package sh.brewlet.gradle;

import static org.junit.jupiter.api.Assertions.*;

import java.io.IOException;
import java.nio.file.Files;
import java.nio.file.Path;
import java.util.List;
import org.gradle.testkit.runner.BuildResult;
import org.gradle.testkit.runner.TaskOutcome;
import org.junit.jupiter.api.BeforeEach;
import org.junit.jupiter.api.Test;

class BrewletPushTest extends TestKitProject {
    Path layout;

    @BeforeEach void layout() throws IOException {
        layout = project.resolve("build/brewlet/oci");
        buildScript("");
    }

    private BuildResult run(String... arguments) {
        return runner(arguments).build();
    }

    private List<String> commands() throws IOException {
        return argv().stream().filter(line -> line.equals("build") || line.equals("push")).toList();
    }

    private void existingBuild() throws IOException {
        Files.createDirectories(layout);
        Files.writeString(layout.resolve("index.json"), "{}");
    }

    @Test void pushWithoutABuildFailsWithoutRunningTheCli() {
        BuildResult result = runner("brewletPush").buildAndFail();
        assertTrue(result.getOutput().contains("No Brewlet build in " + layout
                + " (index.json is missing); run brewletBuild first"), result.getOutput());
        assertNull(result.task(":brewletBuild"), "push must not trigger the build");
        assertNull(result.task(":jar"));
        assertFalse(Files.exists(argv));
    }

    @Test void pushUploadsTheExistingLayoutOnly() throws IOException {
        existingBuild();
        BuildResult result = run("brewletPush");
        assertNull(result.task(":brewletBuild"), "push must not trigger the build");
        assertEquals(List.of("push", IMAGE, "--store", layout.toString(), "--source", IMAGE), argv());
        assertEquals("{}", Files.readString(layout.resolve("index.json")).strip(), "push leaves the layout unchanged");
    }

    @Test void buildRunsFirstWhenBothTasksAreRequested() throws IOException {
        BuildResult result = run("brewletPush", "brewletBuild");
        assertEquals(TaskOutcome.SUCCESS, outcome(result, ":brewletBuild"));
        assertEquals(TaskOutcome.SUCCESS, outcome(result, ":brewletPush"));
        assertEquals(List.of("build", "push"), commands());
    }

    @Test void buildAndPushReuseTheConfigurationCache() throws IOException {
        run("brewletPush", "brewletBuild", "--configuration-cache");
        BuildResult again = run("brewletPush", "brewletBuild", "--configuration-cache");
        assertTrue(again.getOutput().contains("Reusing configuration cache."), again.getOutput());
        assertEquals(List.of("build", "push", "build", "push"), commands());
    }

    @Test void pushAloneReusesTheConfigurationCache() throws IOException {
        existingBuild();
        run("brewletPush", "--configuration-cache");
        BuildResult again = run("brewletPush", "--configuration-cache");
        assertTrue(again.getOutput().contains("Reusing configuration cache."), again.getOutput());
        assertEquals(List.of("push", "push"), commands());
    }
}
