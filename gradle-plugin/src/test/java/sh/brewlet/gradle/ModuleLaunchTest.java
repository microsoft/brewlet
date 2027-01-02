package sh.brewlet.gradle;

import static org.junit.jupiter.api.Assertions.*;

import java.io.IOException;
import java.nio.charset.StandardCharsets;
import java.nio.file.Files;
import java.nio.file.Path;
import java.util.ArrayList;
import java.util.List;
import java.util.concurrent.TimeUnit;
import org.junit.jupiter.api.Test;

/** Runs real modular applications with the generated descriptor, which a recording CLI cannot check. */
class ModuleLaunchTest extends TestKitProject {
    private void source(String path, String content) throws IOException {
        Path file = project.resolve(path);
        Files.createDirectories(file.getParent());
        Files.writeString(file, content);
    }

    /** Runs the staged application with the JVM of this test, reading /app from the staging directory. */
    private String launch() throws IOException, InterruptedException {
        List<String> argv = argv();
        Path app = Files.createDirectory(project.resolve("image"));
        Files.copy(project.resolve("staged/application/app.jar"), app.resolve("app.jar"));
        if (argv.contains("libraries:/app/mods")) {
            Files.move(project.resolve("staged/libraries"), app.resolve("mods"));
        }
        var process = ArtifactContract.parseLaunch(Files.readString(
                staged(argv.get(argv.indexOf("--launch") + 1)))).process();
        List<String> command = new ArrayList<>(List.of(
                Path.of(System.getProperty("java.home"), "bin", "java").toString()));
        process.args().forEach(argument -> command.add(argument.replace("/app/", app + "/")));
        Process java = new ProcessBuilder(command).redirectErrorStream(true).start();
        assertTrue(java.waitFor(60, TimeUnit.SECONDS), "the application did not exit");
        String output = new String(java.getInputStream().readAllBytes(), StandardCharsets.UTF_8);
        assertEquals(0, java.exitValue(), output);
        return output;
    }

    @Test void generatedDescriptorStartsAModularApplicationWithALibrary() throws Exception {
        source("lib/src/main/java/module-info.java", "module example.lib { exports example.lib; }");
        source("lib/src/main/java/example/lib/Greeting.java",
                "package example.lib; public class Greeting { public static String text() { return \"hello\"; } }");
        source("src/main/java/module-info.java", "module example.app { requires example.lib; }");
        source("src/main/java/example/Main.java", """
                package example;
                public class Main {
                    public static void main(String[] args) {
                        System.out.println(example.lib.Greeting.text() + " from " + Main.class.getModule().getName());
                    }
                }
                """);
        buildScript("brewlet.module = \"example.app\"");
        runner("brewletBuild").build();
        assertEquals("hello from example.app", launch().strip());
    }

    @Test void moduleMainClassAttributeStartsAnApplicationWithoutLibraries() throws Exception {
        source("src/main/java/module-info.java", "module example.app {}");
        source("src/main/java/example/Main.java", """
                package example;
                public class Main {
                    public static void main(String[] args) {
                        System.out.println("alone in " + Main.class.getModule().getName());
                    }
                }
                """);
        // Without brewlet.mainClass or Main-Class, Java needs the ModuleMainClass attribute javac writes here.
        buildScript("""
                configurations.implementation { dependencies.clear() }
                tasks.compileJava { options.javaModuleMainClass = "example.Main" }
                brewlet {
                    module = "example.app"
                    mainClass.unset()
                }
                """);
        runner("brewletBuild").build();
        assertFalse(argv().contains("libraries:/app/mods"));
        assertEquals("alone in example.app", launch().strip());
    }
}
