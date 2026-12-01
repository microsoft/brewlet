"""Real-node read-only runtime and mount-policy enforcement, including admission bypass."""

import copy
import json

from harness import Failure, IDS, require


PROBE = r"""
import errno, json, os, stat
assert os.getuid() != 0 and os.getgid() != 0
assert stat.S_IMODE(os.stat('/tmp').st_mode) == 0o1777
denied = {}
for directory in ('/tmp', '/app'):
    try:
        with open(directory + '/brewlet-filesystem-probe', 'w') as target:
            target.write('must not succeed')
    except OSError as error:
        assert error.errno == errno.EROFS, (directory, error.errno)
        denied[directory] = error.errno
    else:
        raise AssertionError('runtime/application filesystem was writable')
with open('/app/new-volume-target/writable', 'w') as target:
    target.write('explicit volume')
print(json.dumps({'uid': os.getuid(), 'gid': os.getgid(), 'denied': denied,
                  'volume': open('/app/new-volume-target/writable').read()}), flush=True)
"""


def initial_output(h, name, argv):
    lines = h.kubectl("logs", "-n", h.namespace, name).stdout.splitlines()
    prefix = "brewlet-runtime-entrypoint argv="
    require(len(lines) == 2 and lines[0].startswith(prefix),
            "unexpected runtime ENTRYPOINT or probe output for " + name + ": " + repr(lines))
    try:
        observed = json.loads(lines[0][len(prefix):])
    except json.JSONDecodeError as error:
        raise Failure("invalid runtime ENTRYPOINT diagnostic for " + name) from error
    require(observed == argv, "unexpected runtime ENTRYPOINT argv for " + name + ": " + repr(observed))
    return lines[1]


def execute(h):
    require("python" in h.languages, "filesystem proof requires the explicit Python fixture")
    def delete(name):
        h.delete("pod", name, h.namespace)
        h.wait("filesystem Pod deletion: " + name,
               lambda: h.get("pod", name, h.namespace, absent=True) is None)

    executable = h.executable("python")
    pod = h.pod("filesystem-initial", "python")
    container = pod["spec"]["containers"][0]
    initial_args = ["-c", PROBE]
    container.update(args=initial_args)
    container.pop("readinessProbe", None)
    pod["spec"]["restartPolicy"] = "Never"
    h.apply(pod)
    h.wait("initial process proves runtime/app EROFS and writable explicit volume",
           lambda: h.get("pod", "filesystem-initial", h.namespace).get("status", {}).get("phase") == "Succeeded")
    initial = json.loads(initial_output(h, "filesystem-initial", executable + initial_args))
    h.apply(h.pod("filesystem-exec", "python"))
    h.wait("filesystem Exec fixture ready", lambda: h.ready("filesystem-exec"))
    executed = json.loads(h.exec("filesystem-exec", [*executable, "-c", PROBE]).stdout)
    require(initial == executed and initial["volume"] == "explicit volume",
            "initial/Exec filesystem or identity behavior differs")
    h.record("runtime world-writable /tmp and packaged /app reject writes; explicit volume works in initial and Exec",
             {"initial": initial, "exec": executed}, ["FS-01", "FS-03"])
    for name in ("filesystem-initial", "filesystem-exec"):
        delete(name)

    temporary = h.pod("filesystem-temp", "python")
    temporary["spec"]["volumes"].append({"name": "tmp", "emptyDir": {"sizeLimit": "32Mi"}})
    container = temporary["spec"]["containers"][0]
    container["volumeMounts"].append({"name": "tmp", "mountPath": "/tmp"})
    temporary_args = ["-c",
        "from pathlib import Path; p=Path('/tmp/permitted'); p.write_text('explicit temporary volume'); "
        "print(p.read_text(), flush=True)"]
    container.update(args=temporary_args)
    container.pop("readinessProbe", None)
    temporary["spec"]["restartPolicy"] = "Never"
    h.apply(temporary)
    h.wait("platform-approved temporary volume is writable", lambda:
           h.get("pod", "filesystem-temp", h.namespace).get("status", {}).get("phase") == "Succeeded")
    require(initial_output(h, "filesystem-temp", executable + temporary_args) ==
            "explicit temporary volume", "approved temporary mount did not work")
    delete("filesystem-temp")
    h.record("nonempty platform mount policy permits explicit bounded /tmp storage",
             {"volumeMountPaths": ["/tmp"], "sizeLimit": "32Mi"}, ["FS-02", "FS-03"])

    cases = []
    writable = h.pod("filesystem-writable", "python", bound=True)
    writable["spec"]["containers"][0]["securityContext"]["readOnlyRootFilesystem"] = False
    cases.append((writable, "ReadOnlyRootRequired"))
    for read_only in (False, True):
        pod = h.pod("filesystem-mount-" + str(read_only).lower(), "python", bound=True)
        pod["spec"]["containers"][0]["volumeMounts"] = [
            {"name": "data", "mountPath": "/usr/lib", "readOnly": read_only}]
        cases.append((pod, "RuntimeMountNotAllowed"))
    for pod, reason in cases:
        result = h.kubectl("create", "--dry-run=server", "-f", "-", input=json.dumps(pod), check=False)
        require(result.returncode != 0 and reason in result.stderr,
                "admission accepted the prohibited filesystem configuration")
    omitted = h.pod("filesystem-default", "python")
    omitted["spec"]["containers"][0]["securityContext"].pop("readOnlyRootFilesystem")
    admitted = json.loads(h.kubectl("create", "--dry-run=server", "-f", "-", "-o", "json",
                                   input=json.dumps(omitted)).stdout)
    require(admitted["spec"]["containers"][0]["securityContext"]["readOnlyRootFilesystem"] is True,
            "admission did not default the required read-only root")
    h.record("admission defaults immutable roots and rejects writable roots plus read-only/read-write runtime overlays",
             {"denied": [reason for _, reason in cases]}, ["FS-01", "FS-02"])

    pin = h.runtime_image_pin("python")
    h.bypass_admission()
    try:
        for pod, reason in cases:
            pod = copy.deepcopy(pod)
            pod["metadata"]["annotations"]["runtime-generation.brewlet.sh/" + IDS["python"]] = json.dumps(pin)
            h.apply(pod)
            h.no_start(pod["metadata"]["name"], reason)
        h.record("shim independently refuses writable roots and runtime overlays when mutation is bypassed",
                 {"denied": [reason for _, reason in cases], "pin": pin}, ["FS-01", "FS-02"])
    finally:
        h.restore_admission()
