"""Exercise the published tutorial's resource names and registry readiness."""

import importlib.util
import os
from pathlib import Path
import re
import socket
import struct
import subprocess
import tempfile
import threading
import unittest


SPEC = importlib.util.spec_from_file_location(
    "tutorial_check", Path(__file__).with_name("tutorial_check.py"))
TUTORIAL = importlib.util.module_from_spec(SPEC)
SPEC.loader.exec_module(TUTORIAL)


class TutorialTests(unittest.TestCase):
    def setUp(self):
        self.temp = tempfile.TemporaryDirectory()
        self.addCleanup(self.temp.cleanup)
        self.root = Path(self.temp.name)
        self.bin = self.root / "bin"
        self.bin.mkdir()
        self.calls = self.root / "calls"
        self.hosts = self.root / "hosts.toml"
        self.env = {
            **os.environ,
            "PATH": f"{self.bin}{os.pathsep}{os.environ['PATH']}",
            "TMPDIR": str(self.root),
            "CALLS": str(self.calls),
            "HOSTS": str(self.hosts),
            "NO_PROXY": "*",
            "no_proxy": "*",
        }
        self.command("docker", """\
echo "docker $*" >> "$CALLS"
case "$1" in
  info) echo arm64 ;;
  run) if [ "${RUN_FAIL:-0}" = 1 ]; then exit 1; fi; echo owned-registry-id ;;
  port) echo "127.0.0.1:$PORT" ;;
  logs) echo "registry fixture log" ;;
  exec) if [ "$2" = -i ]; then cat > "$HOSTS"; fi ;;
esac
""")
        self.command("kind", """\
echo "kind $*" >> "$CALLS"
case "$1" in
  create) cat >/dev/null; if [ "${CREATE_FAIL:-0}" = 1 ]; then exit 1; fi ;;
  get) echo "$4-control-plane" ;;
esac
""")
        self.command("sleep", "exit 0\n")
        self.command("kubectl", "exit 0\n")
        self.command("helm", "exit 0\n")
        self.blocks = {
            block.splitlines()[0].removeprefix("# tutorial-step: "): block
            for block in TUTORIAL.steps()
        }

    def command(self, name, script):
        path = self.bin / name
        path.write_text("#!/bin/sh\n" + script)
        path.chmod(0o755)

    def shell(self, script, *, errexit=True):
        args = ["bash", "-o", "pipefail"]
        if errexit:
            args.append("-eu")
        return subprocess.run(args, input=script, text=True, capture_output=True,
                              env=self.env, timeout=30)

    def server(self, replies):
        listener = socket.socket()
        listener.bind(("127.0.0.1", 0))
        listener.listen()
        listener.settimeout(0.1)
        self.env["PORT"] = str(listener.getsockname()[1])
        stop = threading.Event()
        observed = []

        def serve():
            while not stop.is_set() and len(observed) < len(replies):
                try:
                    conn, _ = listener.accept()
                except socket.timeout:
                    continue
                with conn:
                    reply = replies[len(observed)]
                    observed.append(reply)
                    # Reset during receive, not during a send that curl may retry.
                    conn.recv(4096)
                    if reply == "reset":
                        conn.setsockopt(socket.SOL_SOCKET, socket.SO_LINGER,
                                        struct.pack("ii", 1, 0))
                    else:
                        response = f"HTTP/1.1 {reply} fixture\r\nContent-Length: 2\r\nConnection: close\r\n\r\n{{}}"
                        conn.sendall(response.encode())

        thread = threading.Thread(target=serve)
        thread.start()

        def close():
            stop.set()
            thread.join(timeout=3)
            listener.close()

        self.addCleanup(close)
        return observed

    def registry(self, *, errexit=True):
        return self.shell(
            'ARCH=arm64\nCLUSTER=brewlet-test123\nREGISTRY_NAME="$CLUSTER-registry"\n'
            + self.blocks["registry"], errexit=errexit)

    def test_reset_then_success_configures_the_named_registry(self):
        observed = self.server(["reset", 200])
        result = self.registry()
        self.assertEqual(0, result.returncode, result.stderr)
        self.assertEqual(["reset", 200], observed)
        self.assertIn("kind get nodes --name brewlet-test123", self.calls.read_text())
        self.assertIn('http://brewlet-test123-registry:5000', self.hosts.read_text())

    def test_persistent_failure_is_bounded_and_reports_registry_logs(self):
        for reply, diagnostic in (("reset", "curl exit 56"), (503, "HTTP 503")):
            with self.subTest(reply=reply):
                observed = self.server([reply] * 11)
                result = self.registry()
                self.assertNotEqual(0, result.returncode)
                self.assertEqual(11, len(observed))
                self.assertIn("after 11 attempt(s)", result.stderr)
                self.assertIn(diagnostic, result.stderr)
                self.assertIn("registry fixture log", result.stderr)
                self.assertNotIn("docker exec", self.calls.read_text())

    def test_permanent_http_error_stops_without_retry_even_in_interactive_shell(self):
        for status in (401, 302):
            with self.subTest(status=status):
                observed = self.server([status])
                result = self.registry(errexit=False)
                self.assertNotEqual(0, result.returncode)
                self.assertEqual([status], observed)
                self.assertIn(f"HTTP {status}", result.stderr)
                self.assertNotIn("docker exec", self.calls.read_text())

    def test_runs_use_distinct_names_and_clean_up_owned_resources(self):
        script = (self.blocks["setup"] + "\n" + self.blocks["create cluster"]
                  + '\nprintf "cluster=%s registry=%s\\n" "$CLUSTER" "$REGISTRY_NAME"\n'
                  + 'REGISTRY_ID=owned-registry-id\n' + self.blocks["cleanup"])
        first = self.shell(script)
        self.assertEqual(0, first.returncode, first.stderr)
        second = self.shell(script)
        self.assertEqual(0, second.returncode, second.stderr)
        names = [re.search(r"cluster=(brewlet-[a-z0-9]+) registry=(\S+)", output.stdout)
                 for output in (first, second)]
        self.assertTrue(all(names))
        self.assertNotEqual(names[0][1], names[1][1])
        calls = self.calls.read_text()
        for match in names:
            cluster, registry = match.groups()
            self.assertEqual(cluster + "-registry", registry)
            self.assertIn(f"kind create cluster --name {cluster}", calls)
            self.assertIn(f"kind delete cluster --name {cluster}", calls)
        self.assertEqual(2, calls.count("docker rm -f owned-registry-id"))

    def test_application_checks_use_the_run_control_plane(self):
        script = ('CLUSTER=brewlet-test123\nAPP=example\n'
                  + "\n".join(self.blocks[name] for name in
                              ("application", "old-pod", "replacement")))
        result = self.shell(script)
        self.assertEqual(0, result.returncode, result.stderr)
        self.assertEqual(3, self.calls.read_text().count(
            "docker exec brewlet-test123-control-plane curl"))

    def test_failed_creation_does_not_remove_existing_named_resources(self):
        self.env["CREATE_FAIL"] = "1"
        self.env["RUN_FAIL"] = "1"
        script = (self.blocks["setup"] + "\nif\n" + self.blocks["create cluster"]
                  + "\nthen exit 90; fi\nif\n" + self.blocks["registry"]
                  + "\nthen exit 91; fi\n" + self.blocks["cleanup"])
        result = self.shell(script)
        self.assertEqual(0, result.returncode, result.stderr)
        calls = self.calls.read_text()
        self.assertNotIn("kind delete cluster", calls)
        self.assertNotIn("docker rm", calls)


if __name__ == "__main__":
    unittest.main()
