package sh.brewlet.gradle;

import static org.junit.jupiter.api.Assertions.*;

import java.io.IOException;
import java.nio.file.Files;
import java.nio.file.Path;
import java.util.HashMap;
import java.util.List;
import java.util.Map;
import java.util.Set;
import java.util.stream.Stream;
import org.junit.jupiter.api.DynamicTest;
import org.junit.jupiter.api.Test;
import org.junit.jupiter.api.TestFactory;

/** Evaluates the shared fixtures the plugin's own rules cover, and accounts for every other one. */
class ConformanceTest {
    private static final Path FIXTURES = Path.of("..", "conformance", "artifact-v1.json");
    private static final Set<String> EVALUATED = Set.of("launch", "platform");
    /** Kinds the plugin never evaluates, because the CLI applies those rules to the staged files it receives. */
    private static final Map<String, String> DELEGATED_TO_CLI = Map.of(
            "layer", "the CLI validates layer paths and entries when it packs the staged directories",
            "mirror", "the CLI writes the image configuration that mirrors the launch descriptor",
            "composition", "the CLI composes the manifest and its layer roles",
            "id", "runtime image IDs belong to the Pod and node profile, which the plugin never handles");

    private static List<Json> cases() throws IOException {
        // The launch documents include duplicate members, which only a lenient parse of the suite keeps.
        Json suite = Json.parse(Files.readString(FIXTURES), false);
        assertEquals("1", suite.get("schemaVersion").text);
        return suite.get("cases").items;
    }

    @Test void everyFixtureIsEvaluatedOrDelegated() throws IOException {
        Map<String, Integer> counts = new HashMap<>();
        for (Json fixture : cases()) {
            String kind = fixture.get("kind").text;
            assertTrue(EVALUATED.contains(kind) || DELEGATED_TO_CLI.containsKey(kind),
                    fixture.get("name").text + ": unknown kind " + kind);
            counts.merge(kind, 1, Integer::sum);
        }
        // Update these counts together with the shared suite, so that no fixture goes unnoticed.
        assertEquals(Map.of("launch", 21, "platform", 5, "layer", 20, "mirror", 10, "id", 4, "composition", 3),
                counts);
    }

    @TestFactory Stream<DynamicTest> pluginAgreesWithTheSharedFixture() throws IOException {
        return cases().stream().filter(fixture -> EVALUATED.contains(fixture.get("kind").text))
                .map(fixture -> DynamicTest.dynamicTest(fixture.get("name").text, () -> evaluate(fixture)));
    }

    private static void evaluate(Json fixture) throws IOException {
        Json reason = fixture.get("reason");
        if (reason != null) {
            assertEquals(reason.text, assertThrows(ArtifactContract.Violation.class, () -> decode(fixture)).reason);
            return;
        }
        ArtifactContract.Process actual = decode(fixture);
        Json expected = fixture.get("process");
        if (expected != null) {
            assertEquals(process(expected), actual);
        }
    }

    private static ArtifactContract.Process decode(Json fixture) throws IOException {
        if (fixture.get("kind").text.equals("platform")) {
            ArtifactContract.parsePlatform(fixture.get("value").text);
            return null;
        }
        return ArtifactContract.parseLaunch(fixture.get("launch").raw).process();
    }

    private static ArtifactContract.Process process(Json expected) {
        Json env = expected.get("env");
        return new ArtifactContract.Process(strings(expected.get("command")), strings(expected.get("args")),
                expected.get("workingDir").text, env == null ? List.of() : env.items.stream()
                        .map(entry -> new ArtifactContract.Env(entry.get("name").text, entry.get("value").text))
                        .toList());
    }

    /** An omitted list is null, which differs from an explicit empty list. */
    private static List<String> strings(Json values) {
        return values == null ? null : values.items.stream().map(value -> value.text).toList();
    }
}
