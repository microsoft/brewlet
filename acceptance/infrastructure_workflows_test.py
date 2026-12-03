"""Offline contracts for scanning, dependency updates and Pages publication."""

import json
from pathlib import Path
import re
import subprocess
import tempfile
import unittest

ROOT = Path(__file__).resolve().parents[1]
WORKFLOWS = ROOT / ".github/workflows"


class InfrastructureWorkflowTests(unittest.TestCase):
    def test_codeql_is_reusable_and_defaults_to_every_repository_language(self):
        text = (WORKFLOWS / "codeql.yml").read_text()
        triggers = text.split("\non:\n", 1)[1].split("\npermissions:", 1)[0]
        self.assertEqual(["  workflow_call:"],
                         [line for line in triggers.splitlines() if line.startswith("  ") and not line.startswith("   ")])
        self.assertNotIn("paths:", text)
        self.assertNotIn("pull_request_target", text)
        every = ["actions", "csharp", "go", "java-kotlin", "javascript-typescript", "python"]
        default = re.search(r"default: '(\[.*\])'", text).group(1)
        self.assertEqual(every, json.loads(default))
        guard = text.split("Require a supported language", 1)[1].split("\n      - ", 1)[0]
        self.assertIn("case \"$LANGUAGE\" in " + "|".join(every) + ") ;;", guard)
        self.assertIn("language: ${{ fromJSON(inputs.languages) }}", text)
        self.assertIn("BUILD_MODE: ${{ matrix.language == 'go' && 'autobuild' || 'none' }}", text)
        self.assertIn("go-version-file: go.mod", text)
        self.assertIn("global-json-file: integration-tests/fixtures/dotnet/global.json", text)
        self.assertIn("if: env.BUILD_MODE == 'autobuild'", text)
        self.assertIn("languages: ${{ matrix.language }}", text)
        self.assertIn("build-mode: ${{ env.BUILD_MODE }}", text)
        self.assertIn("category: /language:${{ matrix.language }}", text)
        self.assertIn("      security-events: write", text)
        self.assertIn("persist-credentials: false", text)
        pr = (WORKFLOWS / "pr.yml").read_text().split("\n  codeql:", 1)[1].split("\n\n", 1)[0]
        self.assertIn("languages: ${{ needs.context.outputs.codeql }}", pr)
        for caller in (pr, (WORKFLOWS / "release-gate-tests.yml").read_text().split("\n  codeql:", 1)[1]):
            self.assertIn("uses: ./.github/workflows/codeql.yml", caller)
            self.assertIn("security-events: write", caller)

    def test_dependabot_uses_current_manifest_locations(self):
        text = (ROOT / ".github/dependabot.yml").read_text()
        self.assertTrue(text.startswith("version: 2\n"))
        expected = {
            "github-actions": {"/": ".github/workflows"},
            "docker": {"/.github/builder": ".github/builder/Dockerfile",
                       "/.devcontainer": ".devcontainer/Dockerfile"},
            "devcontainers": {"/": ".devcontainer/devcontainer.json"},
            "gomod": {"/": "go.mod"},
            "maven": {"/maven-plugin": "maven-plugin/pom.xml",
                      **{"/integration-tests/fixtures/java/" + name:
                         "integration-tests/fixtures/java/" + name + "/pom.xml"
                         for name in ("app", "bom", "dependency")}},
            "pip": {"/site": "site/requirements.txt"},
            "nuget": {"/integration-tests/fixtures/dotnet": "integration-tests/fixtures/dotnet/global.json",
                      **{"/integration-tests/fixtures/dotnet/" + name:
                         "integration-tests/fixtures/dotnet/" + name + "/" + name + ".csproj"
                         for name in ("App", "Greeting")}},
        }
        blocks = text.split("  - package-ecosystem: ")[1:]
        self.assertEqual(set(expected), {section.splitlines()[0] for section in blocks})
        for section in blocks:
            ecosystem = section.splitlines()[0]
            self.assertIn("interval: weekly", section)
            directories = re.findall(r"^    directory: (/\S*)$|^      - (/\S*)$",
                                     section, re.MULTILINE)
            self.assertEqual(set(expected[ecosystem]), {single or multiple for single, multiple in directories})
            for manifest in expected[ecosystem].values():
                self.assertTrue((ROOT / manifest).exists(), manifest)

    def test_pages_deploys_only_a_successful_checked_main_build(self):
        text = (WORKFLOWS / "site-deploy.yml").read_text()
        preview = (WORKFLOWS / "site-pages.yml").read_text()
        triggers = text.split("\non:\n", 1)[1].split("\npermissions:", 1)[0]
        self.assertIn("branches: [main]", triggers)
        self.assertIn("  workflow_dispatch:", triggers)
        self.assertNotIn("pull_request", triggers)
        build, rest = text.split("\n  package:\n", 1)
        package, deploy = rest.split("\n  deploy:\n", 1)
        guard = re.search(r"^    if: >-\n((?:      .*\n)+)", build, re.MULTILINE)
        self.assertIsNotNone(guard)
        self.assertEqual(
            "github.repository == 'microsoft/brewlet' && github.ref == 'refs/heads/main' && "
            "(github.event_name != 'workflow_run' || "
            "(github.event.workflow_run.conclusion == 'success' && "
            "github.event.workflow_run.event == 'push'))",
            " ".join(guard.group(1).split()),
        )
        self.assertIn("uses: ./.github/workflows/site-pages.yml", build)
        self.assertIn("expected_sha: ${{ github.sha }}", build)
        self.assertNotIn(": write", build)
        self.assertIn("    needs: build\n", package)
        self.assertNotIn(": write", package)
        artifact = re.search(r"name: (brewlet-website-preview)", preview).group(1)
        self.assertIn("name: " + artifact, package)
        self.assertIn("path: site/_site", package)
        for action in ("download-artifact", "upload-pages-artifact"):
            self.assertIn("actions/" + action + "@", package)
        self.assertIn("artifact_name=github-pages-${{ github.run_attempt }}", package)
        upload = package.split("actions/upload-pages-artifact@", 1)[1].split("\n      - ", 1)[0]
        self.assertIn("name: ${{ steps.name.outputs.artifact_name }}", upload)
        # deploy-pages must not run in the job that uploads the artifact.
        self.assertIn("    needs: package\n", deploy)
        self.assertNotIn("always()", deploy)
        self.assertIn("      name: github-pages", deploy)
        self.assertIn("      pages: write", deploy)
        self.assertIn("      id-token: write", deploy)
        self.assertNotIn("actions/checkout", package + deploy)
        self.assertNotIn("upload-pages-artifact", deploy)
        for action in ("configure-pages", "deploy-pages"):
            self.assertIn("actions/" + action + "@", deploy)
        deployment = deploy.split("actions/deploy-pages@", 1)[1].split("\n      - ", 1)[0]
        self.assertIn("artifact_name: ${{ needs.package.outputs.artifact_name }}", deployment)
        for unsafe in ("deploy-pages", "pages: write", "id-token: write"):
            self.assertNotIn(unsafe, preview)
        self.assertIn("group: site-preview-${{ github.workflow }}-${{ github.ref }}", preview)
        self.assertIn("group: pages\n  cancel-in-progress: false", text)

    def test_site_build_checks_out_only_pr_heads_or_main_commits(self):
        preview = (WORKFLOWS / "site-pages.yml").read_text()
        guard = preview.split("      - name: Require the exact website source\n", 1)[1].split(
            "\n      - ", 1)[0]
        script = re.search(r"\n        run: \|\n((?:          .*\n)+)", guard + "\n").group(1)
        script = "\n".join(line[10:] for line in script.splitlines())
        cases = (
            ("pull_request", "refs/pull/42/merge", "a" * 40, "a" * 40, "microsoft/brewlet", True),
            ("workflow_dispatch", "refs/heads/main", "a" * 40, "a" * 40, "microsoft/brewlet", True),
            ("push", "refs/heads/main", "a" * 40, "a" * 40, "microsoft/brewlet", True),
            ("workflow_run", "refs/heads/main", "a" * 40, "a" * 40, "microsoft/brewlet", True),
            ("workflow_dispatch", "refs/heads/feature", "a" * 40, "a" * 40, "microsoft/brewlet", False),
            ("push", "refs/heads/feature", "a" * 40, "a" * 40, "microsoft/brewlet", False),
            ("schedule", "refs/heads/main", "a" * 40, "a" * 40, "microsoft/brewlet", False),
            ("workflow_dispatch", "refs/heads/main", "a" * 40, "b" * 40, "microsoft/brewlet", False),
            ("workflow_dispatch", "refs/heads/main", "a" * 40, "a" * 40, "attacker/fork", False),
        )
        for event, ref, source, expected, repository, success in cases:
            environment = {"EVENT": event, "REF": ref, "SOURCE_SHA": source,
                           "EXPECTED_SOURCE": expected, "REPOSITORY": repository}
            with tempfile.TemporaryDirectory() as temporary:
                result = subprocess.run(["bash", "-eu", "-c", script], env=environment,
                                        capture_output=True)
            self.assertEqual(success, result.returncode == 0, (event, ref, source, expected))

        self.assertIn(
            "if: github.event_name == 'pull_request'\n        with:\n"
            "          ref: ${{ github.event.pull_request.head.sha }}", preview)
        self.assertIn(
            "if: github.event_name != 'pull_request'\n        with:\n"
            "          ref: ${{ github.sha }}", preview)

    def test_new_workflows_pin_actions_and_do_not_expose_secrets(self):
        for name in ("codeql.yml", "site-deploy.yml", "pr.yml", "checks.yml", "release-gate-tests.yml",
                     "language-e2e.yml", "builder-image.yml"):
            text = (WORKFLOWS / name).read_text()
            self.assertIn("permissions:\n  contents: read", text)
            self.assertNotIn("secrets.", text)
            for action in re.findall(r"uses: (\S+)", text):
                if not action.startswith("./"):
                    self.assertRegex(action, r"^[\w/-]+@[0-9a-f]{40}$")

    def test_builder_image_matches_the_toolchain_pins_it_replaces(self):
        dockerfile = (ROOT / ".github/builder/Dockerfile").read_text()
        def arg(name):
            return re.search(r"^ARG " + name + r"=(\S+)$", dockerfile, re.MULTILINE).group(1)
        go = re.search(r"^go (\S+)$", (ROOT / "go.mod").read_text(), re.MULTILINE).group(1)
        self.assertEqual(go, arg("GO_VERSION"))
        dotnet = json.loads((ROOT / "integration-tests/fixtures/dotnet/global.json").read_text())
        self.assertEqual(dotnet["sdk"]["version"], arg("DOTNET_SDK_VERSION"))
        rust = (ROOT / "examples/wasm/spin-component/rust-toolchain.toml").read_text()
        self.assertIn('channel = "' + arg("RUST_TOOLCHAIN") + '"', rust)
        e2e = (WORKFLOWS / "e2e.yml").read_text()
        self.assertIn("version: v" + arg("HELM_VERSION"), e2e)
        self.assertIn("version: v" + arg("KUBECTL_VERSION"), e2e)
        self.assertIn("sigs.k8s.io/kind@v" + arg("KIND_VERSION"), e2e)
        self.assertTrue(arg("JDK_RELEASE").startswith("21."))


if __name__ == "__main__":
    unittest.main()
