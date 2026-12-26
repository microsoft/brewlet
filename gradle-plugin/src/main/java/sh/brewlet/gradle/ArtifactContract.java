package sh.brewlet.gradle;

import java.io.IOException;
import java.util.ArrayList;
import java.util.HashSet;
import java.util.List;
import java.util.Set;
import java.util.regex.Pattern;

/**
 * Java evaluation of the language-neutral launch and platform rules (specification §6).
 * Reason codes and accepted shapes are kept identical to the CLI and the Maven producer.
 */
final class ArtifactContract {
    static final String INVALID_LAUNCH = "InvalidLaunchConfig";

    /** A contract violation carrying its normative reason code. */
    static final class Violation extends IOException {
        final String reason;

        Violation(String reason, String detail) {
            super(reason + ": " + detail);
            this.reason = reason;
        }
    }

    record Env(String name, String value) {}
    record Process(List<String> command, List<String> args, String workingDir, List<Env> env) {}
    record Launch(Process process) {}

    private static final Pattern PLATFORM = Pattern.compile("[a-z0-9][a-z0-9_.-]*");

    static List<String> parsePlatform(String platform) throws Violation {
        String[] parts = platform.split("/", -1);
        if (parts.length < 2 || parts.length > 3) {
            throw new Violation("InvalidPlatform", "expected os/arch[/variant]");
        }
        for (String part : parts) {
            if (!PLATFORM.matcher(part).matches()) {
                throw new Violation("InvalidPlatform", "invalid component " + quote(part));
            }
        }
        return List.of(parts);
    }

    static Launch parseLaunch(String data) throws Violation {
        try {
            return decodeLaunch(Json.parse(data, true));
        } catch (IllegalArgumentException invalid) {
            throw new Violation(INVALID_LAUNCH, invalid.getMessage());
        }
    }

    // Checks run in the CLI's order, so the first violation reported is the same.
    private static Launch decodeLaunch(Json root) {
        if (root.containsNull()) {
            throw new IllegalArgumentException("null launch fields are not allowed");
        }
        exactKeys(root, Set.of("schemaVersion", "process"));
        Json schema = root.get("schemaVersion");
        long version = schema == null ? 0 : goLong(schema, 0);
        Json process = root.get("process");
        if (process == null) {
            throw new IllegalArgumentException("process is required");
        }
        exactKeys(process, Set.of("command", "args", "workingDir", "env"));
        List<String> command = optionalStrings(process.get("command"));
        List<String> args = optionalStrings(process.get("args"));
        String workingDir = decodeWorkingDir(process.get("workingDir"));
        List<Env> env = decodeEnv(process.get("env"));
        if (version != 1) {
            throw new IllegalArgumentException("schemaVersion 1 required");
        }
        validateArgv(command, args);
        validateWorkingDir(workingDir);
        validateEnv(env);
        return new Launch(new Process(command, args, workingDir, env));
    }

    /** An omitted list stays null, which differs from an explicit empty list. */
    private static List<String> optionalStrings(Json value) {
        List<String> values = value == null ? null : goStrings(value);
        return values == null ? null : List.copyOf(values);
    }

    private static String decodeWorkingDir(Json value) {
        if (value == null) {
            return "/app";
        }
        String workingDir = goString(value, "");
        if (workingDir.isEmpty()) {
            throw new IllegalArgumentException("workingDir must be absolute");
        }
        return workingDir;
    }

    private static List<Env> decodeEnv(Json entries) {
        if (entries == null) {
            return List.of();
        }
        if (entries.kind != Json.Kind.ARRAY) {
            throw new IllegalArgumentException("env must be an array");
        }
        List<Env> env = new ArrayList<>();
        for (Json entry : entries.items) {
            exactKeys(entry, Set.of("name", "value"));
            Json value = entry.get("value");
            if (value == null) {
                throw new IllegalArgumentException("environment value is required");
            }
            Json name = entry.get("name");
            env.add(new Env(name == null ? "" : goString(name, ""), goString(value, "")));
        }
        return List.copyOf(env);
    }

    private static void validateArgv(List<String> command, List<String> args) {
        List<String> argv = new ArrayList<>(command == null ? List.of() : command);
        if (!argv.isEmpty() && argv.get(0).isEmpty()) {
            throw new IllegalArgumentException("command executable must not be empty");
        }
        argv.addAll(args == null ? List.of() : args);
        if (argv.stream().anyMatch(arg -> arg.indexOf(0) >= 0)) {
            throw new IllegalArgumentException("NUL in argv");
        }
    }

    private static void validateWorkingDir(String workingDir) {
        if (!workingDir.startsWith("/") || workingDir.indexOf(0) >= 0) {
            throw new IllegalArgumentException("workingDir must be absolute");
        }
    }

    private static void validateEnv(List<Env> env) {
        Set<String> names = new HashSet<>();
        for (Env e : env) {
            if (!validEnvName(e.name()) || e.value().indexOf(0) >= 0 || !names.add(e.name())) {
                throw new IllegalArgumentException("invalid or duplicate env " + quote(e.name()));
            }
        }
    }

    private static boolean validEnvName(String name) {
        return !name.isEmpty() && !name.equals("PATH") && name.indexOf('=') < 0 && name.indexOf(0) < 0;
    }

    private static void exactKeys(Json object, Set<String> keys) {
        if (object.kind != Json.Kind.OBJECT) {
            throw new IllegalArgumentException("expected JSON object");
        }
        for (Json.Member member : object.members) {
            if (!keys.contains(member.key())) {
                throw new IllegalArgumentException("unknown JSON field " + quote(member.key()));
            }
        }
    }

    private static String goString(Json value, String current) {
        return switch (value.kind) {
            case NULL -> current;
            case STRING -> value.text;
            default -> throw new IllegalArgumentException("cannot decode " + value.kind + " into string");
        };
    }

    private static List<String> goStrings(Json value) {
        if (value.kind == Json.Kind.NULL) {
            return null;
        }
        if (value.kind != Json.Kind.ARRAY) {
            throw new IllegalArgumentException("cannot decode " + value.kind + " into array");
        }
        List<String> out = new ArrayList<>();
        value.items.forEach(item -> out.add(goString(item, "")));
        return out;
    }

    private static long goLong(Json value, long current) {
        if (value.kind == Json.Kind.NULL) {
            return current;
        }
        if (value.kind == Json.Kind.NUMBER && value.text.matches("-?\\d+")) {
            try {
                return Long.parseLong(value.text);
            } catch (NumberFormatException overflow) {
                // Reported below as an unrepresentable integer.
            }
        }
        throw new IllegalArgumentException("cannot decode " + value.raw + " into integer");
    }

    static String quote(String value) {
        return "\"" + value.replace("\\", "\\\\").replace("\"", "\\\"") + "\"";
    }

    private ArtifactContract() {}
}
