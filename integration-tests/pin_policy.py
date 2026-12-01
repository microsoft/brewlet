#!/usr/bin/env python3
"""Exercise the installed revision-pin policy against a real API server.

Requires Brewlet admission installed and permission to impersonate its service
account. Creates only an invocation-owned namespace and deletes it on exit.
This tests API enforcement, not node execution.
"""

import argparse
import json
import subprocess
import uuid


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--kubeconfig", required=True)
    parser.add_argument("--admission-namespace", default="brewlet")
    args = parser.parse_args()
    namespace = "pin-policy-" + uuid.uuid4().hex[:8]
    base = ["kubectl", "--kubeconfig", args.kubeconfig]
    admission = f"system:serviceaccount:{args.admission_namespace}:brewlet-admission"
    pin = "runtime-generation.brewlet.sh/python-3"
    owner = "runtime-owner.brewlet.sh/python-3"
    value = json.dumps({"id": "python-3", "inventoryUID": "epoch", "generation": 1,
                        "digest": "sha256:" + "a" * 64}, separators=(",", ":"))

    def run(arguments, document=None, as_admission=False, denied=False, native_immutable=False):
        command = base + (["--as", admission] if as_admission else []) + arguments
        result = subprocess.run(command, input=json.dumps(document) if document is not None else None,
                                text=True, capture_output=True)
        if denied:
            assert result.returncode != 0, f"forbidden operation succeeded: {command}"
            expected = "field is immutable" if native_immutable else "ValidatingAdmissionPolicy"
            assert expected in result.stderr, result.stderr
        else:
            assert result.returncode == 0, f"{command}\n{result.stderr}"
        return result.stdout

    def patch(resource, document, **options):
        return run(["-n", namespace, "patch", resource, "revision", "--type=merge",
                    "-p", json.dumps(document)], **options)

    run(["create", "namespace", namespace])
    try:
        for resource, api, kind, body in [
            ("replicaset", "apps/v1", "ReplicaSet",
             {"spec": {"replicas": 0, "selector": {"matchLabels": {"app": "fixture"}},
                       "template": {"metadata": {"labels": {"app": "fixture"}},
                                    "spec": {"containers": [{"name": "app", "image": "busybox:1.37"}]}}}}),
            ("controllerrevision", "apps/v1", "ControllerRevision",
             {"revision": 1, "data": {"template": {"image": "original"}}}),
            ("job", "batch/v1", "Job",
             {"spec": {"suspend": True, "template": {"spec": {"restartPolicy": "Never",
                       "containers": [{"name": "app", "image": "busybox:1.37"}]}}}}),
        ]:
            obj = {"apiVersion": api, "kind": kind, "metadata": {
                "name": "revision", "namespace": namespace, "labels": {"app": "fixture"}}, **body}
            live = json.loads(run(["create", "-f", "-", "-o", "json"], obj))
            uid = live["metadata"]["uid"]
            annotations = {pin: value, owner: uid}
            patch(resource, {"metadata": {"annotations": annotations}}, as_admission=True)
            for identity in [False, True]:
                for change in [{pin: value + " "}, {pin: None}, {owner: "forged"}, {owner: None}]:
                    patch(resource, {"metadata": {"annotations": change}},
                          as_admission=identity, denied=True)
            for change in [
                {"metadata": {"annotations": {"example.com/other": "changed"}}},
                {"metadata": {"labels": {"changed": "true"}}},
            ]:
                patch(resource, change, as_admission=True, denied=True)
            if resource == "replicaset":
                patch(resource, {"spec": {"replicas": 1}}, as_admission=True, denied=True)
                patch(resource, {"spec": {"template": {"spec": {"containers": [
                    {"name": "app", "image": "busybox:latest"}]}}}}, as_admission=True, denied=True)
                # Adoption is allowed for the controller, but its immutable pin
                # cannot be retargeted while admission rebinds ownership.
                controller = json.loads(run(["create", "-f", "-", "-o", "json"], {
                    "apiVersion": "apps/v1", "kind": "Deployment",
                    "metadata": {"name": "new-controller", "namespace": namespace},
                    "spec": body["spec"]}))
                new_uid = controller["metadata"]["uid"]
                patch(resource, {"metadata": {"ownerReferences": [{
                    "apiVersion": "apps/v1", "kind": "Deployment", "name": "new-controller",
                    "uid": new_uid, "controller": True}]}})
                current = json.loads(run(["-n", namespace, "get", resource, "revision", "-o", "json"]))
                assert current["metadata"].get("ownerReferences", [])[0]["uid"] == new_uid, current
                patch(resource, {"metadata": {"annotations": {owner: new_uid}}}, as_admission=True)
                adopted = json.loads(run(["-n", namespace, "get", resource, "revision", "-o", "json"]))
                assert adopted["metadata"]["annotations"][pin] == value
            elif resource == "controllerrevision":
                patch(resource, {"data": {"template": {"image": "changed"}}},
                      as_admission=True, denied=True, native_immutable=True)
                patch(resource, {"revision": 2}, as_admission=True, denied=True)
            patch(resource, {"metadata": {"annotations": {"example.com/other": "allowed"}}})
            run(["-n", namespace, "delete", resource, "revision", "--wait=false"])
            print(f"PASS {kind}: pin creation, immutable pin, owner binding, content isolation", flush=True)

        deployment = {"apiVersion": "apps/v1", "kind": "Deployment", "metadata": {
            "name": "rollback", "namespace": namespace, "annotations": {pin: value, owner: "copied"}},
            "spec": {"replicas": 0, "selector": {"matchLabels": {"app": "rollback"}},
                     "template": {"metadata": {"labels": {"app": "rollback"}},
                                  "spec": {"containers": [{"name": "app", "image": "busybox:1.37"}]}}}}
        for operation in ["create", "patch"]:
            if operation == "create":
                admitted = json.loads(run(["create", "-f", "-", "-o", "json"], deployment))
            else:
                admitted = json.loads(run(["-n", namespace, "patch", "deployment", "rollback",
                                          "--type=merge", "-p", json.dumps({
                                              "metadata": {"annotations": {pin: value, owner: "copied"}}
                                          }), "-o", "json"]))
            assert pin not in admitted["metadata"].get("annotations", {})
            assert owner not in admitted["metadata"].get("annotations", {})
        print("PASS Deployment: copied pin and owner metadata stripped on CREATE and UPDATE", flush=True)
    finally:
        run(["delete", "namespace", namespace, "--wait=false"])


if __name__ == "__main__":
    main()
