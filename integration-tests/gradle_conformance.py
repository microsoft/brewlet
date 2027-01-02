"""Package the Java fixture and every shared launch/platform fixture with the Gradle plugin and the real CLI."""

import json
import os
from pathlib import Path
import shutil
import subprocess
import sys

sys.path.insert(0, str(Path(__file__).resolve().parent))
from maven_conformance import Pairs, encode, normalized

GRADLE_PLUGIN = Path(__file__).resolve().parents[1] / "gradle-plugin"

SETTINGS = f"""pluginManagement {{ includeBuild("{GRADLE_PLUGIN}") }}
rootProject.name = "fixture-java-gradle"
"""

# Every case reuses this project, so values come from the environment: one platform is an empty string.
BUILD = """plugins {
    java
    id("sh.brewlet")
}

repositories {
    mavenLocal { content { includeGroup("sh.brewlet.fixture") } }
}

dependencies {
    implementation(platform("sh.brewlet.fixture:fixture-bom:2.0.0"))
    implementation("sh.brewlet.fixture:greeting")
}

tasks.withType<JavaCompile>().configureEach { options.release = 21 }

fun fixture(name: String) = providers.environmentVariable("BREWLET_FIXTURE_" + name)

brewlet {
    executable = fixture("EXECUTABLE")
    image = fixture("IMAGE")
    platforms = fixture("PLATFORMS").map { it.split(",") }
    store = layout.dir(fixture("STORE").map { File(it) })
    launch = layout.file(fixture("LAUNCH").map { File(it) })
    mainClass = "sh.brewlet.fixture.Main"
    process { command.add("java") }
}
"""


class Gradle:
    """The repository's wrapper with its own Gradle home, so that stopping it never stops a developer's daemons."""

    def __init__(self, work, environment=None):
        environment = dict(os.environ if environment is None else environment)
        home = work / "gradle-home"
        home.mkdir()
        # Share only the checksum-pinned distribution, to avoid downloading it again for every check.
        wrapper = Path(environment.get("GRADLE_USER_HOME") or Path.home() / ".gradle") / "wrapper"
        wrapper.mkdir(parents=True, exist_ok=True)
        (home / "wrapper").symlink_to(wrapper.resolve())
        self.environment = dict(environment, GRADLE_USER_HOME=str(home))

    def __enter__(self):
        return self

    def __exit__(self, *failure):
        subprocess.run([str(GRADLE_PLUGIN / "gradlew"), "-p", str(GRADLE_PLUGIN), "--stop"],
                       env=self.environment, check=True, stdout=subprocess.DEVNULL)

    def run(self, project, *tasks, **environment):
        return subprocess.run([str(GRADLE_PLUGIN / "gradlew"), "-p", str(project), "--console=plain", *tasks],
                              env=dict(self.environment, **environment), text=True,
                              stdout=subprocess.PIPE, stderr=subprocess.STDOUT)

    def check(self, project, *tasks, **environment):
        result = self.run(project, *tasks, **environment)
        assert result.returncode == 0, f"gradlew {' '.join(tasks)} failed: {result.stdout}"


def publication_case(gradle, executable, project, work, case):
    name, kind = case["name"], case["kind"]
    platform = case["value"] if kind == "platform" else "linux/amd64"
    source = work / f"gradle-conformance-{name}.json"
    source.write_text(encode(case["launch"]) if kind == "launch"
                      else '{"schemaVersion":1,"process":{"command":["runner"]}}')
    layout = work / f"gradle-conformance-{name}-oci"
    image = f"fixtures/gradle-conformance-{name}:v2"
    result = gradle.run(project, "brewletBuild", BREWLET_FIXTURE_EXECUTABLE=str(executable),
                        BREWLET_FIXTURE_IMAGE=image, BREWLET_FIXTURE_PLATFORMS=platform,
                        BREWLET_FIXTURE_STORE=str(layout), BREWLET_FIXTURE_LAUNCH=str(source))
    reason = case.get("reason")
    if reason:
        assert result.returncode != 0, f"{name}: Gradle accepted invalid input"
        assert reason + ": " in result.stdout, f"{name}: expected {reason}: {result.stdout}"
        return
    assert result.returncode == 0, f"{name}: {result.stdout}"
    inspected = json.loads(subprocess.check_output(
        [str(executable), "inspect", image, "--store", str(layout), "-o", "json"], text=True))["platforms"]
    assert len(inspected) == 1, f"{name}: one platform expected"
    actual = inspected[0]["platform"]
    assert "/".join(actual[key] for key in ("os", "architecture", "variant") if key in actual) == platform, name
    if kind == "launch":
        expected = json.loads(encode(case["process"]))
        assert normalized(inspected[0]["launch"]["process"]) == normalized(expected), name


def run(executable, application, work, fixture_file, image_target):
    """Return the fixture application's image digest and the number of shared cases executed."""
    project = work / "gradle-project"
    shutil.copytree(application / "src", project / "src")
    (project / "settings.gradle.kts").write_text(SETTINGS)
    (project / "build.gradle.kts").write_text(BUILD)
    cases = [dict(case) for case in
             dict(json.loads(Path(fixture_file).read_text(), object_pairs_hook=Pairs))["cases"]]
    cases = [case for case in cases if case["kind"] in ("launch", "platform")]
    assert cases, "No shared producer conformance fixtures executed"
    with Gradle(work) as gradle:
        digests = []
        for attempt in range(2):
            layout = work / f"oci-java-gradle-{attempt}"
            gradle.check(project, "brewletBuild", BREWLET_FIXTURE_EXECUTABLE=str(executable),
                         BREWLET_FIXTURE_IMAGE="fixtures/java-gradle:v2",
                         BREWLET_FIXTURE_PLATFORMS="linux/amd64,linux/arm64", BREWLET_FIXTURE_STORE=str(layout))
            digests.append(image_target(layout))
        assert digests[0] == digests[1], "java-gradle: nondeterministic packaging"
        print(f"Built fixtures/java-gradle:v2 twice with digest {digests[0]}", flush=True)
        for case in cases:
            publication_case(gradle, executable, project, work, case)
            print(f"Passed shared Gradle/CLI case {case['name']}", flush=True)
    print(f"Passed {len(cases)} shared Gradle/CLI launch and platform cases")
    return digests[0], len(cases)
