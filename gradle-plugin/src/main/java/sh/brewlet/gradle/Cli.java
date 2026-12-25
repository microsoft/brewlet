package sh.brewlet.gradle;

import java.io.File;
import java.util.List;
import java.util.stream.Collectors;
import org.gradle.api.GradleException;
import org.gradle.api.logging.Logger;
import org.gradle.process.ExecOperations;
import org.gradle.process.ExecResult;

final class Cli {
    static void run(ExecOperations exec, Logger logger, boolean verbose, File directory, List<String> command) {
        if (verbose) {
            logger.lifecycle("Executing: " + command.stream()
                    .map(argument -> argument.matches("[A-Za-z0-9_@%+=:,./-]+")
                            ? argument : "'" + argument.replace("'", "'\\''") + "'")
                    .collect(Collectors.joining(" ")));
        }
        ExecResult result = exec.exec(spec -> {
            spec.commandLine(command);
            spec.workingDir(directory);
            spec.setIgnoreExitValue(true);
        });
        if (result.getExitValue() != 0) {
            throw new GradleException("Brewlet CLI rejected operation (exit " + result.getExitValue() + ")");
        }
    }

    private Cli() {}
}
