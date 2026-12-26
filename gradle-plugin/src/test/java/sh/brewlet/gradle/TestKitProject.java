package sh.brewlet.gradle;

import static org.junit.jupiter.api.Assertions.assertNotNull;
import static org.junit.jupiter.api.Assertions.assertTrue;

import java.io.IOException;
import java.nio.file.Files;
import java.nio.file.Path;
import java.util.List;
import org.gradle.testkit.runner.BuildResult;
import org.gradle.testkit.runner.BuildTask;
import org.gradle.testkit.runner.GradleRunner;
import org.gradle.testkit.runner.TaskOutcome;
import org.junit.jupiter.api.BeforeEach;
import org.junit.jupiter.api.io.TempDir;

abstract class TestKitProject {
    static final String IMAGE = "registry.test/app:v2";

    @TempDir Path project;
    Path argv;
    Path cli;

    @BeforeEach void project() throws IOException {
        argv = project.resolve("argv");
        cli = project.resolve("fake brewlet");
        // Like the real CLI, build writes the layout index that push requires. It runs in the staging
        // directory and keeps a copy of it, because the task deletes that directory once the CLI returns.
        Files.writeString(cli, """
                #!/bin/sh
                printf '%%s\\n' "$@" >> '%s'
                if [ "$1" = build ]; then
                  rm -rf '%s' && cp -Rp . '%s'
                  mkdir -p "$4" && echo '{}' > "$4/index.json"
                fi
                """.formatted(argv, project.resolve("staged"), project.resolve("staged")));
        assertTrue(cli.toFile().setExecutable(true));
        Files.writeString(project.resolve("settings.gradle.kts"),
                "rootProject.name = \"app\"\ninclude(\"lib\")\n");
        Files.createDirectories(project.resolve("lib"));
        Files.writeString(project.resolve("lib/build.gradle.kts"), "plugins { `java-library` }\n");
    }

    void buildScript(String body) throws IOException {
        Files.writeString(project.resolve("build.gradle.kts"), """
                plugins {
                    java
                    id("sh.brewlet")
                }
                dependencies { implementation(project(":lib")) }
                brewlet {
                    executable = "%s"
                    image = "%s"
                    platforms = listOf("linux/arm64", "linux/amd64")
                    mainClass = "example.Main"
                }
                %s
                """.formatted(cli.toString().replace("\\", "\\\\"), IMAGE, body));
    }

    GradleRunner runner(String... arguments) {
        return GradleRunner.create().withProjectDir(project.toFile()).withPluginClasspath()
                .withArguments(arguments).forwardOutput();
    }

    /** Where the fake CLI kept a copy of a staged path it received. */
    Path staged(String path) {
        Path received = Path.of(path);
        if (received.isAbsolute() && !received.startsWith(project.resolve("build/brewlet"))) {
            return received;
        }
        return project.resolve("staged").resolve(received.getFileName());
    }

    List<String> argv() throws IOException {
        return Files.readAllLines(argv);
    }

    static TaskOutcome outcome(BuildResult result, String path) {
        BuildTask task = result.task(path);
        assertNotNull(task, path + " did not run");
        return task.getOutcome();
    }
}
