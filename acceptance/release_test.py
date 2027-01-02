"""Offline release tests use synthetic artifacts only, never release receipts."""

import copy
import io
import json
import os
from pathlib import Path
import shutil
import tarfile
import tempfile
import unittest
from unittest.mock import patch
import zipfile

from scripts import release as r
from scripts import release_assurance as a
from scripts import publish_release as p
from scripts import release_tools as tools


def gradle_payload(output, config, fault=None):
    """Synthetic Gradle publication with the files and metadata that the real build writes."""
    version, base = config["version"], "brewlet-gradle-plugin-" + config["version"]
    def pom(group, artifact, dependencies=""):
        return ('<project xmlns="http://maven.apache.org/POM/4.0.0">'
                f"<groupId>{group}</groupId><artifactId>{artifact}</artifactId><version>{version}</version>"
                f"{dependencies}</project>")
    def depends(artifact):
        return ("<dependencies><dependency><groupId>sh.brewlet</groupId>"
                f"<artifactId>{artifact}</artifactId><version>{version}</version></dependency></dependencies>")
    for suffix in (".jar", "-sources.jar", "-javadoc.jar"):
        with zipfile.ZipFile(output / (base + suffix), "w") as jar:
            jar.writestr("META-INF/LICENSE.txt", b"other" if fault == "license" else
                         (r.ROOT / "LICENSE.txt").read_bytes())
            if fault != "notice" or suffix != "-sources.jar":
                jar.writestr("META-INF/NOTICE.txt", (r.ROOT / "gradle-plugin/NOTICE.txt").read_bytes())
            if suffix == ".jar" and fault != "descriptor":
                jar.writestr("META-INF/gradle-plugins/sh.brewlet.properties",
                             "implementation-class=sh.brewlet.gradle.BrewletPlugin\n")
    (output / (base + ".pom")).write_text(pom("sh.brewlet", "other" if fault == "coordinates" else
        "brewlet-gradle-plugin", depends("library") if fault == "dependency" else ""))
    (output / f"sh.brewlet.gradle.plugin-{version}.pom").write_text(
        pom("sh.brewlet", "sh.brewlet.gradle.plugin", depends("other" if fault == "marker" else "brewlet-gradle-plugin")))
    files = [{"name": base + suffix, "sha256": "0" * 64 if fault == "metadata" else
              r.sha((output / (base + suffix)).read_bytes())} for suffix in (".jar", "-sources.jar", "-javadoc.jar")]
    (output / (base + ".module")).write_text(json.dumps({
        "component": {"group": "sh.brewlet", "module": "brewlet-gradle-plugin", "version": version},
        "variants": [{"files": [file]} for file in files]}))


class IdentityTests(unittest.TestCase):
    def test_current_coordinates_and_metadata_agree(self):
        config = r.policy()
        self.assertEqual("0.14.6", config["version"])
        self.assertFalse(r.is_prerelease(config["version"]))
        self.assertFalse(r.is_stable(config["version"]))
        fixture = r.ET.parse(r.ROOT / "integration-tests/fixtures/java/app/pom.xml").getroot()
        plugin = next(item for item in fixture.findall("m:build/m:plugins/m:plugin", r.NS)
                      if item.findtext("m:artifactId", namespaces=r.NS) == "brewlet-maven-plugin")
        self.assertEqual(config["version"], plugin.findtext("m:version", namespaces=r.NS))
        self.assertEqual([{"sourceVersion": config["version"], "targetVersion": config["version"],
                           "method": "drain-teardown-reinstall"}],
                         config["publicationPolicy"]["supportedTransitions"])
        self.assertIsNone(config["publicationPolicy"]["legalApproval"])
        self.assertEqual("2FF61160B931430B78AEB59551E003AB27AE3E0F",
                         config["publicationPolicy"]["mavenSigningFingerprint"])

    def test_only_explicit_semantic_versions_are_accepted(self):
        for value in ("v1.0.0", "v1.0.0-alpha.1", "1.0", "01.0.0", "0.08.0", "1.0.0-SNAPSHOT",
                      "1.0.0-alpha.01", "1.0.0-alpha.1+mutable", "1.0.0-preview.1",
                      "../../file", "1.0.0\n", "1.0.0-rc.1\n"):
            self.assertIsNone(r.VERSION.fullmatch(value), value)
        for value in ("0.8.0", "0.10.1", "1.0.0", "1.1.0", "1.0.0-alpha.1", "1.0.0-beta.12", "1.0.0-rc.0"):
            self.assertIsNotNone(r.VERSION.fullmatch(value))

    def test_only_suffixed_versions_are_prereleases_and_betas_are_not_stable(self):
        for value in ("0.8.0-rc.1", "1.0.0-alpha.1", "1.0.0-rc.2", "2.0.0-beta.0"):
            self.assertTrue(r.is_prerelease(value), value)
            self.assertFalse(r.is_stable(value), value)
        for value in ("0.8.0", "0.9.3"):
            self.assertFalse(r.is_prerelease(value), value)
            self.assertFalse(r.is_stable(value), value)
        for value in ("1.0.0", "1.2.3", "10.0.0"):
            self.assertFalse(r.is_prerelease(value), value)
            self.assertTrue(r.is_stable(value), value)
        with self.assertRaises(ValueError):
            r.is_prerelease("v0.8.0")

    def identity_root(self, temp):
        root = Path(temp)
        for name in ("release.json", "maven-plugin/pom.xml", "gradle-plugin/build.gradle.kts",
                     "gradle-plugin/settings.gradle.kts", "kubernetes/charts/brewlet/Chart.yaml",
                     "kubernetes/charts/brewlet/values.yaml"):
            (root / name).parent.mkdir(parents=True, exist_ok=True)
            (root / name).write_bytes((r.ROOT / name).read_bytes())
        return root

    def test_gradle_coordinates_are_protected(self):
        with tempfile.TemporaryDirectory() as temp:
            root = self.identity_root(temp)
            self.assertEqual({"groupId": "sh.brewlet", "artifactId": "brewlet-gradle-plugin",
                              "pluginId": "sh.brewlet", "minimumJava": 17}, r.policy(root)["gradle"])
            for name, old, new, message in (
                    ("release.json", "brewlet-gradle-plugin", "other-plugin", "unexpected Gradle"),
                    ("release.json", '"pluginId": "sh.brewlet"', '"pluginId": "other"', "unexpected Gradle"),
                    ("gradle-plugin/build.gradle.kts", 'group = "sh.brewlet"', 'group = "other"', "Gradle identity drift: group"),
                    ("gradle-plugin/build.gradle.kts", 'id = "sh.brewlet"', 'id = "other"', "Gradle identity drift: plugin"),
                    ("gradle-plugin/settings.gradle.kts", "brewlet-gradle-plugin", "other", "Gradle identity drift: artifact")):
                path = root / name
                original = path.read_text()
                self.assertEqual(1, original.count(old), old)
                path.write_text(original.replace(old, new))
                with self.subTest(name=name, new=new), self.assertRaisesRegex(ValueError, message):
                    r.policy(root)
                path.write_text(original)

    def test_mismatched_pom_gradle_build_or_chart_fails(self):
        with tempfile.TemporaryDirectory() as temp:
            root = self.identity_root(temp)
            for name in ("maven-plugin/pom.xml", "gradle-plugin/build.gradle.kts",
                         "kubernetes/charts/brewlet/Chart.yaml"):
                path = root / name
                original = path.read_text()
                path.write_text(original.replace(r.policy()["version"], r.policy()["version"] + "-SNAPSHOT"))
                with self.assertRaisesRegex(ValueError, "identity drift"):
                    r.policy(root)
                path.write_text(original)


class PackagingTests(unittest.TestCase):
    def test_archive_bytes_and_metadata_are_deterministic(self):
        with tempfile.TemporaryDirectory() as temp:
            first, second = Path(temp) / "first.tgz", Path(temp) / "second.tgz"
            entries = {"NOTICE.txt": (b"notice", 0o644), "brewlet": (b"binary", 0o755)}
            r.archive(first, entries, 100)
            r.archive(second, dict(reversed(list(entries.items()))), 100)
            self.assertEqual(first.read_bytes(), second.read_bytes())
            self.assertEqual(entries, r.members(first))
            with tarfile.open(first) as archive:
                self.assertEqual(sorted(entries), archive.getnames())
                self.assertTrue(all(x.uid == 0 and x.gid == 0 and x.mtime == 100
                                    and not x.uname and not x.gname for x in archive))

    def test_unsafe_duplicate_and_link_members_fail(self):
        with tempfile.TemporaryDirectory() as temp:
            path = Path(temp) / "bad.tar"
            for names, link in ((["../escape"], False), (["/absolute"], False),
                                (["same", "same"], False), (["link"], True)):
                with tarfile.open(path, "w") as archive:
                    for name in names:
                        info = tarfile.TarInfo(name)
                        if link:
                            info.type, info.linkname = tarfile.SYMTYPE, "../escape"
                            archive.addfile(info)
                        else:
                            info.size = 1
                            archive.addfile(info, io.BytesIO(b"x"))
                with self.subTest(names=names, link=link), self.assertRaises(ValueError):
                    r.members(path)

    def test_exact_payload_set_includes_every_distribution(self):
        names = r.expected_files(r.policy())
        self.assertEqual(15, len(names))
        for suffix in (".jar", "-sources.jar", "-javadoc.jar", ".pom", ".module"):
            self.assertIn("brewlet-gradle-plugin-0.14.6" + suffix, names)
        self.assertIn("sh.brewlet.gradle.plugin-0.14.6.pom", names)
        self.assertIn("brewlet-0.14.6.tgz", names)
        self.assertIn("brewlet-maven-plugin-0.14.6-javadoc.jar", names)

    def test_gradle_payload_identity_legal_files_and_metadata_are_checked(self):
        config = r.policy()
        for fault in (None, "license", "notice", "descriptor", "coordinates", "dependency", "marker", "metadata"):
            with self.subTest(fault=fault), tempfile.TemporaryDirectory() as temp:
                gradle_payload(Path(temp), config, fault)
                if fault:
                    with self.assertRaises((ValueError, KeyError)):
                        r.validate_gradle(Path(temp), config)
                else:
                    r.validate_gradle(Path(temp), config)

    def test_packaged_chart_profile_renders_with_current_schema(self):
        if not shutil.which("helm"):
            if os.environ.get("CI"):
                self.fail("Helm is required in CI for chart contract tests")
            self.skipTest("Helm unavailable")
        config = copy.deepcopy(r.policy())
        config["cliTargets"] = []
        digest = "sha256:" + "a" * 64
        with tempfile.TemporaryDirectory() as temp:
            output = Path(temp)
            chart = shutil.copytree(r.ROOT / "kubernetes/charts/brewlet", output / "chart")
            values = chart / "values.yaml"
            text = values.read_text()
            for repository in config["images"].values():
                text = text.replace(repository + ":" + config["version"], repository + "@" + digest)
            values.write_text(text)
            shutil.copyfile(r.ROOT / "LICENSE.txt", chart / "LICENSE.txt")
            r.run(["helm", "package", chart, "--destination", output])
            base = "brewlet-maven-plugin-" + config["version"]
            (output / (base + ".pom")).write_text(
                '<project xmlns="http://maven.apache.org/POM/4.0.0">'
                f'<groupId>{config["maven"]["groupId"]}</groupId>'
                f'<artifactId>{config["maven"]["artifactId"]}</artifactId>'
                f'<version>{config["version"]}</version></project>')
            for suffix in (".jar", "-sources.jar", "-javadoc.jar"):
                with zipfile.ZipFile(output / (base + suffix), "w") as jar:
                    jar.writestr("META-INF/LICENSE.txt", (r.ROOT / "LICENSE.txt").read_bytes())
                    jar.writestr("META-INF/NOTICE.txt", "fixture notice")
                    if suffix == ".jar":
                        jar.writestr("META-INF/maven/plugin.xml",
                                     f'<plugin><version>{config["version"]}</version></plugin>')
            gradle_payload(output, config)
            with patch.object(r, "image_identity", return_value={"digest": digest}):
                r.validate_payloads(output, config)


class AssuranceTests(unittest.TestCase):
    def test_spdx_primary_subject_has_digest_and_contains_scanned_packages(self):
        raw = {"spdxVersion": "SPDX-2.3", "creationInfo": {}, "packages": [
            {"SPDXID": "SPDXRef-runtime", "name": "actual-runtime"}], "relationships": []}
        value = a.spdx_subject(raw, "fixture", "a" * 64, "2026-01-01T00:00:00Z")
        self.assertEqual("a" * 64, value["packages"][-1]["checksums"][0]["checksumValue"])
        self.assertIn({"spdxElementId": "SPDXRef-BrewletReleaseSubject", "relationshipType": "CONTAINS",
                       "relatedSpdxElement": "SPDXRef-runtime"}, value["relationships"])

    def test_only_the_maven_plugin_sbom_includes_maven_dependencies(self):
        with tempfile.TemporaryDirectory() as temp:
            root, scan = Path(temp) / "root", Path(temp) / "scan"
            (root / "maven-plugin/target").mkdir(parents=True)
            scan.mkdir()
            dependency = root / "jackson-databind.jar"
            dependency.write_bytes(b"dependency")
            (root / "maven-plugin/target/runtime-classpath.txt").write_text(str(dependency))
            gradle, maven = "brewlet-gradle-plugin-1.2.3.jar", "brewlet-maven-plugin-1.2.3.jar"
            for name in (gradle, maven):
                (root / name).write_bytes(b"plugin")
            with patch.object(a, "ROOT", root):
                self.assertEqual("file:" + str(root / gradle), a.scan_source(root / gradle, scan))
                self.assertEqual([], list(scan.iterdir()))
                self.assertEqual("dir:" + str(scan), a.scan_source(root / maven, scan))
                self.assertEqual({maven, dependency.name}, {path.name for path in scan.iterdir()})

    def test_verification_pins_repository_workflow_and_immutable_source(self):
        with patch.object(a, "run") as command:
            a.attest_verify(Path("fixture.json"), "release-build.yml", "a" * 40)
        args = list(map(str, command.call_args.args[0]))
        self.assertNotIn("--signer-repo", args)
        for flag, expected in (("--repo", "microsoft/brewlet"),
                               ("--signer-workflow", "microsoft/brewlet/.github/workflows/release-build.yml"),
                               ("--source-digest", "a" * 40), ("--signer-digest", "a" * 40)):
            self.assertEqual(expected, args[args.index(flag) + 1])
        self.assertIn("--deny-self-hosted-runners", args)

    def test_synthetic_receipts_cannot_omit_or_relabel_bound_evidence(self):
        with tempfile.TemporaryDirectory() as temp:
            root = Path(temp)
            (root / "candidate.json").write_text("synthetic fixture")
            document = {"candidate": {"checkout": "a" * 40}}
            value = {"schemaVersion": 1, "candidate": document["candidate"],
                     "candidateSHA256": r.sha((root / "candidate.json").read_bytes()),
                     "scenario": "cli", "platform": "linux/arm64", "outcome": "passed",
                     "assertions": [{"name": name, "outcome": "passed"} for name in
                                    ("native-cli-identity", "native-cli-conformance")]}
            self.assertEqual([], a.evidence_errors(value, root, document, "cli", "linux/arm64"))
            for key, mutation in (("candidate", {}), ("candidateSHA256", "b" * 64),
                                  ("scenario", "transition"), ("platform", "linux/amd64"),
                                  ("outcome", "skipped"), ("assertions", []),
                                  ("interventions", ["manual repair"])):
                bad = {**value, key: mutation}
                with self.subTest(key=key):
                    self.assertTrue(a.evidence_errors(bad, root, document, "cli", "linux/arm64"))

    def test_missing_policy_blocks_before_any_publishing_surface(self):
        config = r.policy()
        stable = copy.deepcopy(config)
        stable["version"] = "1.0.0"
        unsigned = copy.deepcopy(config)
        unsigned["publicationPolicy"]["mavenSigningFingerprint"] = None
        with patch.object(a, "validate_inventory", return_value={"candidate": {"checkout": "a" * 40}}), \
                patch.object(a, "verify_sboms"), patch.object(a, "attest_verify"), \
                tempfile.TemporaryDirectory() as temp:
            path = Path(temp)
            (path / "candidate.json").write_text("{}")
            (path / "sboms").mkdir()
            (path / "sboms/index.json").write_text("{}")
            with patch.object(a, "policy", return_value=stable), \
                    self.assertRaisesRegex(ValueError, "legal/container policy"):
                a.publication_ready(path)
            with patch.object(a, "policy", return_value=unsigned), \
                    self.assertRaisesRegex(ValueError, "signing fingerprint"):
                a.publication_ready(path)
            with self.assertRaises(OSError):
                a.publication_ready(path)

    def test_beta_publication_requires_attested_native_cli_receipts_only(self):
        document = {"candidate": {"checkout": "a" * 40}}
        with patch.object(a, "validate_inventory", return_value=document), \
                patch.object(a, "verify_sboms"), patch.object(a, "attest_verify") as verified, \
                patch.object(a, "read_json", return_value={}), \
                patch.object(a, "evidence_errors", return_value=[]), \
                tempfile.TemporaryDirectory() as temp:
            path = Path(temp)
            self.assertIs(document, a.publication_ready(path))
        workflows = [call.args[1] for call in verified.call_args_list]
        self.assertEqual(["release-build.yml"] * (2 + len(r.policy()["cliTargets"])), workflows)


class PublicationTests(unittest.TestCase):
    def test_exact_version_tag_push_context_is_required(self):
        import os
        config = r.policy()
        environment = {"GITHUB_REPOSITORY": "microsoft/brewlet", "GITHUB_EVENT_NAME": "push",
                       "GITHUB_REF": "refs/tags/v" + config["version"], "GITHUB_SHA": "a" * 40}
        with patch.dict(os.environ, environment), \
                patch.object(p, "publication_ready", return_value={"candidate": {"checkout": "a" * 40}}), \
                patch.object(p, "run", return_value="a" * 40):
            p.preflight(Path("synthetic"))
            for key, value in (("GITHUB_REPOSITORY", "fork/brewlet"), ("GITHUB_EVENT_NAME", "workflow_dispatch"),
                               ("GITHUB_REF", "refs/heads/main"), ("GITHUB_REF", "refs/tags/v9.9.9")):
                with self.subTest(key=key, value=value), patch.dict(os.environ, {key: value}), \
                        self.assertRaisesRegex(ValueError, "release tag push"):
                    p.preflight(Path("synthetic"))
            with patch.object(p, "run", return_value="b" * 40), self.assertRaisesRegex(ValueError, "exact candidate"):
                p.preflight(Path("synthetic"))

    def test_beta_releases_are_published_as_latest(self):
        import os
        def command_result(args, *rest, **kwargs):
            if list(map(str, args[:3])) == ["ghx", "release", "view"] and "isPrerelease" in args:
                raise p.subprocess.CalledProcessError(1, args)
            return '{"assets": []}'
        with patch.object(p, "validate_inventory", return_value={"files": []}), \
                patch.object(p, "run", side_effect=command_result) as command, \
                tempfile.TemporaryDirectory() as temp:
            output = Path(temp)
            for directory in ("sboms", "evidence", "signatures", "attestations"):
                (output / directory).mkdir()
            for name in ("candidate.json", "checksums.txt", "published.json"):
                (output / name).write_text("synthetic")
            p.publish_release(output)
        calls = [list(map(str, call.args[0])) for call in command.call_args_list]
        create = next(call for call in calls if call[:3] == ["ghx", "release", "create"])
        edit = next(call for call in calls if call[:3] == ["ghx", "release", "edit"])
        for args in (create, edit):
            self.assertIn("--prerelease=false", args)
            self.assertIn("--latest", args)
        self.assertIn("--generate-notes", create)
        self.assertIn("not stable", create[create.index("--notes") + 1])
        with patch.object(p, "validate_inventory", return_value={"files": []}), \
                patch.object(p, "run", return_value='{"isPrerelease": true, "assets": []}'), \
                tempfile.TemporaryDirectory() as temp, \
                self.assertRaisesRegex(ValueError, "different channel"):
            p.publish_release(Path(temp))

    def test_release_notes_flag_betas_as_unstable_and_explain_the_0_8_0_pivot(self):
        notes = p.release_notes("0.8.0", True)
        for expected in ("language-agnostic", "brewlet-0.x-java", "docs/legacy-comparison.md",
                         "not stable", "Brewlet 1.0.0"):
            self.assertIn(expected, notes)
        with tempfile.TemporaryDirectory() as temp:
            self.assertIn("not stable", p.release_notes("0.9.0", True, Path(temp)))
            self.assertNotIn("not stable", p.release_notes("1.0.0", False, Path(temp)))

    def test_a_conflicting_image_version_is_never_overwritten(self):
        import os
        document = {"images": {name: {"digest": "sha256:" + "a" * 64} for name in r.policy()["images"]}}
        with patch.dict(os.environ, {"GITHUB_ACTOR": "fixture", "GH_TOKEN": "synthetic-not-a-credential"}), \
                patch.object(p.subprocess, "run"), \
                patch.object(p, "registry_digest", return_value="sha256:" + "b" * 64), \
                patch.object(p, "run") as transfer, \
                self.assertRaisesRegex(ValueError, "overwrite different"):
            p.publish_images(Path("synthetic"), document)
        transfer.assert_not_called()

    def test_image_copy_preserves_qualified_digest(self):
        digest = "sha256:" + "a" * 64
        chart_digest = "sha256:" + "b" * 64
        config = {"version": "1.2.3", "images": {"node": "ghcr.io/example/node"},
                  "chart": "ghcr.io/example/charts/brewlet"}
        document = {"images": {"node": {"digest": digest}}}
        with tempfile.TemporaryDirectory() as temp:
            output = Path(temp)
            chart = output / "brewlet-1.2.3.tgz"
            chart.write_bytes(b"chart")
            (output / "candidate.json").write_bytes(b"candidate")

            def command(args):
                if args[:2] == ["helm", "pull"]:
                    (Path(args[-1]) / chart.name).write_bytes(chart.read_bytes())
                return ""

            with patch.dict(os.environ, {"GITHUB_ACTOR": "fixture", "GH_TOKEN": "synthetic-not-a-credential",
                                        "GITHUB_OUTPUT": str(output / "outputs")}), \
                    patch.object(p, "policy", return_value=config), \
                    patch.object(p.subprocess, "run"), \
                    patch.object(p, "registry_digest", side_effect=[None, digest, None, chart_digest]), \
                    patch.object(p, "run", side_effect=command) as transfer:
                p.publish_images(output, document)

            transfer.assert_any_call(["oras", "cp", "--from-oci-layout",
                                      str(output / "image-node") + "@" + digest,
                                      "ghcr.io/example/node:1.2.3"])
            self.assertEqual(document["images"], json.loads((output / "published.json").read_text())["images"])
            self.assertIn("node_digest=" + digest, (output / "outputs").read_text())

    def test_tool_integrity_failure_does_not_install_or_execute(self):
        with tempfile.TemporaryDirectory() as temp, patch.object(tools.platform, "system", return_value="Linux"), \
                patch.object(tools.platform, "machine", return_value="x86_64"), \
                patch.object(tools.urllib.request, "urlopen", return_value=io.BytesIO(b"tampered-tool")), \
                self.assertRaisesRegex(ValueError, "checksum mismatch"):
            destination = Path(temp) / "tools"
            tools.install("syft", destination)
        self.assertFalse(destination.exists())


if __name__ == "__main__":
    unittest.main()
