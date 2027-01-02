"""Execute the actual workflow guards offline; never execute live jobs."""

import json
import os
from pathlib import Path
import re
import subprocess
import tempfile
import unittest

from acceptance.native_contracts import SUITES, validate_output
from acceptance.run_check import CHECKS

ROOT = Path(__file__).resolve().parents[1]


def block(text, marker):
    tail = text.split(marker, 1)[1]
    run = re.search(r"\n( *)run: \|\n", tail)
    indent = len(run.group(1)) + 2
    body = re.match(r"(?:" + " " * indent + r"[^\n]*\n)+", tail[run.end():]).group()
    return "\n".join(line[indent:] for line in body.splitlines()) + "\n"


def triggers(text):
    section = text.split("\non:\n", 1)[1].split("\npermissions:", 1)[0].split("\nconcurrency:", 1)[0]
    return [line for line in section.splitlines() if line.startswith("  ") and not line.startswith("   ")]


class WorkflowTests(unittest.TestCase):
    def test_dependabot_material_update_produces_an_applicable_notice_patch(self):
        action = (ROOT / ".github/actions/site-build/action.yml").read_text()
        step = action.split("Prepare Dependabot notice changes for review", 1)[1]
        self.assertIn("steps.notices.outcome == 'failure' && github.event.pull_request.user.login == 'dependabot[bot]'", step)
        self.assertIn("path: ${{ runner.temp }}/site-notices.patch", step)
        program = block(action, "Prepare Dependabot notice changes for review")
        with tempfile.TemporaryDirectory() as temporary:
            root = Path(temporary)
            for name in ("Makefile", "site/scripts/generate-notice.py", "site/NOTICE.txt"):
                (root / name).parent.mkdir(parents=True, exist_ok=True)
                (root / name).write_bytes((ROOT / name).read_bytes())
            (root / "site/requirements.txt").write_text("mkdocs-material==99.0.0\n")
            inputs = root / "site/notices"
            inputs.mkdir()
            (inputs / "package.json").write_text('{"dependencies": {}}')
            (inputs / "package-lock.json").write_text('{"packages": {"": {"dependencies": {}}}}')
            dist = root / "mkdocs_material-99.0.0.dist-info"
            dist.mkdir()
            (dist / "METADATA").write_text("Name: mkdocs-material\nVersion: 99.0.0\n")
            (dist / "LICENSE").write_text("Updated Material license\n")
            (dist / "RECORD").write_text(f"{dist.name}/LICENSE,,\n")
            env = dict(os.environ, RUNNER_TEMP=temporary, PYTHONPATH=temporary)

            def run(*args, check=True):
                return subprocess.run(args, cwd=root, env=env, check=check, capture_output=True)

            run("git", "init")
            run("git", "add", "site")
            self.assertNotEqual(0, run("make", "site-notices-check", check=False).returncode)
            run("bash", "-eu", "-c", program)
            run("git", "restore", "site")
            run("git", "apply", "site-notices.patch")
            run("make", "site-notices-check")
            notice = (root / "site/NOTICE.txt").read_text()
            self.assertIn("Material for MkDocs 99.0.0", notice)
            self.assertIn("Updated Material license", notice)

    def test_routine_and_qualification_share_fail_closed_native_contract_runner(self):
        checks = (ROOT / ".github/workflows/checks.yml").read_text()
        website = (ROOT / ".github/workflows/site-pages.yml").read_text()
        website_build = (ROOT / ".github/actions/site-build/action.yml").read_text()
        callers = [(ROOT / ".github/workflows" / name).read_text() for name in ("pr.yml", "release-gate-tests.yml")]
        self.assertIn("python3 acceptance/run_check.py native-contracts", checks)
        self.assertEqual(["python3", "acceptance/native_contracts.py"], CHECKS["native-contracts"]["command"])
        for name in CHECKS:
            self.assertEqual(1, (checks + website_build).count("python3 acceptance/run_check.py " + name), name)
        for text in [checks] + callers:
            self.assertNotIn("run_check.py all", text)
            self.assertNotIn("make acceptance", text)
            self.assertNotIn("continue-on-error", text)
            self.assertNotIn("pull_request_target", text)
            self.assertNotIn("paths:", text)
        for text in callers:
            self.assertNotIn("run_check.py", text)
            self.assertIn("uses: ./.github/workflows/checks.yml", text)
            self.assertIn("uses: ./.github/workflows/e2e.yml", text)
            self.assertIn("uses: ./.github/workflows/codeql.yml", text)
        self.assertNotIn("uses: ./.github/workflows/site-pages.yml", callers[1])
        self.assertEqual(["  workflow_call:"], triggers(checks))
        self.assertIn("  workflow_call:", website)
        self.assertNotIn("  pull_request:", website)
        self.assertNotIn("  push:", website)
        pr = (ROOT / ".github/workflows/pr.yml").read_text()
        self.assertIn("uses: ./.github/workflows/site-pr-pages.yml", pr)
        self.assertEqual({"artifact", "shim", "node", "provisioner", "worker"}, set(SUITES))
        validate_output("--- PASS: required test\nPASS\n")
        for output in ("--- SKIP: required test\n--- PASS: unrelated\nPASS\n", "", "PASS\n"):
            with self.assertRaises(ValueError):
                validate_output(output)

    def test_pr_workflow_runs_only_for_pull_requests_and_requires_exactly_the_impacted_checks(self):
        text = (ROOT / ".github/workflows/pr.yml").read_text()
        self.assertEqual(["  pull_request:"], triggers(text))
        self.assertIn("cancel-in-progress: true", text)
        guard = block(text, "Validate immutable pull request source")
        for event, source, success in (("pull_request", "a" * 40, True), ("push", "a" * 40, False),
                                       ("workflow_dispatch", "a" * 40, False), ("pull_request", "main", False),
                                       ("pull_request", "", False)):
            with tempfile.TemporaryDirectory() as temporary:
                environment = {"EVENT": event, "SOURCE": source, "REPOSITORY": "microsoft/brewlet",
                    "GITHUB_OUTPUT": str(Path(temporary) / "output")}
                result = subprocess.run(["bash", "-eu", "-c", guard], env=environment, capture_output=True)
                self.assertEqual(success, result.returncode == 0, (event, source))
        listing = text.split("List exact pull request changes", 1)[1].split("      - name:", 1)[0]
        self.assertIn('test "$head" = "$SOURCE"', listing)
        self.assertIn("previous_filename", listing)
        aggregate = text.split("\n  validation:", 1)[1]
        self.assertIn("name: PR validation", aggregate)
        self.assertIn("if: always()", aggregate)
        self.assertIn("needs: [context, checks, e2e, codeql, website]", aggregate)
        program = block(aggregate, "Require every impacted check")
        base = {"CONTEXT": "success", "CHECKS_REQUIRED": "true", "CHECKS": "success",
                "E2E_REQUIRED": "true", "E2E": "success", "CODEQL_LANGUAGES": '["go"]', "CODEQL": "success",
                "WEBSITE_REQUIRED": "false", "WEBSITE": "skipped"}
        run = lambda environment: subprocess.run(["bash", "-eu", "-c", program], env=environment,
                                                 capture_output=True).returncode == 0
        self.assertTrue(run(base))
        self.assertTrue(run(dict(base, CODEQL_LANGUAGES="[]", CODEQL="skipped")))
        for required, result_key, flag in (("CHECKS_REQUIRED", "CHECKS", None), ("E2E_REQUIRED", "E2E", None),
                                           ("WEBSITE_REQUIRED", "WEBSITE", None), (None, "CODEQL", '["go"]')):
            for value in ("success", "failure", "skipped", "cancelled", ""):
                for selected in ("true", "false", ""):
                    environment = dict(base)
                    if required:
                        environment[required] = selected
                        expected = {"true": "success", "false": "skipped"}.get(selected)
                    else:
                        environment["CODEQL_LANGUAGES"] = {"true": flag, "false": "[]", "": ""}[selected]
                        expected = {"true": "success", "false": "skipped"}.get(selected)
                    environment[result_key] = value
                    self.assertEqual(expected == value, run(environment), (result_key, selected, value))
        for value in ("failure", "skipped", "cancelled", ""):
            self.assertFalse(run(dict(base, CONTEXT=value)), value)

    def classify(self, files, listed="true"):
        text = (ROOT / ".github/workflows/pr.yml").read_text()
        program = block(text, "Classify impacted checks")
        with tempfile.TemporaryDirectory() as temporary:
            listing = Path(temporary) / "files"
            listing.write_text("".join(name + "\n" for name in files))
            output = Path(temporary) / "output"
            environment = {"LISTED": listed, "FILES": str(listing), "GITHUB_OUTPUT": str(output),
                "GITHUB_STEP_SUMMARY": str(Path(temporary) / "summary"), "PATH": os.environ["PATH"]}
            subprocess.run(["bash", "-eu", "-c", program], env=environment, check=True, capture_output=True)
            outputs = dict(line.split("=", 1) for line in output.read_text().splitlines())
        outputs["codeql"] = json.loads(outputs["codeql"])
        return outputs

    def test_pr_classifier_selects_impacted_checks_and_fails_closed_to_everything(self):
        flags = ("go", "maven", "gradle", "python", "legal", "producer", "overlay", "e2e", "website")
        every = ["actions", "csharp", "go", "java-kotlin", "javascript-typescript", "python"]
        def expect(files, selected, languages=(), listed="true"):
            outputs = self.classify(files, listed)
            for flag in flags:
                self.assertEqual("true" if flag in selected else "false", outputs[flag], (files, flag))
            checks = any(flag in selected for flag in ("go", "maven", "gradle", "python", "legal", "producer", "overlay"))
            self.assertEqual("true" if checks else "false", outputs["checks"], files)
            self.assertEqual(sorted(languages), outputs["codeql"], files)
            self.assertNotIn("e2e_languages", outputs)
        runtime = {"go", "maven", "legal", "producer", "overlay", "e2e"}
        expect(["README.md", "kubernetes/README.md"], set())
        expect(["docs/index.md", "site/index.html"], {"website"})
        expect(["docs/README.md"], {"go", "python", "website"})
        expect(["specs/SPECIFICATION.md"], {"python", "website"})
        expect(["release-notes/v2.md"], {"python"})
        expect(["release.json"], {"python", "legal", "maven"})
        expect(["NOTICE.txt"], {"legal", "maven", "python", "website"})
        expect([".github/dependabot.yml"], {"python"})
        expect([".github/workflows/site-pages.yml"], {"go", "python", "website"}, ["actions"])
        expect([".github/workflows/site-pr-pages.yml"], {"go", "python", "website"}, ["actions"])
        expect([".github/actions/site-build/action.yml"], {"go", "python", "website"}, ["actions"])
        expect([".github/workflows/release.yml"], {"go", "python"}, ["actions"])
        expect(["pkg/runtime/x.go"], runtime, ["go"])
        expect(["go.sum", "docs/index.md"], runtime | {"website"}, ["go"])
        expect(["conformance/artifact-v1.json"], runtime | {"gradle"})
        expect(["maven-plugin/src/main/java/A.java"], {"maven", "legal", "producer"}, ["java-kotlin"])
        expect(["gradle-plugin/src/main/java/A.java"], {"gradle", "producer", "legal", "maven"}, ["java-kotlin"])
        expect(["gradle-plugin/build.gradle.kts"], {"gradle", "producer", "legal", "maven"}, ["java-kotlin"])
        expect(["gradle-plugin/gradle/wrapper/gradle-wrapper.properties"], {"gradle", "producer", "legal", "maven"})
        expect(["docs/gradle-plugin.md"], {"website"})
        expect(["integration-tests/fixtures/python/app/main.py"], {"producer", "e2e"}, ["python"])
        expect(["integration-tests/fixtures/check.py"], {"producer", "e2e"}, ["python"])
        expect(["integration-tests/fixtures/runtimes/python.Dockerfile"], {"producer", "e2e"})
        # Java feeds the Maven and Gradle producer checks; the other examples run only in the weekly language-e2e.yml.
        expect(["integration-tests/fixtures/java/app/pom.xml"], {"producer"}, ["java-kotlin"])
        expect(["integration-tests/fixtures/dotnet/App/Program.cs"], set(), ["csharp"])
        expect(["integration-tests/fixtures/node/src/main.mjs"], set(), ["javascript-typescript"])
        expect(["integration-tests/fixtures/php/src/main.php"], set())
        expect(["integration-tests/live-v2/harness.py"], {"python", "e2e"}, ["python"])
        expect(["scripts/release.py"], {"go", "python", "legal", "maven"}, ["python"])
        everything = set(flags)
        for files in ([".github/workflows/pr.yml"], [".github/workflows/checks.yml"],
                      [".github/workflows/e2e.yml"], [".github/workflows/codeql.yml"], ["Makefile"],
                      ["acceptance/check.py"], ["docs/../go.mod.md"], ["/etc/passwd"], ["unknown/file"], []):
            expect(files, everything, every)
        for listed in ("false", ""):
            expect(["docs/index.md"], everything, every, listed=listed)
        expect(["unknown/file", "integration-tests/fixtures/java/app/pom.xml"], everything, every)

    def test_pull_requests_run_native_checks_on_amd64_only_and_release_gate_tests_keeps_both(self):
        pr = (ROOT / ".github/workflows/pr.yml").read_text()
        full = (ROOT / ".github/workflows/release-gate-tests.yml").read_text()
        checks = (ROOT / ".github/workflows/checks.yml").read_text()
        self.assertIn("architectures: '[\"amd64\"]'", pr.split("\n  checks:", 1)[1].split("\n  e2e:", 1)[0])
        self.assertIn("architectures: '[\"amd64\",\"arm64\"]'", full.split("\n  checks:", 1)[1])
        self.assertIn("default: '[\"amd64\",\"arm64\"]'", checks)
        for job in ("producer-integration", "linux-overlay-contract"):
            section = checks.split("\n  " + job + ":", 1)[1]
            self.assertIn("architecture: ${{ fromJSON(inputs.architectures) }}", section)
            self.assertIn("matrix.architecture == 'arm64' && 'ubuntu-24.04-arm' || 'ubuntu-24.04'", section)
        e2e = full.split("\n  e2e:", 1)[1].split("\n  codeql:", 1)[0]
        self.assertIn("architecture: [amd64, arm64]", e2e)
        self.assertIn("architecture: ${{ matrix.architecture }}", e2e)
        self.assertNotIn("languages:", e2e)
        self.assertIn("scenario: pr", e2e)
        self.assertIn("architecture: amd64", pr.split("\n  e2e:", 1)[1].split("\n  codeql:", 1)[0])

    def test_legal_checks_always_package_the_maven_plugin_they_inspect(self):
        checks = (ROOT / ".github/workflows/checks.yml").read_text()
        contracts = checks.split("\n  contracts:", 1)[1].split("\n  producer-integration:", 1)[0]
        maven = contracts.split("Execute Maven contracts", 1)[1].split("      - name:", 1)[0]
        self.assertIn("if: inputs.maven || inputs.legal", maven)
        self.assertLess(contracts.index("run_check.py maven"), contracts.index("make legal-check"))

    def test_gradle_wrapper_is_validated_before_the_gradle_check_runs_it(self):
        checks = (ROOT / ".github/workflows/checks.yml").read_text()
        contracts = checks.split("\n  contracts:", 1)[1].split("\n  producer-integration:", 1)[0]
        validation = contracts.split("Validate the Gradle wrapper", 1)[1].split("      - name:", 1)[0]
        # make legal-check also runs gradlew, to package the JAR it inspects.
        self.assertIn("if: inputs.gradle || inputs.legal", validation)
        self.assertLess(contracts.index("Validate the Gradle wrapper"), contracts.index("make legal-check"))
        self.assertRegex(validation, r"uses: gradle/actions/wrapper-validation@[0-9a-f]{40}\n")
        self.assertLess(contracts.index("Validate the Gradle wrapper"), contracts.index("run_check.py gradle"))

    def test_gradle_wrapper_is_validated_before_the_producer_checks_run_it(self):
        checks = (ROOT / ".github/workflows/checks.yml").read_text()
        producer = checks.split("\n  producer-integration:", 1)[1].split("\n  linux-overlay-contract:", 1)[0]
        validation = producer.split("Validate the Gradle wrapper", 1)[1].split("      - name:", 1)[0]
        self.assertNotIn("if:", validation)
        self.assertRegex(validation, r"uses: gradle/actions/wrapper-validation@[0-9a-f]{40}\n")
        for check in ("fixtures", "registry"):
            self.assertLess(producer.index("Validate the Gradle wrapper"), producer.index("run_check.py " + check))

    def test_release_build_validates_the_gradle_wrapper_before_running_it(self):
        build = (ROOT / ".github/workflows/release-build.yml").read_text().split("\n  native-cli:", 1)[0]
        self.assertRegex(build, r"uses: gradle/actions/wrapper-validation@[0-9a-f]{40}\n")
        self.assertLess(build.index("wrapper-validation@"), build.index("make test legal-check"))

    def test_go_jobs_restore_per_job_caches_that_release_gate_tests_refreshes(self):
        text = (ROOT / ".github/workflows/checks.yml").read_text()
        contracts = text.split("\n  contracts:", 1)[1].split("\n  producer-integration:", 1)[0]
        producer = text.split("\n  producer-integration:", 1)[1].split("\n  linux-overlay-contract:", 1)[0]
        for name, job in (("contracts", contracts), ("producer", producer)):
            self.assertIn("cache: false", job)
            self.assertIn(f"key: go-{name}-${{{{ runner.os }}}}-${{{{ runner.arch }}}}-"
                          "${{ hashFiles('go.sum') }}-${{ github.sha }}", job)
            self.assertIn("actions/cache/restore@", job)
            save = job.split(f"      - name: Save {name} Go caches", 1)[1]
            self.assertIn("github.event_name != 'pull_request' || steps.go-cache.outputs.cache-matched-key == ''", save)
            self.assertIn("key: ${{ steps.go-cache.outputs.cache-primary-key }}", save)
            self.assertLess(job.index("Restore " + name), job.index("Save " + name))

    def test_release_gate_tests_is_weekly_manual_or_release_called_and_requires_everything(self):
        text = (ROOT / ".github/workflows/release-gate-tests.yml").read_text()
        self.assertEqual(["  schedule:", "  workflow_dispatch:", "  workflow_call:"], triggers(text))
        self.assertRegex(text, r'cron: "\d+ \d+ \* \* [0-6]"')
        dispatch = text.split("  workflow_dispatch:", 1)[1].split("  workflow_call:", 1)[0]
        self.assertEqual("\n", dispatch)
        checks = text.split("\n  checks:", 1)[1].split("\n\n", 1)[0]
        for scope in ("go", "maven", "gradle", "python", "legal", "producer", "overlay"):
            self.assertNotIn("      " + scope + ":", checks)
        codeql = text.split("\n  codeql:", 1)[1].split("\n\n", 1)[0]
        self.assertIn("security-events: write", codeql)
        self.assertNotIn("languages:", codeql)
        aggregate = text.split("\n  validation:", 1)[1]
        self.assertIn("needs: [context, checks, e2e, codeql]", aggregate)
        self.assertIn("if: always()", aggregate)
        program = block(aggregate, "Require every prerequisite")
        dependencies = ("CONTEXT", "CHECKS", "E2E", "CODEQL")
        for dependency in dependencies:
            for value in ("success", "failure", "skipped", "cancelled", ""):
                environment = dict.fromkeys(dependencies, "success")
                environment[dependency] = value
                result = subprocess.run(["bash", "-eu", "-c", program], env=environment, capture_output=True)
                self.assertEqual(value == "success", result.returncode == 0, (dependency, value))

    def test_release_gate_tests_source_guard_is_executed_before_tests(self):
        text = (ROOT / ".github/workflows/release-gate-tests.yml").read_text()
        program = block(text, "Validate immutable source")
        for event, ref, expected, success in (
                ("schedule", "refs/heads/main", "", True),
                ("schedule", "refs/heads/candidate", "", False),
                ("schedule", "refs/heads/main", "a" * 40, False),
                ("workflow_dispatch", "refs/heads/candidate", "", True),
                ("workflow_dispatch", "refs/heads/main", "", True),
                ("workflow_dispatch", "refs/heads/candidate", "a" * 40, False),
                ("workflow_dispatch", "refs/tags/v1.0.0", "", False),
                ("workflow_dispatch", "refs/tags/v1.0.0", "a" * 40, False),
                ("push", "refs/tags/v1.0.0", "a" * 40, True),
                ("push", "refs/tags/v1.0.0", "b" * 40, False),
                ("push", "refs/tags/v1.0.0", "", False),
                ("push", "refs/heads/main", "a" * 40, False),
                ("pull_request", "refs/pull/1/merge", "", False),
                ("pull_request", "refs/pull/1/merge", "a" * 40, False)):
            with tempfile.TemporaryDirectory() as temporary:
                environment = {"EVENT": event, "EXPECTED": expected,
                    "SOURCE": "a" * 40, "REPOSITORY": "microsoft/brewlet", "REF": ref,
                    "GITHUB_OUTPUT": str(Path(temporary) / "output")}
                result = subprocess.run(["bash", "-eu", "-c", program], env=environment, capture_output=True)
                self.assertEqual(success, result.returncode == 0, (event, ref, expected))

    def test_e2e_is_reusable_real_execution_only_and_pr_guard_accepts_forks(self):
        text = (ROOT / ".github/workflows/e2e.yml").read_text()
        self.assertIn("  workflow_call:", text)
        self.assertNotIn("  pull_request:", text)
        self.assertNotIn("pull_request_target", text)
        self.assertNotIn("secrets.", text)
        self.assertNotIn("run_check.py", text)
        self.assertNotIn("make acceptance", text)
        self.assertNotIn("unittest discover", text)
        self.assertIn("harness.py --scenario pr \\\n", text)
        self.assertIn('--verify-pr "acceptance-export/pr-e2e-${ARCHITECTURE}.json"', text)
        export = text.split("      - name: Export only public PR outcomes", 1)[1].split(
            "      - name:", 1)[0]
        self.assertIn("needs: context", text.split("\n  execution:", 1)[1])
        self.assertIn("if: always() && env.SCENARIO == 'pr'", export)
        self.assertNotIn("${{ inputs.", export.split("        run: |", 1)[1])
        self.assertIn("persist-credentials: false", text)
        for name in ("Restore PR E2E host Go caches", "Restore PR E2E image Go build cache",
                     "Seed BuildKit Go build cache mount", "Extract BuildKit Go build cache mount"):
            step = text.split("      - name: " + name, 1)[1].split("      - ", 1)[0]
            self.assertIn("env.SCENARIO == 'pr'", step, name)
        self.assertIn("cache: ${{ env.SCENARIO != 'pr' }}", text)
        self.assertLess(text.index("Seed BuildKit"), text.index("harness.py --scenario pr"))
        self.assertLess(text.index("harness.py --scenario pr"), text.index("Extract BuildKit"))
        program = block(text, "Refuse unsupported execution contexts")
        for event, ref, head, scenario, success in (
                ("pull_request", "refs/pull/1/merge", "microsoft/brewlet", "pr", True),
                ("pull_request", "refs/pull/1/merge", "fork/brewlet", "pr", True),
                ("pull_request", "refs/pull/1/merge", "microsoft/brewlet", "complete", False),
                ("schedule", "refs/heads/main", "microsoft/brewlet", "pr", True),
                ("schedule", "refs/heads/candidate", "microsoft/brewlet", "pr", False),
                ("schedule", "refs/heads/main", "microsoft/brewlet", "complete", False),
                ("push", "refs/tags/v1.0.0", "microsoft/brewlet", "pr", True),
                ("push", "refs/tags/v1.0.0", "microsoft/brewlet", "complete", False),
                ("push", "refs/heads/main", "microsoft/brewlet", "pr", False),
                ("push", "refs/tags/untrusted", "microsoft/brewlet", "pr", False),
                ("workflow_dispatch", "refs/heads/candidate", "microsoft/brewlet", "complete", True),
                ("workflow_dispatch", "refs/heads/candidate", "microsoft/brewlet", "pr", True),
                ("workflow_dispatch", "refs/tags/untrusted", "microsoft/brewlet", "pr", False)):
            environment = {"EVENT": event, "REF": ref, "HEAD_REPOSITORY": head, "SCENARIO": scenario,
                "REPOSITORY": "microsoft/brewlet", "SOURCE": "a" * 40, "EXPECTED_SOURCE": "a" * 40,
                "ARCHITECTURE": "amd64", "GITHUB_OUTPUT": os.devnull}
            result = subprocess.run(["bash", "-eu", "-c", program], env=environment, capture_output=True)
            self.assertEqual(success, result.returncode == 0, (event, ref, head, scenario))
        self.assertLess(text.index('test "$SOURCE" = "$EXPECTED_SOURCE"'), text.index("- uses: actions/checkout"))

    def test_pr_image_cache_timeout_warns_and_discards_partial_export(self):
        text = (ROOT / ".github/workflows/e2e.yml").read_text()
        program = block(text, "Extract BuildKit Go build cache mount")
        with tempfile.TemporaryDirectory() as temporary:
            cache = Path(temporary) / "image-go-build"
            cache.mkdir()
            stubs = """
                docker() { return 0; }
                timeout() {
                    mkdir "$RUNNER_TEMP/image-go-build"
                    touch "$RUNNER_TEMP/image-go-build/partial"
                    return 124
                }
            """
            result = subprocess.run(["bash", "-eu", "-c", stubs + program], cwd=ROOT,
                                    env={"RUNNER_TEMP": temporary}, check=True, capture_output=True, text=True)
            self.assertIn("::warning::", result.stdout)
            self.assertFalse(cache.exists())

    def test_standalone_e2e_resolves_full_weekly_and_manual_runs_without_widening_callers(self):
        text = (ROOT / ".github/workflows/e2e.yml").read_text()
        self.assertIn("  schedule:", triggers(text))
        self.assertRegex(text, r'cron: "\d+ \d+ \* \* [0-6]"')
        dispatch = text.split("  workflow_dispatch:", 1)[1].split("\npermissions:", 1)[0]
        self.assertIn("default: complete", dispatch)
        self.assertIn("default: both", dispatch)
        program = block(text, "Refuse unsupported execution contexts")
        sha = "a" * 40
        for event, expected, scenario, arch, ref, plan in (
                ("schedule", "", "", "", "main", ("complete", ["amd64", "arm64"])),
                ("schedule", "", "", "", "topic", None),
                ("schedule", "", "pr", "amd64", "main", None),
                ("schedule", sha, "pr", "arm64", "main", ("pr", ["arm64"])),
                ("workflow_dispatch", sha, "complete", "both", "topic", ("complete", ["amd64", "arm64"])),
                ("workflow_dispatch", sha, "control", "arm64", "topic", ("control", ["arm64"])),
                ("workflow_dispatch", "", "", "", "main", None)):
            with self.subTest(event=event, expected=expected, scenario=scenario, arch=arch, ref=ref), \
                    tempfile.TemporaryDirectory() as temporary:
                output = Path(temporary) / "output"
                env = {"EVENT": event, "SOURCE": sha, "EXPECTED_SOURCE": expected, "SCENARIO": scenario,
                       "ARCHITECTURE": arch, "REF": "refs/heads/" + ref, "REPOSITORY": "microsoft/brewlet",
                       "GITHUB_OUTPUT": str(output)}
                result = subprocess.run(["bash", "-eu", "-c", program], env=env, capture_output=True)
                self.assertEqual(plan is not None, result.returncode == 0)
                if plan:
                    values = dict(line.split("=", 1) for line in output.read_text().splitlines())
                    self.assertEqual((sha, *plan), (values["source"], values["scenario"],
                                                    json.loads(values["architectures"])))

    def test_manual_e2e_main_alias_pins_the_dispatched_commit(self):
        text = (ROOT / ".github/workflows/e2e.yml").read_text()
        self.assertIn("WORKFLOW_REF: ${{ github.workflow_ref }}", text)
        program = block(text, "Refuse unsupported execution contexts")
        sha = "a" * 40
        base = {"EVENT": "workflow_dispatch", "REF": "refs/heads/main",
                "WORKFLOW_REF": "microsoft/brewlet/.github/workflows/e2e.yml@refs/heads/main",
                "REPOSITORY": "microsoft/brewlet", "SOURCE": sha, "EXPECTED_SOURCE": "main",
                "SCENARIO": "complete", "ARCHITECTURE": "both"}
        cases = (
            ({}, True),
            ({"SOURCE": "b" * 40, "SCENARIO": "pr", "ARCHITECTURE": "arm64"}, True),
            ({"REF": "refs/heads/candidate"}, False),
            ({"REF": "refs/tags/main"}, False),
            ({"WORKFLOW_REF": "microsoft/brewlet/.github/workflows/release-gate-tests.yml@refs/heads/main",
              "SCENARIO": "pr", "ARCHITECTURE": "amd64"}, False),
            ({"EVENT": "schedule", "SCENARIO": "pr", "ARCHITECTURE": "amd64"}, False),
            ({"EVENT": "push", "REF": "refs/tags/v1.0.0", "SCENARIO": "pr"}, False),
            ({"SOURCE": ""}, False),
            ({"SOURCE": "main"}, False),
            ({"SOURCE": "A" * 40}, False),
            ({"EXPECTED_SOURCE": "b" * 40}, False),
            ({"EXPECTED_SOURCE": sha,
              "WORKFLOW_REF": "microsoft/brewlet/.github/workflows/release-gate-tests.yml@refs/heads/main",
              "SCENARIO": "pr", "ARCHITECTURE": "amd64"}, True),
        )
        for overrides, success in cases:
            with self.subTest(overrides=overrides), tempfile.TemporaryDirectory() as temporary:
                output = Path(temporary) / "output"
                env = dict(base, **overrides, GITHUB_OUTPUT=str(output))
                result = subprocess.run(["bash", "-eu", "-c", program], env=env, capture_output=True)
                self.assertEqual(success, result.returncode == 0, result.stderr.decode())
                if success:
                    values = dict(line.split("=", 1) for line in output.read_text().splitlines())
                    self.assertEqual(env["SOURCE"], values["source"])
                    self.assertEqual(env["SCENARIO"], values["scenario"])
                    self.assertEqual(["amd64", "arm64"] if env["ARCHITECTURE"] == "both"
                                     else [env["ARCHITECTURE"]], json.loads(values["architectures"]))

    def test_dispatch_moved_head_bad_architecture_and_unknown_scope_fail_closed(self):
        text = (ROOT / ".github/workflows/e2e.yml").read_text()
        program = block(text, "Refuse unsupported execution contexts")
        for field, values in {
                "EXPECTED_SOURCE": ("b" * 40, "", "main", "A" * 40, "a" * 39),
                "ARCHITECTURE": ("emulated", "", "AMD64"),
                "SCENARIO": ("publish", "verify-only", "non-live", "")}.items():
            for value in values:
                environment = {"EVENT": "workflow_dispatch", "REF": "refs/heads/candidate",
                    "HEAD_REPOSITORY": "microsoft/brewlet", "REPOSITORY": "microsoft/brewlet",
                    "SOURCE": "a" * 40, "EXPECTED_SOURCE": "a" * 40, "SCENARIO": "pr",
                    "ARCHITECTURE": "amd64", "GITHUB_OUTPUT": os.devnull}
                environment[field] = value
                result = subprocess.run(["bash", "-eu", "-c", program], env=environment, capture_output=True)
                self.assertNotEqual(0, result.returncode, (field, value))


    def test_language_examples_run_weekly_in_one_non_gating_matrix_workflow(self):
        text = (ROOT / ".github/workflows/language-e2e.yml").read_text()
        languages = ("python", "java", "node", "dotnet", "php", "wasm")
        self.assertEqual(["  schedule:", "  workflow_dispatch:"], triggers(text))
        self.assertRegex(text, r'cron: "\d+ \d+ \* \* [0-6]"', "language examples run weekly")
        self.assertIn("options: [all, " + ", ".join(languages) + "]", text)
        self.assertIn("'" + json.dumps(list(languages), separators=(",", ":")) + "'", text)
        self.assertIn("fail-fast: false", text)
        self.assertIn("permissions:\n  contents: read", text)
        self.assertIn("persist-credentials: false", text)
        self.assertNotIn("secrets.", text)
        self.assertNotIn("continue-on-error", text)
        self.assertIn("inputs.architecture == 'arm64' && 'ubuntu-24.04-arm' || 'ubuntu-24.04'", text)
        self.assertLess(text.index("Refuse unsupported execution contexts"), text.index("actions/checkout@"))
        self.assertIn('--without-pinned-scenarios --local-language "$LANGUAGE"', text)
        self.assertIn('if test "$LANGUAGE" = java; then scenario=maven; fi', text)
        self.assertIn('integration-tests/live-v2/wasm.py --work "$work"', text)
        self.assertIn("--target wasm32-wasip2", text)
        # Gating PR, full and release validation never run the example languages.
        for name in ("pr.yml", "release-gate-tests.yml", "release.yml", "e2e.yml", "checks.yml"):
            self.assertNotIn("language-e2e", (ROOT / ".github/workflows" / name).read_text(), name)
        program = block(text, "Refuse unsupported execution contexts")
        for event, ref, language, architecture, runner, success in (
                ("schedule", "refs/heads/main", "php", "amd64", "X64", True),
                ("schedule", "refs/heads/main", "java", "arm64", "ARM64", True),
                ("schedule", "refs/heads/main", "python", "amd64", "X64", True),
                ("schedule", "refs/heads/main", "wasm", "arm64", "ARM64", True),
                ("schedule", "refs/heads/candidate", "node", "amd64", "X64", False),
                ("workflow_dispatch", "refs/heads/candidate", "dotnet", "amd64", "X64", True),
                ("workflow_dispatch", "refs/tags/v1.0.0", "dotnet", "amd64", "X64", False),
                ("pull_request", "refs/pull/1/merge", "php", "amd64", "X64", False),
                ("push", "refs/heads/main", "php", "amd64", "X64", False),
                ("schedule", "refs/heads/main", "ruby", "amd64", "X64", False),
                ("schedule", "refs/heads/main", "all", "amd64", "X64", False),
                ("schedule", "refs/heads/main", "php", "emulated", "X64", False),
                ("schedule", "refs/heads/main", "php", "arm64", "X64", False),
                ("schedule", "refs/heads/main", "php", "amd64", "ARM64", False)):
            environment = {"EVENT": event, "REF": ref, "REPOSITORY": "microsoft/brewlet",
                           "LANGUAGE": language, "ARCHITECTURE": architecture, "RUNNER_ARCH": runner}
            result = subprocess.run(["bash", "-eu", "-c", program], env=environment, capture_output=True)
            self.assertEqual(success, result.returncode == 0, (event, ref, language, architecture, runner))
        environment = {"EVENT": "schedule", "REF": "refs/heads/main", "REPOSITORY": "fork/brewlet",
                       "LANGUAGE": "php", "ARCHITECTURE": "amd64"}
        self.assertNotEqual(0, subprocess.run(["bash", "-eu", "-c", program], env=environment,
                                              capture_output=True).returncode)


if __name__ == "__main__":
    unittest.main()
