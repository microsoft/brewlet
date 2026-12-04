#!/usr/bin/env python3
"""Offline safeguards only: no Docker, kubectl, Helm, network, or cluster."""

import copy
from datetime import datetime, timezone
import importlib
import json
from pathlib import Path
import shutil
import subprocess
import sys
import tempfile
from types import SimpleNamespace
import unittest
from unittest.mock import Mock, patch

import control_edges as ce


RUN = "012345abcdef"
UID = "owned-workload-uid"
EPOCH = "current-inventory-uid"
RID = "control-" + RUN + "-a"
NS = "brewlet-v2-" + RUN + "-control"
NOW = datetime(2026, 10, 16, 18, 0, 0, tzinfo=timezone.utc).timestamp()


def meta(name, uid, namespace=None):
    value = {"name": name, "uid": uid, "resourceVersion": "37", "generation": 2,
             "labels": {ce.OWNER: RUN}}
    if namespace:
        value["namespace"] = namespace
    return value


def image():
    return {"apiVersion": ce.API, "kind": "RuntimeImage", "metadata": meta(RID, EPOCH),
            "status": {"generation": 2, "digest": "sha256:" + "d" * 64, "rotationCompletedAt": "2026-10-16T17:59:00Z",
                       "restarts": {"workloads": []}}}


def workload(kind="Deployment"):
    value = {"apiVersion": "apps/v1", "kind": kind, "metadata": meta("work", UID, NS),
             "spec": {"replicas": 1, "selector": {"matchLabels": {ce.CASE: "work"}},
                      "template": {"metadata": {"annotations": {
                          ce.RUNTIME + "app": RID,
                          ce.ROLLOUT + RID: json.dumps(ce.rollout_for(image()))}}}},
             "status": {"observedGeneration": 2}}
    if kind == "Deployment":
        value["status"].update(replicas=1, updatedReplicas=1, readyReplicas=1, availableReplicas=1)
    elif kind == "StatefulSet":
        value["status"].update(updatedReplicas=1, readyReplicas=1,
                               currentRevision="current", updateRevision="current")
    else:
        value["status"].update(desiredNumberScheduled=1, updatedNumberScheduled=1,
                               numberAvailable=1, numberReady=1, numberUnavailable=0)
    return value


def pod(uid="new-pod", kind="ReplicaSet", owner="rs-owned", *, ready=True):
    value = {"kind": "Pod", "metadata": meta("pod", uid, NS),
             "spec": {"nodeName": "real-owned-node"},
             "status": {"phase": "Running",
                        "conditions": [{"type": "Ready", "status": "True" if ready else "False"}],
                        "containerStatuses": [{"containerID": "containerd://" + uid,
                                               "restartCount": 0, "state": {"running": {}}}]}}
    value["metadata"]["annotations"] = {
        ce.RUNTIME + "app": RID,
        ce.ROLLOUT + RID: json.dumps(ce.rollout_for(image())),
        ce.PIN + RID: json.dumps(ce.pin_for(image())),
    }
    value["metadata"]["ownerReferences"] = [{"kind": kind, "uid": owner, "controller": True}]
    return value


def row(phase="Complete", reason=None, **kwargs):
    value = {"kind": "Deployment", "namespace": NS, "name": "work", "uid": UID,
             "inventoryUID": EPOCH, "generation": 2, "phase": phase,
             "reason": reason or "Restart" + phase, "patched": True,
             "startedAt": "2026-10-16T17:59:50Z"}
    value.update(kwargs)
    return value


def fake_harness():
    return SimpleNamespace(
        cluster="brewlet-v2-" + RUN, run_id=RUN, namespace="base-workloads",
        control_namespace="brewlet-v2-" + RUN + "-system", node="real-owned-node",
        node_uid="real-host-uid", kubeconfig=Path("/private/kubeconfig"),
        context="kind-brewlet-v2-" + RUN, owned={}, result={"controlAcceptance": {}},
        run=Mock(), get=Mock(), kubectl=Mock(),
        save=Mock(), apply=Mock(), work=Path(__file__).parent / ("run-offline-" + RUN),
        runtime_images={"python": {"before": "registry/runtime@sha256:" + "a" * 64,
                                   "after": "registry/runtime@sha256:" + "b" * 64}},
        app_images={"python": "registry/app@sha256:" + "c" * 64})


class EagerReadinessTests(unittest.TestCase):
    def snapshot(self):
        node = {"metadata": {"uid": "node", "labels": {
            "brewlet.sh/owner-uid": "profile", "brewlet.sh/owner-node-uid": "node",
            "brewlet.sh/runtime": "ready"}},
            "spec": {"taints": [{"key": ce.FENCE, "value": "provisioning", "effect": "NoSchedule"}]}}
        profile = {"metadata": {"uid": "profile", "generation": 2}, "status": {
            "provisioningGeneration": 2, "conditions": [
                {"type": "Ready", "status": "False", "observedGeneration": 2}]}}
        image = {"metadata": {"name": "bad", "uid": "inventory"},
                 "status": {"generation": 1, "digest": "sha256:" + "a" * 64}}
        authorization = {"id": "bad", "inventoryUID": "inventory", "generation": 1,
                         "digest": image["status"]["digest"], "profileUID": "profile",
                         "profileGeneration": 2, "install": "Eager", "state": "failed", "revoked": False}
        return node, profile, image, authorization

    def test_failure_evidence_requires_actual_failed_current_owner_and_fence(self):
        node, profile, image, auth = self.snapshot()
        self.assertEqual(ce.eager_failure_evidence(node, profile, image, auth)["state"], "failed")
        withdrawn = copy.deepcopy(node)
        withdrawn["spec"]["taints"] = []
        withdrawn["metadata"]["labels"].pop("brewlet.sh/runtime")
        self.assertFalse(ce.eager_failure_evidence(withdrawn, profile, image, auth)["startupFenced"])
        for change in ({"install": "OnDemand"}, {"state": "ready"}, {"revoked": True},
                       {"inventoryUID": "foreign"}, {"profileUID": "foreign"}, {"digest": "wrong"}):
            with self.subTest(change=change), self.assertRaises(ce.Failure):
                ce.eager_failure_evidence(node, profile, image, {**auth, **change})
        for change in ("claim", "node-claim", "fence", "label", "ready"):
            n, p = copy.deepcopy(node), copy.deepcopy(profile)
            if change == "claim":
                n["metadata"]["labels"]["brewlet.sh/owner-uid"] = "foreign"
            elif change == "node-claim":
                n["metadata"]["labels"]["brewlet.sh/owner-node-uid"] = "replacement"
            elif change == "fence":
                n["spec"]["taints"] = []
            elif change == "label":
                n["metadata"]["labels"]["brewlet.sh/runtime.bad"] = "ready"
            else:
                p["status"]["conditions"][0]["status"] = "True"
            with self.subTest(change=change), self.assertRaises(ce.Failure):
                ce.eager_failure_evidence(n, p, image, auth)

    def test_pending_install_and_uncommitted_generation_are_not_failure_proof(self):
        node, profile, image, auth = self.snapshot()
        self.assertFalse(ce.eager_failure_evidence(node, profile, image, {**auth, "state": "installing"}))
        self.assertFalse(ce.eager_failure_evidence(node, profile, image, {**auth, "profileGeneration": 1}))
        profile["status"]["provisioningGeneration"] = 1
        self.assertFalse(ce.eager_failure_evidence(node, profile, image, auth))


class IsolationTests(unittest.TestCase):
    def test_control_entry_requires_every_selected_language_not_an_implicit_four(self):
        h = fake_harness()
        h.languages = tuple(ce.IDS)
        h.initial = {"python": {}}
        with patch.object(ce, "ControlEdges") as constructor:
            with self.assertRaisesRegex(ce.Failure, "selected application execution"):
                ce.execute(h)
            constructor.assert_not_called()
        for selected in (("python",), tuple(ce.IDS)):
            h.languages = selected
            h.initial = {language: {} for language in selected}
            with self.subTest(selected=selected), \
                    patch.object(ce, "ControlEdges", side_effect=RuntimeError("entry guard passed")):
                with self.assertRaisesRegex(RuntimeError, "entry guard passed"):
                    ce.execute(h)

    def test_import_has_no_external_side_effect(self):
        with patch("subprocess.Popen", side_effect=AssertionError("external process")), \
                patch("subprocess.run", side_effect=AssertionError("external process")), \
                patch("pathlib.Path.mkdir", side_effect=AssertionError("file mutation")):
            importlib.reload(ce)

    def test_dedicated_ids_and_namespace(self):
        h = fake_harness()
        control = ce.ControlEdges(h)
        self.assertEqual(control.namespace, NS)
        self.assertEqual(len(set(control.ids)), 2)
        self.assertFalse(set(control.ids).intersection(ce.IDS.values()))
        self.assertNotIn(control.namespace, (h.namespace, h.control_namespace))
        h.run.assert_not_called()
        h.kubectl.assert_not_called()

    def test_reject_namespace_collision(self):
        h = fake_harness()
        h.namespace = NS
        with self.assertRaises(ce.Failure):
            ce.ControlEdges(h)

    def test_apply_rejects_base_namespace(self):
        h = fake_harness()
        obj = workload()
        obj["metadata"]["namespace"] = h.namespace
        with self.assertRaises(ce.Failure):
            ce.ControlEdges(h).apply_workload(obj)
        h.apply.assert_not_called()

    def test_patch_uses_live_uid_and_resource_version(self):
        h = fake_harness()
        h.kubectl.return_value = subprocess.CompletedProcess([], 0, "patched", "")
        obj = workload()
        h.get.return_value = obj
        c = ce.ControlEdges(h)
        c.workloads["work"] = obj
        original = {"spec": {"paused": True}}
        c.patch_workload("work", original)
        args = h.kubectl.call_args.args
        body = json.loads(args[-1])
        self.assertEqual(body["metadata"], {"uid": UID, "resourceVersion": "37"})
        self.assertEqual(original, {"spec": {"paused": True}})

    def test_patch_retries_only_status_churn_with_fresh_resource_version(self):
        h = fake_harness()
        original, fresh = workload(), workload()
        fresh["metadata"]["resourceVersion"] = "38"
        fresh["status"]["observedGeneration"] = 3
        h.get.side_effect = [original, fresh]
        h.kubectl.side_effect = [
            subprocess.CompletedProcess([], 1, "", "Error from server (Conflict): modified"),
            subprocess.CompletedProcess([], 0, "patched", "")]
        control = ce.ControlEdges(h)
        control.workloads["work"] = original
        with patch.object(ce.time, "sleep"):
            control.patch_workload("work", {"spec": {"paused": True}})
        bodies = [json.loads(call.args[-1]) for call in h.kubectl.call_args_list]
        self.assertEqual([body["metadata"]["resourceVersion"] for body in bodies], ["37", "38"])
        self.assertTrue(all(body["metadata"]["uid"] == UID for body in bodies))
        self.assertTrue(all("status" not in body for body in bodies))

    def test_patch_conflict_cannot_adopt_recreated_or_changed_workload(self):
        for change in ("uid", "generation", "spec", "annotation"):
            with self.subTest(change=change):
                h = fake_harness()
                original, fresh = workload(), workload()
                fresh["metadata"]["resourceVersion"] = "38"
                if change in ("uid", "generation"):
                    fresh["metadata"][change] = "replacement" if change == "uid" else 9
                elif change == "spec":
                    fresh["spec"]["paused"] = True
                else:
                    fresh["metadata"].setdefault("annotations", {})[ce.OPT_IN] = "changed"
                h.get.side_effect = [original, fresh]
                h.kubectl.return_value = subprocess.CompletedProcess(
                    [], 1, "", "Error from server (Conflict): modified")
                control = ce.ControlEdges(h)
                control.workloads["work"] = original
                with patch.object(ce.time, "sleep"), self.assertRaises(ce.Failure):
                    control.patch_workload("work", {"metadata": {"annotations": {ce.OPT_IN: "false"}}})
                self.assertEqual(h.kubectl.call_count, 1)

    def test_patch_does_not_retry_other_failures_or_conflict_forever(self):
        for message, expected in (("Error from server (Forbidden): denied", 1),
                                  ("Error from server (Conflict): modified", 6)):
            with self.subTest(message=message):
                h = fake_harness()
                original = workload()
                h.get.return_value = original
                h.kubectl.return_value = subprocess.CompletedProcess([], 1, "", message)
                control = ce.ControlEdges(h)
                control.workloads["work"] = original
                with patch.object(ce.time, "sleep"), self.assertRaises(ce.Failure):
                    control.patch_workload("work", {"spec": {"paused": True}})
                self.assertEqual(h.kubectl.call_count, expected)

    def test_refuse_patch_recreated_workload(self):
        h = fake_harness()
        original, replacement = workload(), workload()
        replacement["metadata"]["uid"] = "replacement"
        h.get.return_value = replacement
        c = ce.ControlEdges(h)
        c.workloads["work"] = original
        with self.assertRaises(ce.Failure):
            c.patch_workload("work", {"spec": {"paused": True}})
        h.kubectl.assert_not_called()

    def test_refuse_status_mutation(self):
        h = fake_harness()
        obj = workload()
        h.get.return_value = obj
        c = ce.ControlEdges(h)
        c.workloads["work"] = obj
        with self.assertRaises(ce.Failure):
            c.patch_workload("work", {"status": {"phase": "Complete"}})
        h.kubectl.assert_not_called()

    def test_delete_requires_recorded_ownership(self):
        h = fake_harness()
        with self.assertRaises(ce.Failure):
            ce.ControlEdges(h).delete_object("Deployment", "work", NS)
        h.kubectl.assert_not_called()

    def test_delete_uid_and_rv_preconditions(self):
        h = fake_harness()
        h.owned[("deployment", NS, "work")] = UID
        h.get.return_value = workload()
        h.kubectl.return_value = SimpleNamespace(returncode=0, stderr="")
        h.wait = lambda description, predicate, timeout: predicate()
        ce.ControlEdges(h).delete_object("Deployment", "work", NS)
        args, kwargs = h.kubectl.call_args
        self.assertEqual(args[2], "/apis/apps/v1/namespaces/" + NS + "/deployments/work")
        options = json.loads(kwargs["input"])
        self.assertEqual(options["preconditions"], {"uid": UID, "resourceVersion": "37"})
        self.assertEqual(options["propagationPolicy"], "Foreground")

    def test_delete_rejects_foreign_namespace(self):
        h = fake_harness()
        obj = workload()
        obj["metadata"]["namespace"] = h.namespace
        h.get.return_value = obj
        h.owned[("deployment", h.namespace, "work")] = UID
        with self.assertRaises(ce.Failure):
            ce.ControlEdges(h).delete_object("Deployment", "work", h.namespace)
        h.kubectl.assert_not_called()

    def test_callback_rejects_missing_base_execution_without_running_commands(self):
        h = fake_harness()
        h.initial = {}
        with self.assertRaises(ce.Failure):
            ce.execute(h)
        h.run.assert_not_called()

    def test_inventory_patch_only_sends_owned_spec_and_cas_metadata(self):
        h = fake_harness()
        c = ce.ControlEdges(h)
        im = image()
        h.owned[("runtimeimage", "", RID)] = EPOCH
        im["metadata"]["finalizers"] = ["must-not-replay"]
        c.patch_inventory_spec(im, {"description": "test"})
        body = json.loads(h.kubectl.call_args.args[-1])
        self.assertEqual(body, [
            {"op": "test", "path": "/metadata/uid", "value": EPOCH},
            {"op": "test", "path": "/metadata/generation", "value": 2},
            {"op": "replace", "path": "/spec", "value": {"description": "test"}}])
        self.assertIn("--type=json", h.kubectl.call_args.args)

    def test_inventory_patch_refuses_base_runtime(self):
        h = fake_harness()
        c = ce.ControlEdges(h)
        im = image()
        im["metadata"]["name"] = ce.IDS["python"]
        h.owned[("runtimeimage", "", ce.IDS["python"])] = EPOCH
        with self.assertRaises(ce.Failure):
            c.patch_inventory_spec(im, {})
        h.kubectl.assert_not_called()


class ControllerReadinessTests(unittest.TestCase):
    def rotation_fixture(self):
        target = image()
        target["status"]["rotation"] = {
            "generation": 2, "digest": target["status"]["digest"],
            "participants": [{"uid": "real-host-uid", "observedGeneration": 2}]}
        target["status"]["conditions"] = [{
            "type": "RotationComplete", "status": "True", "observedGeneration": 2}]
        node = {
            "metadata": {
                "uid": "real-host-uid",
                "labels": {"brewlet.sh/owner-uid": "profile-uid",
                           "brewlet.sh/owner-node-uid": "real-host-uid",
                           "brewlet.sh/runtime": "ready", "brewlet.sh/runtime." + RID: "ready",
                           "brewlet.test/pool": RUN, "kubernetes.io/arch": "amd64"},
                "annotations": {"brewlet.sh/runtime-images": json.dumps({RID: {
                    "state": "ready", "installed": True, "inventoryUID": EPOCH,
                    "generation": 2, "digest": target["status"]["digest"]}})}},
            "spec": {}, "status": {"conditions": [{"type": "Ready", "status": "True"}]}}
        return node, target

    def test_completed_rotation_requires_matching_schedulable_current_participant(self):
        node, target = self.rotation_fixture()

        def capacity(n, i):
            return ce.rotation_capacity(n, [i], "real-host-uid", "profile-uid", "amd64", RUN)

        self.assertTrue(capacity(node, target))
        stale = copy.deepcopy(node)
        inventory = json.loads(stale["metadata"]["annotations"]["brewlet.sh/runtime-images"])
        inventory[RID]["generation"] = 1
        stale["metadata"]["annotations"]["brewlet.sh/runtime-images"] = json.dumps(inventory)
        self.assertFalse(capacity(stale, target))
        stale = copy.deepcopy(node)
        inventory = json.loads(stale["metadata"]["annotations"]["brewlet.sh/runtime-images"])
        inventory[RID]["digest"] = "sha256:" + "e" * 64
        stale["metadata"]["annotations"]["brewlet.sh/runtime-images"] = json.dumps(inventory)
        self.assertFalse(capacity(stale, target))
        cordoned = copy.deepcopy(node)
        cordoned["spec"]["unschedulable"] = True
        self.assertFalse(capacity(cordoned, target))
        tainted = copy.deepcopy(node)
        tainted["spec"]["taints"] = [{"key": "other", "effect": "NoSchedule"}]
        self.assertFalse(capacity(tainted, target))
        foreign = copy.deepcopy(node)
        foreign["metadata"]["labels"]["brewlet.sh/owner-uid"] = "other-profile"
        self.assertFalse(capacity(foreign, target))
        excluded = copy.deepcopy(target)
        excluded["status"]["rotation"]["participants"] = []
        excluded["status"]["rotation"]["excludedNodes"] = [
            {"uid": "real-host-uid", "reason": "RotationStalled"}]
        self.assertFalse(capacity(node, excluded))
        stale_condition = copy.deepcopy(target)
        stale_condition["status"]["conditions"][0]["observedGeneration"] = 1
        self.assertFalse(capacity(node, stale_condition))

    def test_rotation_capacity_requires_all_requested_targets(self):
        node, first = self.rotation_fixture()
        second = copy.deepcopy(first)
        second["metadata"].update(name=RID + "-b", uid="second-epoch")
        second_id = second["metadata"]["name"]
        node["metadata"]["labels"]["brewlet.sh/runtime." + second_id] = "ready"
        inventory = json.loads(node["metadata"]["annotations"]["brewlet.sh/runtime-images"])
        inventory[second_id] = dict(inventory[RID], inventoryUID="second-epoch")
        node["metadata"]["annotations"]["brewlet.sh/runtime-images"] = json.dumps(inventory)
        self.assertTrue(ce.rotation_capacity(
            node, [first, second], "real-host-uid", "profile-uid", "amd64", RUN))
        second["status"]["rotation"]["participants"] = []
        self.assertFalse(ce.rotation_capacity(
            node, [first, second], "real-host-uid", "profile-uid", "amd64", RUN))

    def test_rotation_capacity_waits_for_excluded_node_to_recover(self):
        h = fake_harness()
        h.profile, h.arch, h.timeout = "profile", "amd64", 600
        h.owned[("nodeprofile", "", h.profile)] = "profile-uid"
        ready_node, ready_image = self.rotation_fixture()
        excluded_node = copy.deepcopy(ready_node)
        excluded_node["metadata"]["labels"].pop("brewlet.sh/runtime." + RID)
        excluded_image = copy.deepcopy(ready_image)
        excluded_image["status"]["rotation"]["participants"] = []
        excluded_image["status"]["rotation"]["excludedNodes"] = [
            {"uid": h.node_uid, "reason": "RotationStalled"}]
        h.node_snapshot = Mock(side_effect=[excluded_node, ready_node])
        control = ce.ControlEdges(h)
        control.image = Mock(side_effect=[excluded_image, excluded_image, ready_image])

        def wait(_description, predicate, *, timeout):
            self.assertEqual(timeout, 1800)
            self.assertFalse(predicate())
            self.assertTrue(predicate())
            return True

        h.wait = wait
        control.wait_rotation_capacity([RID])
        self.assertEqual(h.node_snapshot.call_count, 2)

    def test_rotation_capacity_rejects_a_changed_target(self):
        h = fake_harness()
        h.profile, h.arch, h.timeout = "profile", "amd64", 600
        h.owned[("nodeprofile", "", h.profile)] = "profile-uid"
        _, target = self.rotation_fixture()
        newer = copy.deepcopy(target)
        newer["status"]["generation"] = 3
        control = ce.ControlEdges(h)
        control.image = Mock(side_effect=[target, newer])
        h.wait = lambda _description, predicate, *, timeout: predicate()
        h.delivery = SimpleNamespace(password="fixture-password")
        control.capture_provisioning_diagnostics = Mock()
        control.capture_provisioner_errors = Mock()
        control.capture_operator_errors = Mock()
        with self.assertRaisesRegex(ce.Failure, "approved rotation target changed"):
            control.wait_rotation_capacity([RID])

    def test_rotation_capacity_timeout_reports_exclusion_and_caps_wait(self):
        h = fake_harness()
        h.profile, h.arch, h.timeout = "profile", "amd64", 1800
        h.owned[("nodeprofile", "", h.profile)] = "profile-uid"
        h.delivery = SimpleNamespace(password="fixture-password")
        node, target = self.rotation_fixture()
        target["status"]["rotation"]["participants"] = []
        target["status"]["rotation"]["excludedNodes"] = [
            {"uid": h.node_uid, "reason": "RotationStalled"}]
        h.node_snapshot = Mock(return_value=node)
        control = ce.ControlEdges(h)
        control.image = Mock(return_value=target)
        control.capture_provisioning_diagnostics = Mock()
        control.capture_provisioner_errors = Mock()
        control.capture_operator_errors = Mock()

        def wait(_description, predicate, *, timeout):
            self.assertEqual(timeout, 1800)
            self.assertFalse(predicate())
            raise ce.Failure("capacity timeout")

        h.wait = wait
        with self.assertRaisesRegex(ce.Failure, "capacity timeout.*RotationStalled"):
            control.wait_rotation_capacity([RID])
        control.capture_provisioning_diagnostics.assert_called_once()
        control.capture_provisioner_errors.assert_called_once()
        control.capture_operator_errors.assert_called_once_with(RID)

    def test_strategy_matrix_does_not_enable_restarts_without_rotation_capacity(self):
        h = fake_harness()
        control = ce.ControlEdges(h)
        control.create_inventory = Mock(return_value="previous-epoch")
        control.workload = Mock(return_value=workload())
        control.apply_workload = Mock()
        control.wait_ready = Mock(return_value=[pod("old")])
        control.patch_workload = Mock()
        control.rotate = Mock()
        control.wait_rotation_capacity = Mock(side_effect=ce.Failure("node remains excluded"))
        control.complete_rotation = Mock()
        control.enable = Mock()
        with self.assertRaisesRegex(ce.Failure, "node remains excluded"):
            control.strategy_matrix()
        control.enable.assert_not_called()
        control.complete_rotation.assert_not_called()

    def test_companion_rotation_initializes_diagnostics_without_claiming_control_suite(self):
        h = fake_harness()
        h.result = {"gaps": ["focused companion only"]}
        h.wait = lambda _description, predicate: predicate()
        control = ce.ControlEdges(h)
        target = image()
        target["status"]["rotation"] = {"generation": 2}
        target["status"]["conditions"] = [{"type": "RotationComplete", "status": "True"}]
        control.image = Mock(return_value=target)
        self.assertEqual(control.complete_rotation(RID), target)
        diagnostic = h.result["controlAcceptance"]
        self.assertEqual(diagnostic["rotationDiagnostics"][RID]["inventoryUID"], EPOCH)
        self.assertNotIn("selected", diagnostic)
        self.assertNotIn("outcome", diagnostic)
        self.assertEqual(h.result["gaps"], ["focused companion only"])

    def test_provisioner_error_capture_is_owner_node_scoped_bounded_and_redacted(self):
        h = fake_harness()
        h.profile = "profile"
        h.delivery = SimpleNamespace(password="fixture-password-not-public")
        h.owned[("nodeprofile", "", h.profile)] = "profile-uid"
        profile = {"metadata": {"uid": "profile-uid", "labels": {ce.OWNER: RUN}}}
        worker = {"metadata": {"uid": "worker-uid", "name": "owned-worker",
                              "labels": {"brewlet.sh/owner-uid": "profile-uid"}},
                  "spec": {"nodeName": h.node}, "status": {"phase": "Running"}}
        foreign = copy.deepcopy(worker)
        foreign["metadata"]["labels"]["brewlet.sh/owner-uid"] = "foreign"
        h.get.side_effect = [profile, {"items": [worker, foreign]}]
        h.kubectl.return_value = subprocess.CompletedProcess([], 0,
            "ordinary line with private-environment-detail\n"
            "runtime binding observation unavailable: Authorization: Bearer secret-token "
            "fixture-password-not-public\n"
            "runtime-revocation-cleanup-deferred: id=retired fixture-password-not-public\n"
            "runtime-revocation-sweep: id=retired duration=12s\n", "")
        control = ce.ControlEdges(h)
        control.capture_provisioner_errors()
        rows = h.result["controlAcceptance"]["provisionerErrors"]
        self.assertEqual(h.kubectl.call_count, 1)
        self.assertEqual(rows[0]["podUID"], "worker-uid")
        self.assertEqual(len(rows[0]["errors"]), 2)
        self.assertEqual(len(rows[0]["reconciliationTimings"]), 1)
        self.assertIn("runtime-revocation-sweep:", rows[0]["reconciliationTimings"][0])
        retained = json.dumps(rows)
        for private in ("secret-token", "fixture-password-not-public", "private-environment-detail"):
            self.assertNotIn(private, retained)
        self.assertIn("<redacted>", retained)

    def test_failed_provisioning_diagnostics_never_replace_the_original_timeout(self):
        control = object.__new__(ce.ControlEdges)
        control.image = lambda _: {"metadata": {"uid": EPOCH}, "status": {}}
        control.capture_provisioning_diagnostics = Mock(side_effect=ce.Failure("diagnostic API unavailable"))

        def wait(_description, predicate):
            predicate()
            raise ce.Failure("original rotation timeout")

        control.h = SimpleNamespace(result={"controlAcceptance": {}}, wait=wait)
        with self.assertRaisesRegex(ce.Failure, "original rotation timeout"):
            control.complete_rotation(RID)
        self.assertEqual(control.h.result["controlAcceptance"]["diagnosticFailure"],
                         "diagnostic API unavailable")

    def test_rotation_timeout_retains_scoped_live_provisioning_state(self):
        control = object.__new__(ce.ControlEdges)
        control.ids = [RID]
        control.image = lambda _: {"metadata": {"uid": EPOCH, "generation": 2},
                                   "status": {"generation": 2}}
        node = {"metadata": {"uid": "node-original",
                            "annotations": {"brewlet.sh/runtime-images": json.dumps({
                                RID: {"generation": 1, "state": "ready"},
                                "unrelated-runtime": {"private": "not-exported"}}),
                            "brewlet.sh/runtime-bindings": json.dumps({
                                "observedAt": "2026-10-17T13:00:00Z", "complete": True,
                                "bindings": [{"id": RID, "podUID": "old-pod", "generation": 1,
                                              "env": "not-exported"},
                                             {"id": "unrelated", "env": "not-exported"}]})}},
                "spec": {"taints": [{"key": ce.FENCE, "value": "provisioning", "effect": "NoSchedule"}]}}
        profile = {"metadata": {"uid": "profile-original", "generation": 3},
                   "status": {"provisioningGeneration": 3,
                              "conditions": [{"type": "Ready", "status": "False"}],
                              "unrelatedPrivateField": "not-exported"},
                   "spec": {"private": "not-exported"}}

        def wait(_description, predicate):
            predicate()
            raise ce.Failure("original rotation timeout")

        control.h = SimpleNamespace(result={"controlAcceptance": {}}, profile="profile",
                                    node_snapshot=lambda: node, get=lambda *_: profile, wait=wait)
        with self.assertRaisesRegex(ce.Failure, "original rotation timeout"):
            control.complete_rotation(RID)
        diagnostic = control.h.result["controlAcceptance"]["provisioningDiagnostics"]
        self.assertEqual(diagnostic["nodeUID"], "node-original")
        self.assertEqual(diagnostic["runtimeInventory"], {RID: {"generation": 1, "state": "ready"}})
        self.assertEqual(diagnostic["profileGeneration"], 3)
        self.assertEqual(diagnostic["bindingObservation"]["observedAt"], "2026-10-17T13:00:00Z")
        self.assertEqual(len(diagnostic["bindingObservation"]["bindings"]), 1)
        self.assertEqual(diagnostic["bindingObservation"]["bindings"][0]["podUID"], "old-pod")
        self.assertNotIn("unrelatedPrivateField", diagnostic["profileStatus"])
        self.assertNotIn("not-exported", json.dumps(diagnostic))

    def test_incomplete_rotation_retains_bounded_controller_status_without_raw_objects(self):
        control = object.__new__(ce.ControlEdges)
        original = {"metadata": {"uid": EPOCH, "generation": 3},
                    "status": {"generation": 2, "digest": "sha256:target",
                               "rotation": {"generation": 2, "participants": []},
                               "conditions": [{"type": "RotationComplete", "status": "False",
                                               "reason": "RotationProgressing"}],
                               "unrelatedPrivateField": "not-exported"}}
        control.image = lambda _: original
        control.h = SimpleNamespace(result={"controlAcceptance": {}},
                                    wait=lambda _description, predicate: predicate())
        self.assertFalse(control.complete_rotation(RID))
        diagnostic = control.h.result["controlAcceptance"]["rotationDiagnostics"][RID]
        self.assertEqual(diagnostic["inventoryUID"], EPOCH)
        self.assertEqual(diagnostic["objectGeneration"], 3)
        self.assertEqual(diagnostic["status"]["conditions"], original["status"]["conditions"])
        self.assertNotIn("unrelatedPrivateField", diagnostic["status"])
        original["status"]["conditions"][0]["reason"] = "changed-later"
        self.assertEqual(diagnostic["status"]["conditions"][0]["reason"], "RotationProgressing")

    def test_restart_timeout_diagnostics_capture_owned_pod_blockers_and_redact(self):
        h = fake_harness()
        h.delivery = SimpleNamespace(password="fixture-password-not-public")
        pending = pod("pending", ready=False)
        pending["spec"].pop("nodeName")
        pending["status"] = {
            "phase": "Pending",
            "conditions": [{"type": "PodScheduled", "status": "False", "reason": "Unschedulable",
                            "message": "Insufficient memory Authorization: Bearer secret-token"}],
            "containerStatuses": [{"name": "app", "ready": False,
                                   "state": {"waiting": {"reason": "CreateContainerError",
                                                         "message": "fixture-password-not-public"}}}],
            "unrelatedPrivateField": "not-exported",
        }
        h.get.return_value = {"items": [
            {"involvedObject": {"uid": "pending"}, "reason": "FailedScheduling",
             "message": "untolerated startup taint " + "x" * 800, "count": 3},
            {"involvedObject": {"uid": "foreign"}, "reason": "ForeignEvent",
             "message": "not-exported"},
        ]}
        h.node_snapshot = Mock(return_value={
            "metadata": {"uid": "node-uid"},
            "spec": {"taints": [{"key": ce.FENCE, "value": "provisioning", "effect": "NoSchedule"}]},
            "status": {"conditions": [{"type": "Ready", "status": "True"}],
                       "allocatable": {"cpu": "4", "memory": "7Gi", "pods": "110"},
                       "private": "not-exported"},
        })
        control = ce.ControlEdges(h)
        control.pods = Mock(return_value=[pending])
        target = image()
        target["status"]["rotation"] = {"excludedNodes": [{"name": h.node, "reason": "RotationStalled"}]}
        target["status"]["taskObservations"] = [{"nodeName": h.node, "reason": "ObservationUnavailable"}]
        control.image = Mock(return_value=target)
        acceptance = h.result["controlAcceptance"]
        acceptance["workloadDiagnostics"] = {"work": {"uid": UID, "expectedPhase": "Complete"}}
        acceptance["provisioningDiagnostics"] = {"startupFences": [{"key": ce.FENCE}]}
        acceptance["provisionerErrors"] = [{"errors": ["runtime binding observation unavailable"]}]
        control.capture_provisioning_diagnostics = Mock()
        control.capture_provisioner_errors = Mock()
        control.capture_operator_errors = Mock()

        rendered = control.restart_timeout_diagnostics("work", RID)
        diagnostic = json.loads(rendered)
        self.assertEqual(diagnostic["pods"][0]["conditions"][0]["reason"], "Unschedulable")
        self.assertEqual(diagnostic["pods"][0]["containers"][0]["waiting"]["reason"],
                         "CreateContainerError")
        self.assertEqual(diagnostic["events"][0]["reason"], "FailedScheduling")
        self.assertEqual(len(diagnostic["events"][0]["message"]), 600)
        self.assertEqual(len(diagnostic["events"]), 1)
        self.assertEqual(diagnostic["node"]["taints"][0]["key"], ce.FENCE)
        self.assertEqual(diagnostic["runtime"]["rotation"]["excludedNodes"][0]["reason"],
                         "RotationStalled")
        self.assertEqual(diagnostic["runtime"]["taskObservations"][0]["reason"],
                         "ObservationUnavailable")
        for private in ("secret-token", "fixture-password-not-public", "not-exported", "ForeignEvent"):
            self.assertNotIn(private, rendered)
        self.assertIn("<redacted>", rendered)

    def test_restart_diagnostic_failures_do_not_hide_other_evidence(self):
        h = fake_harness()
        h.delivery = SimpleNamespace(password="fixture-password-not-public")
        h.node_snapshot = Mock(side_effect=ce.Failure("node API unavailable"))
        control = ce.ControlEdges(h)
        control.pods = Mock(side_effect=ce.Failure("pods API unavailable"))
        control.image = Mock(return_value=image())
        control.capture_provisioning_diagnostics = Mock(side_effect=ce.Failure("profile API unavailable"))
        control.capture_provisioner_errors = Mock()
        control.capture_operator_errors = Mock()
        h.result["controlAcceptance"]["provisioningDiagnostics"] = {"stale": True}
        diagnostic = json.loads(control.restart_timeout_diagnostics("work", RID))
        self.assertEqual({row["source"] for row in diagnostic["diagnosticFailures"]},
                         {"pods", "node", "provisioningDiagnostics"})
        self.assertNotIn("provisioningDiagnostics", diagnostic)
        self.assertEqual(diagnostic["runtime"]["generation"], 2)
        control.capture_operator_errors.assert_called_once_with(RID)

    def test_native_restart_preserves_timeout_if_diagnostics_fail(self):
        h = fake_harness()
        h.delivery = SimpleNamespace(password="fixture-password-not-public")
        h.record = Mock()
        h.wait = Mock(side_effect=ce.Failure("original native restart timeout"))
        control = ce.ControlEdges(h)
        obj, old = workload(), pod("old")
        obj["spec"]["template"]["metadata"]["annotations"].pop(ce.ROLLOUT + RID)
        control.create_inventory = Mock(return_value="previous-epoch")
        control.workload = Mock(return_value=obj)
        control.apply_workload = Mock()
        control.wait_ready = Mock(return_value=[old])
        control.patch_workload = Mock()
        control.rotate = Mock()
        control.wait_rotation_capacity = Mock()
        control.complete_rotation = Mock()
        control.get_workload = Mock(return_value=obj)
        control.pods = Mock(return_value=[old])
        control.enable = Mock()
        control.restart_timeout_diagnostics = Mock(
            side_effect=ce.Failure("diagnostic failed: fixture-password-not-public"))

        with self.assertRaises(ce.Failure) as raised:
            control.strategy_matrix()
        self.assertIn("original native restart timeout", str(raised.exception))
        self.assertIn("diagnostic failed: <redacted>", str(raised.exception))
        self.assertNotIn(h.delivery.password, str(raised.exception))

    def test_terminal_history_does_not_count_as_an_active_replica(self):
        h = fake_harness()
        h.wait = lambda description, predicate: predicate()
        control = ce.ControlEdges(h)
        obj = workload()
        ready = pod()
        failed = pod("kubelet-rejected")
        failed["status"] = {"phase": "Failed", "reason": "NodeAffinity"}
        completed = pod("completed")
        completed["status"] = {"phase": "Succeeded"}
        control.get_workload = Mock(return_value=obj)
        control.pods = Mock(return_value=[failed, completed, ready])
        self.assertEqual(control.wait_ready("work"), [ready])
        diagnostic = h.result["controlAcceptance"]["workloadDiagnostics"]["work"]
        self.assertEqual(diagnostic["uid"], UID)
        self.assertEqual(diagnostic["status"], obj["status"])
        self.assertEqual(len(diagnostic["pods"]), 3)
        self.assertNotIn("spec", diagnostic)

    def test_pending_terminating_unready_or_incomplete_rollout_still_blocks(self):
        for state in ("pending", "terminating", "unready", "incomplete"):
            with self.subTest(state=state):
                h = fake_harness()
                h.wait = lambda description, predicate: predicate()
                control = ce.ControlEdges(h)
                obj, ready = workload(), pod()
                pods = [ready]
                if state == "pending":
                    extra = pod("pending")
                    extra["status"] = {"phase": "Pending"}
                    pods.append(extra)
                elif state == "terminating":
                    ready["metadata"]["deletionTimestamp"] = "2026-10-16T18:00:00Z"
                elif state == "unready":
                    ready["status"]["conditions"][0]["status"] = "False"
                else:
                    obj["status"]["updatedReplicas"] = 0
                control.get_workload = Mock(return_value=obj)
                control.pods = Mock(return_value=pods)
                self.assertFalse(control.wait_ready("work"))


class ManifestTests(unittest.TestCase):
    def setUp(self):
        self.h = fake_harness()
        self.h.pod = Mock(return_value={
            "metadata": {"namespace": self.h.namespace,
                         "annotations": {ce.RUNTIME + "app": ce.IDS["python"]}},
            "spec": {"runtimeClassName": "brewlet", "restartPolicy": "Never",
                     "containers": [{"name": "app", "image": self.h.app_images["python"],
                                     "imagePullPolicy": "Never", "readinessProbe": {
                                         "exec": {"command": ["python3", "probe"]}}}]}})
        self.control = ce.ControlEdges(self.h)

    def test_native_matrix_manifests_have_dedicated_selection_and_real_controllers(self):
        for kind in ("Deployment", "StatefulSet", "DaemonSet"):
            with self.subTest(kind=kind):
                obj = self.control.workload("matrix", kind, RID)
                self.assertEqual(obj["kind"], kind)
                self.assertEqual(obj["apiVersion"], "apps/v1")
                self.assertEqual(obj["metadata"]["namespace"], NS)
                self.assertEqual(obj["metadata"]["annotations"][ce.OPT_IN], "true")
                annotations = obj["spec"]["template"]["metadata"]["annotations"]
                self.assertEqual(annotations[ce.RUNTIME + "app"], RID)
                self.assertFalse(any(key.startswith((ce.ROLLOUT, ce.PIN)) for key in annotations))
                self.assertEqual(obj["spec"]["template"]["spec"]["restartPolicy"], "Always")
                self.assertEqual(obj["spec"]["template"]["spec"]["containers"][0]["image"],
                                 self.h.app_images["python"])
                self.assertEqual(obj["spec"]["template"]["spec"]["containers"][0]["imagePullPolicy"],
                                 "Never")
        self.h.apply.assert_not_called()
        self.h.kubectl.assert_not_called()

    def test_controller_preserves_authenticated_delivery_policy_and_secret_reference(self):
        template = self.h.pod.return_value
        template["spec"]["containers"][0]["imagePullPolicy"] = "Always"
        template["spec"]["imagePullSecrets"] = [{"name": "owned-pull-secret"}]
        obj = self.control.workload("remote", "Deployment", RID)
        spec = obj["spec"]["template"]["spec"]
        self.assertEqual(spec["containers"][0]["imagePullPolicy"], "Always")
        self.assertEqual(spec["imagePullSecrets"], [{"name": "owned-pull-secret"}])

    def test_object_optout_is_distinct_from_template_optin(self):
        obj = self.control.workload("noopt", "Deployment", RID, opted=False)
        self.assertEqual(obj["metadata"]["annotations"][ce.OPT_IN], "false")
        self.assertEqual(obj["spec"]["template"]["metadata"]["annotations"][ce.OPT_IN], "true")

    def test_gated_rollout_is_actual_probe_failure_not_fake_status(self):
        obj = self.control.workload("gated", "Deployment", RID, gated=True)
        self.assertNotIn("status", obj)
        template = obj["spec"]["template"]
        self.assertNotIn("status", template)
        probe = template["spec"]["containers"][0]["readinessProbe"]["exec"]["command"]
        self.assertEqual(probe[:2], ["python3", "-c"])
        self.assertIn("BREWLET_RUNTIME_REVISION", probe[2])
        self.assertEqual(obj["spec"]["strategy"]["rollingUpdate"],
                         {"maxSurge": 1, "maxUnavailable": 0})
        self.assertGreater(obj["spec"]["progressDeadlineSeconds"], ce.DEADLINE)

    def test_ondelete_and_partition_are_native_strategy_fields(self):
        for kind in ("StatefulSet", "DaemonSet"):
            obj = self.control.workload("manual", kind, RID, strategy={"type": "OnDelete"})
            self.assertEqual(obj["spec"]["updateStrategy"], {"type": "OnDelete"})
        strategy = {"type": "RollingUpdate", "rollingUpdate": {"partition": 1}}
        obj = self.control.workload("part", "StatefulSet", RID, strategy=strategy)
        self.assertEqual(obj["spec"]["updateStrategy"], strategy)
        self.assertNotIn("delete", json.dumps(obj).lower())


class ReleaseTests(unittest.TestCase):
    def test_helm_always_carries_private_identity(self):
        h = fake_harness()
        ce.ControlEdges(h).helm(["get", "values", h.cluster])
        command = h.run.call_args.args[0]
        self.assertEqual(command[:5], ["helm", "--kubeconfig", h.kubeconfig,
                                      "--kube-context", h.context])

    def test_actual_chart_upgrade_sets_short_real_deadlines(self):
        h = fake_harness()
        h.kubectl.return_value = subprocess.CompletedProcess([], 0, "yes\n", "")
        c = ce.ControlEdges(h)
        c.helm = Mock()
        c.release_values = Mock(return_value={"operator": {"rotationRestarts": {
            "enabled": True, "maxConcurrent": 1, "nodeProgressDeadline": "10m",
            "workloadProgressDeadline": "30s"}}})
        c.enable()
        upgrade = c.helm.call_args.args[0]
        self.assertIn("operator.rotationRestarts.enabled=true", upgrade)
        self.assertIn("operator.rotationRestarts.workloadProgressDeadline=30s", upgrade)
        self.assertIn("operator.rotationRestarts.nodeProgressDeadline=10m", upgrade)
        self.assertIn("operator.rotationRestarts.maxConcurrent=1", upgrade)
        self.assertTrue(c.enabled)
        self.assertEqual(h.kubectl.call_count, 12)

    def test_default_rbac_preserves_owner_and_daemonset_reads_but_denies_restart_writes(self):
        h = fake_harness()
        # kubectl arguments are auth/can-i/VERB/RESOURCE/-n/NAMESPACE/--as.
        def answer(*args, **kwargs):
            allowed = args[2] == "get" or (args[3] == "daemonsets.apps" and args[2] != "patch")
            return subprocess.CompletedProcess([], 0 if allowed else 1, "yes\n" if allowed else "no\n", "")
        h.kubectl.side_effect = answer
        ce.ControlEdges(h).check_rbac(False)
        self.assertEqual(h.kubectl.call_count, 12)
        self.assertTrue(all(call.args[5] == NS for call in h.kubectl.call_args_list))
        h.kubectl.side_effect = lambda *args, **kwargs: subprocess.CompletedProcess([], 0, "yes\n", "")
        with self.assertRaises(ce.Failure):
            ce.ControlEdges(h).check_rbac(False)


class PodOwnershipTests(unittest.TestCase):
    def test_deployment_requires_replicaset_uid_hop(self):
        obj = workload()
        rs = {"metadata": meta("rs", "rs-owned", NS)}
        rs["metadata"]["ownerReferences"] = [{"kind": "Deployment", "uid": UID,
                                              "controller": True}]
        actual = pod()
        wrong = pod("wrong", owner="other-rs")
        self.assertEqual(ce.owned_pods(obj, [actual, wrong], [rs], RUN), [actual])

    def test_labels_do_not_establish_ownership(self):
        obj = workload()
        p = pod()
        p["metadata"]["labels"][ce.CASE] = "work"
        self.assertEqual(ce.owned_pods(obj, [p], [], RUN), [])

    def test_stateful_and_daemon_direct_owners(self):
        for kind in ("StatefulSet", "DaemonSet"):
            with self.subTest(kind=kind):
                obj, p = workload(kind), pod(kind=kind, owner=UID)
                self.assertEqual(ce.owned_pods(obj, [p], [], RUN), [p])
                p["metadata"]["ownerReferences"][0]["uid"] = "foreign"
                self.assertEqual(ce.owned_pods(obj, [p], [], RUN), [])

    def test_foreign_pod_label_refused_even_with_correct_uid_hop(self):
        p = pod(kind="StatefulSet", owner=UID)
        p["metadata"]["labels"][ce.OWNER] = "foreign"
        with self.assertRaises(ce.Failure):
            ce.owned_pods(workload("StatefulSet"), [p], [], RUN)

    def test_namespace_boundary_is_enforced(self):
        p = pod(kind="StatefulSet", owner=UID)
        p["metadata"]["namespace"] = "foreign"
        self.assertEqual(ce.owned_pods(workload("StatefulSet"), [p], [], RUN), [])


class RolloutTests(unittest.TestCase):
    def test_complete_requires_native_controller_and_new_ready_pods(self):
        for kind in ("Deployment", "StatefulSet", "DaemonSet"):
            with self.subTest(kind=kind):
                ce.verify_restart(image(), workload(kind), [pod("old")], [pod()],
                                  row(), expected="Complete")

    def test_api_patch_is_not_native_rollout_completion(self):
        obj = workload()
        obj["status"]["updatedReplicas"] = 0
        with self.assertRaises(ce.Failure):
            ce.verify_restart(image(), obj, [pod("old")], [pod()], row(), expected="Complete")

    def test_old_pod_remaining_refuses_completion(self):
        p = pod()
        with self.assertRaises(ce.Failure):
            ce.verify_restart(image(), workload(), [p], [p], row(), expected="Complete")

    def test_new_unready_pod_refuses_completion(self):
        with self.assertRaises(ce.Failure):
            ce.verify_restart(image(), workload(), [pod("old")], [pod(ready=False)], row(),
                              expected="Complete")

    def test_missing_pod_rollout_trigger_refuses_completion(self):
        p = pod()
        del p["metadata"]["annotations"][ce.ROLLOUT + RID]
        with self.assertRaises(ce.Failure):
            ce.verify_restart(image(), workload(), [pod("old")], [p], row(), expected="Complete")

    def test_replacement_pod_without_latest_admission_pin_refuses_completion(self):
        stale = dict(ce.pin_for(image()), generation=1)
        for name, value in (("missing", None), ("stale", json.dumps(stale)),
                            ("digest", json.dumps(dict(ce.pin_for(image()), digest="sha256:" + "e" * 64)))):
            with self.subTest(name):
                p = pod()
                if value is None:
                    del p["metadata"]["annotations"][ce.PIN + RID]
                else:
                    p["metadata"]["annotations"][ce.PIN + RID] = value
                with self.assertRaisesRegex(ce.Failure, "admission did not pin"):
                    ce.verify_restart(image(), workload(), [pod("old")], [p], row(), expected="Complete")

    def test_controller_observed_generation_required(self):
        for kind in ("Deployment", "StatefulSet", "DaemonSet"):
            obj = workload(kind)
            obj["status"]["observedGeneration"] = 1
            self.assertFalse(ce.native_complete(obj))

    def test_zero_node_daemonset_is_not_execution_success(self):
        obj = workload("DaemonSet")
        obj["status"].update(desiredNumberScheduled=0, updatedNumberScheduled=0,
                             numberAvailable=0, numberReady=0)
        self.assertFalse(ce.native_complete(obj))

    def test_ondelete_and_deferred_preserve_actual_container_identity(self):
        p = pod("old")
        for phase in ("NotApplicable", "Deferred"):
            ce.verify_restart(image(), workload(), [p], [copy.deepcopy(p)],
                              row(phase, nonActionable=True), expected=phase)

    def test_ondelete_container_restart_is_not_accepted_as_retention(self):
        before, after = pod("old"), pod("old")
        after["status"]["containerStatuses"][0]["restartCount"] = 1
        with self.assertRaises(ce.Failure):
            ce.verify_restart(image(), workload(), [before], [after],
                              row("NotApplicable", nonActionable=True), expected="NotApplicable")

    def test_deferred_must_not_hold_slot(self):
        p = pod("old")
        with self.assertRaises(ce.Failure):
            ce.verify_restart(image(), workload(), [p], [p], row("Deferred"), expected="Deferred")

    def test_wrong_uid_epoch_and_target_are_refused(self):
        for field, value in (("uid", "recreated"), ("inventoryUID", "prior-epoch"),
                             ("generation", 1)):
            with self.subTest(field=field):
                with self.assertRaises(ce.Failure):
                    ce.verify_restart(image(), workload(), [pod("old")], [pod()],
                                      row(**{field: value}), expected="Complete")

    def test_previous_epoch_error_must_be_explicit(self):
        ce.verify_restart(image(), workload(), [], [],
                          row("EpochMismatch", "RuntimeImageEpochMismatch"), expected="EpochMismatch")
        with self.assertRaises(ce.Failure):
            ce.verify_restart(image(), workload(), [], [], row("EpochMismatch", "RestartFailed"),
                              expected="EpochMismatch")

    def test_status_selection_uses_uid_epoch_and_target_not_name(self):
        im = image()
        foreign = row(uid="foreign")
        prior = row(inventoryUID="prior")
        current = row()
        im["status"]["restarts"]["workloads"] = [foreign, prior, current]
        self.assertEqual(ce.restart_record(im, workload()), current)
        im["status"]["restarts"]["workloads"].append(copy.deepcopy(current))
        with self.assertRaises(ce.Failure):
            ce.restart_record(im, workload())


class PacingTests(unittest.TestCase):
    def with_rows(self, *rows, name=None):
        obj = image()
        if name:
            obj["metadata"]["name"] = name
            obj["metadata"]["uid"] = name + "-epoch"
            for r in rows:
                r["inventoryUID"] = obj["metadata"]["uid"]
        obj["status"]["restarts"]["workloads"] = list(rows)
        return obj

    def test_global_limit_counts_across_inventory_ids(self):
        first = self.with_rows(row("Rolling"))
        second = self.with_rows(row("Patching", uid="other"), name="second")
        with self.assertRaises(ce.Failure):
            ce.verify_pacing([first, second], 1, NOW, 30)

    def test_pending_does_not_take_slot(self):
        obj = self.with_rows(row("Rolling"), row("Pending", uid="waiting"))
        self.assertEqual(len(ce.verify_pacing([obj], 1, NOW, 30)), 1)

    def test_nonactionable_deferred_and_ondelete_do_not_take_slots(self):
        obj = self.with_rows(row("Rolling"), row("Patching", uid="ondelete", nonActionable=True),
                             row("Deferred", uid="paused"), row("NotApplicable", uid="manual"))
        self.assertEqual(len(ce.verify_pacing([obj], 1, NOW, 30)), 1)

    def test_deadline_releases_slot_without_claiming_completion(self):
        expired = row("Rolling", startedAt="2026-10-16T17:59:00Z")
        active = row("Rolling", uid="new", startedAt="2026-10-16T18:00:00Z")
        obj = self.with_rows(expired, active)
        self.assertEqual(ce.verify_pacing([obj], 1, NOW, 30), [active])
        self.assertEqual(expired["phase"], "Rolling")

    def test_superseded_targets_and_other_epochs_not_counted(self):
        obj = self.with_rows(row("Rolling"), row("Rolling", generation=1, uid="prior"),
                             row("Rolling", inventoryUID="old-epoch", uid="old"))
        self.assertEqual(len(ce.verify_pacing([obj], 1, NOW, 30)), 1)

    def test_missing_or_future_start_is_protocol_failure(self):
        for start in (None, "2026-10-16T19:00:00Z"):
            with self.subTest(start=start):
                obj = self.with_rows(row("Rolling", startedAt=start))
                with self.assertRaises(ce.Failure):
                    ce.verify_pacing([obj], 1, NOW, 30)


    def test_both_targets_finish_installing_before_restart_slots_open(self):
        control = object.__new__(ce.ControlEdges)
        calls = []
        source = "registry.test/runtime@sha256:" + "a" * 64
        control.ids = ["first", "second"]
        control.image = lambda _: {"spec": {"source": {"image": source}}, "status": {"generation": 2}}
        control.workload = lambda name, *_args, **_kwargs: name
        control.apply_workload = lambda name: calls.append("apply " + name)
        control.wait_ready = lambda name: calls.append("ready " + name)
        control.restore_release = lambda: calls.append("disable")
        control.rotate = lambda rid, _: calls.append("rotate " + rid)
        control.wait_rotation_capacity = lambda ids: calls.append("rotated capacity " + ",".join(ids))
        control.complete_rotation = lambda rid: calls.append("installed " + rid)
        control.enable = lambda **kwargs: calls.append("enable " + str(kwargs["workload_deadline"]))

        def sample(*_):
            calls.append("sample")
            raise ce.Failure("sampling reached")

        control.h = SimpleNamespace(runtime_images={"python": {"before": source}},
                                    timeout=300, get=sample, advertised=lambda *_: True,
                                    node_snapshot=lambda: {"spec": {}},
                                    wait=lambda description, predicate:
                                        calls.append("capacity " + description.split()[-1]) or predicate())
        with self.assertRaisesRegex(ce.Failure, "sampling reached"):
            control.pacing()
        self.assertEqual(calls, [
            "disable", "capacity first", "apply pace-0", "ready pace-0",
            "capacity second", "apply pace-1", "ready pace-1",
            "rotate first", "rotate second", "rotated capacity first,second",
            "installed first", "installed second",
            "enable 60", "sample"])


class BlockedPodTests(unittest.TestCase):
    def blocked(self, reason="RuntimeImageInstalling"):
        return {"name": "pod", "namespace": NS, "uid": "new-pod", "node": "real-owned-node",
                "pinnedGeneration": 2, "reason": reason}

    def waiting_pod(self):
        p = pod(ready=False)
        p["status"]["phase"] = "Pending"
        p["status"]["containerStatuses"][0]["state"] = {
            "waiting": {"reason": "CreateContainerError", "message": "RuntimeImageInstalling"}}
        return p

    def test_actual_installation_wait_has_matching_uid_node_and_generation(self):
        blocked = self.blocked()
        record = row("Deferred", blockedPods=[blocked])
        self.assertEqual(ce.blocked_pod_evidence(record, [self.waiting_pod()], 2, []), blocked)

    def test_never_started_create_failure_remains_proof_during_backoff_for_every_role(self):
        for role in ("containerStatuses", "initContainerStatuses", "ephemeralContainerStatuses"):
            with self.subTest(role=role):
                p = self.waiting_pod()
                p["status"]["containerStatuses"] = []
                p["status"][role] = [{"name": "app",
                    "state": {"waiting": {"reason": "CrashLoopBackOff"}},
                    "lastState": {"terminated": {"reason": "StartError",
                        "startedAt": "1970-01-01T00:00:00Z",
                        "message": "failed to create task: RuntimeImageInstalling"}}}]
                blocked = self.blocked()
                self.assertEqual(ce.blocked_pod_evidence(
                    row("Deferred", blockedPods=[blocked]), [p], 2, []), blocked)

    def test_running_or_actual_previous_execution_cannot_reuse_stale_failure_text(self):
        for state in ("running", "previously-started", "application-exit"):
            with self.subTest(state=state):
                p = self.waiting_pod()
                status = {"state": {"waiting": {"reason": "CrashLoopBackOff"}},
                          "lastState": {"terminated": {"reason": "StartError",
                              "startedAt": "1970-01-01T00:00:00Z",
                              "message": "RuntimeImageInstalling"}}}
                if state == "running":
                    status["state"] = {"running": {}}
                elif state == "previously-started":
                    status["lastState"]["terminated"]["startedAt"] = "2026-10-16T18:00:00Z"
                else:
                    status["lastState"]["terminated"]["reason"] = "Error"
                p["status"]["containerStatuses"] = [status]
                with self.assertRaises(ce.Failure):
                    ce.blocked_pod_evidence(row("Deferred", blockedPods=[self.blocked()]), [p], 2, [])

    def test_annotation_or_fixture_label_alone_is_not_waiting_proof(self):
        p = pod(ready=False)
        p["metadata"]["annotations"]["fixture/reason"] = "RuntimeImageInstalling"
        record = row("Deferred", blockedPods=[self.blocked()])
        with self.assertRaises(ce.Failure):
            ce.blocked_pod_evidence(record, [p], 2, [])

    def test_wrong_uid_name_node_and_pinned_generation_refused(self):
        for field, value in (("uid", "other"), ("name", "other"), ("node", "other"),
                             ("namespace", "other"), ("pinnedGeneration", 1)):
            with self.subTest(field=field):
                blocked = self.blocked()
                blocked[field] = value
                with self.assertRaises(ce.Failure):
                    ce.blocked_pod_evidence(row("Deferred", blockedPods=[blocked]),
                                            [self.waiting_pod()], 2, [])

    def test_excluded_requires_actual_nonrunning_bound_pod_and_uid_scoped_exclusion(self):
        p = self.waiting_pod()
        p["status"]["containerStatuses"] = []
        blocked = self.blocked("NodeExcluded")
        excluded = [{"name": "real-owned-node", "uid": "real-host-uid"}]
        self.assertEqual(ce.blocked_pod_evidence(row("Deferred", blockedPods=[blocked]),
                                                [p], 2, excluded), blocked)
        with self.assertRaises(ce.Failure):
            ce.blocked_pod_evidence(row("Deferred", blockedPods=[blocked]), [p], 2, [])

    def test_failed_or_complete_is_not_deferred(self):
        for phase in ("Failed", "Complete", "Rolling"):
            with self.assertRaises(ce.Failure):
                ce.blocked_pod_evidence(row(phase, blockedPods=[self.blocked()]),
                                        [self.waiting_pod()], 2, [])

    def admission_case(self):
        w = workload()
        w["spec"]["template"].setdefault("spec", {})["nodeName"] = "excluded-node"
        w["status"] = {"conditions": [{"type": "ReplicaFailure", "status": "True", "message":
            'admission webhook "pods.brewlet.sh" denied the request: NoCompatibleRuntime: bound node'}]}
        record = row("Deferred", message="replacement Pod admission refused: NoCompatibleRuntime")
        return record, w, [{"uid": "excluded-uid", "name": "excluded-node"}]

    def test_admission_denied_bound_replacement_is_genuine_deferral(self):
        record, w, excluded = self.admission_case()
        evidence = ce.admission_denied_evidence(record, w, [pod()], 3, excluded)
        self.assertEqual(evidence["node"], "excluded-node")
        self.assertEqual(evidence["retainedPods"][0]["pinnedGenerations"], [2])

    def test_admission_denied_evidence_rejects_unproven_denials(self):
        record, w, excluded = self.admission_case()
        cases = {
            "admitted target pin": (record, w, [pod()], 2, excluded),
            "not excluded": (record, w, [pod()], 3, [{"uid": "x", "name": "other"}]),
            "failed": (dict(record, phase="Failed"), w, [pod()], 3, excluded),
            "foreign denial": (record, {**w, "status": {"conditions": [dict(
                w["status"]["conditions"][0], message="NoCompatibleRuntime elsewhere")]}},
                [pod()], 3, excluded),
        }
        for name, args in cases.items():
            with self.subTest(name), self.assertRaises(ce.Failure):
                ce.admission_denied_evidence(*args)


class APIRequestTests(unittest.TestCase):
    def node(self):
        return {"apiVersion": "v1", "kind": "Node",
                "metadata": meta("control-cas-" + RUN + "-node", "test-node"),
                "spec": {"unschedulable": True}}

    def test_real_put_path_preserves_uid_and_resource_version(self):
        obj = self.node()
        path, body = ce.cas_request(obj, RUN, "test-node", "real-owned-node", "changed")
        self.assertEqual(path, "/api/v1/nodes/control-cas-" + RUN + "-node")
        self.assertEqual(body["metadata"]["uid"], "test-node")
        self.assertEqual(body["metadata"]["resourceVersion"], "37")
        self.assertEqual(body["metadata"]["annotations"][ce.PROBE], "changed")
        self.assertNotIn("annotations", obj["metadata"])
        self.assertNotIn("status", body)

    def test_replacement_uid_rejected_before_network(self):
        obj = self.node()
        with self.assertRaises(ce.Failure):
            ce.cas_request(obj, RUN, "prior-uid", "real-owned-node", "changed")

    def test_foreign_ownership_and_node_names_rejected(self):
        for mutation in ("owner", "name", "live"):
            obj = self.node()
            if mutation == "owner":
                obj["metadata"]["labels"][ce.OWNER] = "foreign"
            elif mutation == "name":
                obj["metadata"]["name"] = "arbitrary-node"
            live = obj["metadata"]["name"] if mutation == "live" else "real-owned-node"
            with self.assertRaises(ce.Failure):
                ce.cas_request(obj, RUN, "test-node", live, "changed")

    def test_real_host_identity_is_never_accepted_for_synthetic_probe(self):
        for key in ("providerID", "systemUUID"):
            obj = self.node()
            if key == "providerID":
                obj["spec"][key] = "real-provider-host"
            else:
                obj["status"] = {"nodeInfo": {key: "real-host"}}
            with self.assertRaises(ce.Failure):
                ce.cas_request(obj, RUN, "test-node", "real-owned-node", "changed")

    def test_no_claim_or_runtime_state_mutation(self):
        for area in ("labels", "annotations"):
            for key in ("brewlet.sh/owner-uid", "brewlet.sh/runtime.test",
                        "brewlet.sh/runtime-images", "brewlet.sh/cleanup-complete"):
                with self.subTest(area=area, key=key):
                    obj = self.node()
                    obj["metadata"].setdefault(area, {})[key] = "state"
                    with self.assertRaises(ce.Failure):
                        ce.cas_request(obj, RUN, "test-node", "real-owned-node", "changed")

    def test_missing_real_resource_version_refused(self):
        obj = self.node()
        del obj["metadata"]["resourceVersion"]
        with self.assertRaises(ce.Failure):
            ce.cas_request(obj, RUN, "test-node", "real-owned-node", "changed")


class CASSetupTests(unittest.TestCase):
    def test_setup_retries_only_conflicts_with_fresh_validated_node(self):
        first = {"kind": "Node", "metadata": meta("control-cas-" + RUN + "-node", UID),
                 "spec": {"unschedulable": True}}
        first["metadata"]["annotations"] = {ce.PROBE: "original"}
        fresh = copy.deepcopy(first)
        fresh["metadata"]["resourceVersion"] = "38"
        h = SimpleNamespace(cluster="fixture", namespace="base", control_namespace="system",
                            run_id=RUN, node="real-owned-node", result={},
                            apply=Mock(return_value=first),
                            get=Mock(side_effect=[first, fresh]),
                            kubectl=Mock(side_effect=[
                                SimpleNamespace(returncode=1, stderr="Error (Conflict): modified"),
                                SimpleNamespace(returncode=0, stderr="")]))

        class SetupObserved(Exception):
            pass

        def wait(description, predicate, timeout):
            self.assertEqual(timeout, 30)
            self.assertFalse(predicate())
            _, stale = predicate()
            self.assertEqual(stale["metadata"]["resourceVersion"], "38")
            self.assertEqual(stale["metadata"]["annotations"][ce.PROBE], "stale")
            raise SetupObserved()

        h.wait = wait
        with self.assertRaises(SetupObserved):
            ce.ControlEdges(h).api_cas()
        bodies = [json.loads(c.kwargs["input"]) for c in h.kubectl.call_args_list]
        self.assertEqual([b["metadata"]["resourceVersion"] for b in bodies], ["37", "38"])

    def test_setup_refuses_unrelated_errors_and_replaced_nodes(self):
        for refusal in ("Forbidden", "replacement"):
            with self.subTest(refusal=refusal):
                obj = {"kind": "Node",
                       "metadata": meta("control-cas-" + RUN + "-node", UID),
                       "spec": {"unschedulable": True}}
                obj["metadata"]["annotations"] = {ce.PROBE: "original"}
                current = copy.deepcopy(obj)
                if refusal == "replacement":
                    current["metadata"]["uid"] = "new-uid"
                h = SimpleNamespace(cluster="fixture", namespace="base",
                                    control_namespace="system", run_id=RUN, node="real-owned-node", result={},
                                    apply=Mock(return_value=obj), get=Mock(return_value=current),
                                    kubectl=Mock(return_value=SimpleNamespace(
                                        returncode=1, stderr="Forbidden")))
                h.wait = lambda description, predicate, timeout: predicate()
                with self.assertRaises(ce.Failure):
                    ce.ControlEdges(h).api_cas()
                if refusal == "replacement":
                    h.kubectl.assert_not_called()


class ControlDeletionTests(unittest.TestCase):
    def harness(self):
        name = "control-cas-" + RUN + "-node"
        obj = {"kind": "Node", "metadata": meta(name, UID)}
        h = SimpleNamespace(cluster="fixture", namespace="base", control_namespace="system",
                            run_id=RUN, owned={("node", "", name): UID}, result={},
                            get=Mock(return_value=obj), kubectl=Mock())
        h.wait = lambda description, predicate, timeout: predicate()
        return h, name, obj

    def test_conflict_refreshes_version_without_weakening_uid_precondition(self):
        h, name, obj = self.harness()
        fresh = copy.deepcopy(obj)
        fresh["metadata"]["resourceVersion"] = "38"
        h.get.side_effect = [obj, fresh]
        h.kubectl.side_effect = [
            SimpleNamespace(returncode=1, stderr="Error (Conflict): modified"),
            SimpleNamespace(returncode=0, stderr="")]

        def wait(description, predicate, timeout):
            self.assertEqual(timeout, 30)
            self.assertFalse(predicate())
            self.assertTrue(predicate())

        h.wait = wait
        ce.ControlEdges(h).delete_object("Node", name)
        preconditions = [json.loads(c.kwargs["input"])["preconditions"]
                         for c in h.kubectl.call_args_list]
        self.assertEqual(preconditions, [{"uid": UID, "resourceVersion": "37"},
                                         {"uid": UID, "resourceVersion": "38"}])

    def test_replacement_or_foreign_owner_is_not_deleted_after_conflict(self):
        for changed in ("uid", "owner"):
            with self.subTest(changed=changed):
                h, name, obj = self.harness()
                fresh = copy.deepcopy(obj)
                if changed == "uid":
                    fresh["metadata"]["uid"] = "replacement"
                else:
                    fresh["metadata"]["labels"][ce.OWNER] = "foreign"
                h.get.side_effect = [obj, fresh]
                h.kubectl.return_value = SimpleNamespace(returncode=1, stderr="Conflict")

                def wait(description, predicate, timeout):
                    self.assertFalse(predicate())
                    return predicate()

                h.wait = wait
                with self.assertRaises(ce.Failure):
                    ce.ControlEdges(h).delete_object("Node", name)
                h.kubectl.assert_called_once()

    def test_absent_is_complete_and_unrelated_failure_is_not_retried(self):
        h, name, _ = self.harness()
        h.get.return_value = None
        ce.ControlEdges(h).delete_object("Node", name)
        h.kubectl.assert_not_called()
        h, name, _ = self.harness()
        h.kubectl.return_value = SimpleNamespace(returncode=1, stderr="Forbidden")
        with self.assertRaises(ce.Failure):
            ce.ControlEdges(h).delete_object("Node", name)
        h.kubectl.assert_called_once()


class ReleaseCASTests(unittest.TestCase):
    def setUp(self):
        self.config = {"runID": RUN, "node": "real-owned-node", "nodeUID": "real-node-uid",
                   "profileUID": "real-profile-uid", "profile": "real-profile", "generation": 5,
                   "operatorUsername": "system:serviceaccount:owned-system:brewlet-operator"}
        self.before = {"kind": "Node", "metadata": meta(self.config["node"], "real-node-uid")}
        self.before["metadata"]["labels"].update({
            "brewlet.sh/owner-uid": "real-profile-uid", "brewlet.sh/owner-node-uid": "real-node-uid"})
        self.before["metadata"]["annotations"] = {
            "brewlet.sh/owner-name": "real-profile",
            "brewlet.sh/cleanup-complete": "real-profile-uid/5"}
        self.after = copy.deepcopy(self.before)
        for k in ("brewlet.sh/owner-uid", "brewlet.sh/owner-node-uid"):
            del self.after["metadata"]["labels"][k]
        del self.after["metadata"]["annotations"]["brewlet.sh/owner-name"]
        self.request = {"uid": "first-api-request", "operation": "UPDATE",
                    "resource": {"resource": "nodes"}, "oldObject": self.before,
                    "object": self.after,
                    "userInfo": {"username": self.config["operatorUsername"]}}
        self.profile = {
            "metadata": {"uid": "real-profile-uid", "deletionTimestamp": "2026-10-16T18:00:00Z"},
            "status": {"retirement": {"phase": "Teardown", "generation": 5,
                                   "targets": [{"name": "real-owned-node", "uid": "real-node-uid"}]},
                   "conditions": []}}
        self.current = copy.deepcopy(self.before)
        self.events, self.calls = [], []

    def api(self, method, path, data=None):
        self.calls.append((method, path, copy.deepcopy(data)))
        if method == "GET" and "/nodeprofiles/" in path:
            return copy.deepcopy(self.profile)
        if method == "GET":
            return copy.deepcopy(self.current)
        self.assertEqual(method, "PATCH")
        self.assertEqual(data[-1]["path"], "/metadata/annotations/" + ce.pointer(ce.RELEASE_MARKER))
        self.current["metadata"]["annotations"][ce.RELEASE_MARKER] = data[-1]["value"]
        self.current["metadata"]["resourceVersion"] = "38"
        return copy.deepcopy(self.current)

    def engine(self):
        return ce.ReleaseAdmission(self.api, self.events.append)

    def retry(self):
        self.profile["status"]["conditions"] = [{
            "type": "Ready", "status": "False", "reason": "CleanupBlocked",
            "message": 'Operation cannot be fulfilled on nodes "real-owned-node": '
                   "the object has been modified; please apply your changes to the latest version"}]
        request = copy.deepcopy(self.request)
        request["uid"] = "fresh-api-request"
        request["oldObject"] = copy.deepcopy(self.current)
        request["object"]["metadata"]["resourceVersion"] = "38"
        request["object"]["metadata"]["annotations"][ce.RELEASE_MARKER] = (
            self.current["metadata"]["annotations"][ce.RELEASE_MARKER])
        return request

    def test_trigger_is_exact_node_uid_profile_and_release_transition(self):
        self.assertTrue(ce.release_trigger(self.request, self.config))
        for area, key, value in (("oldObject", "uid", "recreated"), ("object", "uid", "recreated"),
                             ("oldObject", "name", "foreign"), ("object", "name", "foreign")):
            req = copy.deepcopy(self.request)
            req[area]["metadata"][key] = value
            self.assertFalse(ce.release_trigger(req, self.config))
        req = copy.deepcopy(self.request)
        req["oldObject"]["metadata"]["labels"]["brewlet.sh/owner-uid"] = "foreign"
        self.assertFalse(ce.release_trigger(req, self.config))
        req = copy.deepcopy(self.request)
        req["object"]["metadata"]["labels"]["brewlet.sh/owner-uid"] = "real-profile-uid"
        self.assertFalse(ce.release_trigger(req, self.config))

    def test_patch_contains_atomic_uid_rv_and_claim_tests_only_one_harmless_write(self):
        obj = copy.deepcopy(self.before)
        operations = ce.release_patch(obj, self.config, "first-api-request")
        self.assertEqual(obj, self.before)
        writes = [v for v in operations if v["op"] != "test"]
        self.assertEqual(len(writes), 1)
        self.assertEqual(writes[0]["op"], "add")
        self.assertEqual(writes[0]["path"], "/metadata/annotations/" + ce.pointer(ce.RELEASE_MARKER))
        self.assertIn({"op": "test", "path": "/metadata/uid", "value": "real-node-uid"}, operations)
        self.assertIn({"op": "test", "path": "/metadata/resourceVersion", "value": "37"}, operations)
        for key in ("brewlet.sh/owner-uid", "brewlet.sh/owner-node-uid"):
            self.assertTrue(any(p["op"] == "test" and p["path"] == "/metadata/labels/" + ce.pointer(key)
                            for p in operations))

    def test_json_pointer_escaping(self):
        self.assertEqual(ce.pointer("domain.test/a~b"), "domain.test~1a~0b")

    def test_admission_container_uses_importable_layout_and_valid_json_entrypoint(self):
        dockerfile = ce.release_dockerfile(RUN)
        self.assertIn("COPY acceptance /acceptance/", dockerfile)
        line = [v for v in dockerfile.splitlines() if v.startswith("ENTRYPOINT ")][0]
        command = json.loads(line[len("ENTRYPOINT "):])
        self.assertEqual(command[:2], ["python3", "-c"])
        self.assertIn("'/acceptance/live-v2'", command[2])
        self.assertIn("control_edges._serve_release_admission()", command[2])
        self.assertNotIn("production_cleanup()", command[2])

    def test_admission_container_layout_imports_control_edges(self):
        with tempfile.TemporaryDirectory() as root:
            for source, target in ce.RELEASE_FIXTURE_FILES:
                path = Path(root) / target
                path.parent.mkdir(parents=True, exist_ok=True)
                shutil.copy2(source, path)
            # Rebase the container's absolute paths onto the copied layout.
            code = ce.RELEASE_IMPORT.replace("'/acceptance/live-v2'", repr(root + "/acceptance/live-v2"))
            result = subprocess.run([sys.executable, "-I", "-c", code], cwd=root,
                                    capture_output=True, text=True, timeout=60)
            self.assertEqual(result.returncode, 0, result.stderr)

    def test_release_interceptor_can_schedule_through_the_startup_fence(self):
        with tempfile.TemporaryDirectory() as root:
            h = fake_harness()
            h.work = Path(root)
            h.profile = "profile"
            h.build, h.load_image, h.wait = Mock(), Mock(), Mock()
            h.kubectl.return_value = SimpleNamespace(returncode=0)

            def write_certificate(command):
                Path(command[command.index("-keyout") + 1]).write_text("key")
                Path(command[command.index("-out") + 1]).write_text("certificate")

            h.run.side_effect = write_certificate
            with patch.object(ce, "_release_config", return_value=self.config):
                ce.before_cleanup(h)
            deployment = next(call.args[0] for call in h.apply.call_args_list
                              if call.args[0]["kind"] == "Deployment")
            spec = deployment["spec"]["template"]["spec"]
            self.assertNotEqual(spec.get("runtimeClassName"), "brewlet")
            self.assertEqual(spec["tolerations"], [{
                "key": ce.FENCE, "operator": "Equal",
                "value": "provisioning", "effect": "NoSchedule",
            }])

    def test_real_release_interceptor_mutates_once_then_requires_conflict_and_fresh_rv(self):
        engine = self.engine()
        allowed, _ = engine.decision(self.request, self.config)
        self.assertTrue(allowed)
        self.assertEqual(self.events[0]["event"], "release-cas-injected")
        self.assertEqual(self.events[0]["requestResourceVersion"], "37")
        self.assertEqual(self.events[0]["patchedResourceVersion"], "38")
        allowed, _ = engine.decision(self.retry(), self.config)
        self.assertTrue(allowed)
        self.assertEqual(self.events[-1]["event"], "release-retry-validated")
        self.assertEqual(len([c for c in self.calls if c[0] == "PATCH"]), 1)
        self.assertEqual(self.before["metadata"]["labels"]["brewlet.sh/owner-uid"], "real-profile-uid")

    def test_same_trigger_after_interceptor_restart_still_does_not_reinject(self):
        self.engine().decision(self.request, self.config)
        self.engine().decision(self.retry(), self.config)
        self.assertEqual(len([c for c in self.calls if c[0] == "PATCH"]), 1)

    def test_dryrun_is_not_real_api_evidence(self):
        self.request["dryRun"] = True
        with self.assertRaises(ce.Failure):
            self.engine().decision(self.request, self.config)
        self.assertFalse(self.calls)

    def test_user_claim_edit_is_not_a_production_operator_release(self):
        self.request["userInfo"]["username"] = "test-admin"
        with self.assertRaises(ce.Failure):
            self.engine().decision(self.request, self.config)
        self.assertFalse(self.calls)

    def test_no_teardown_or_fake_cleanup_receipt_is_never_completed(self):
        for mutation in ("phase", "receipt", "inventory", "capability", "target"):
            with self.subTest(mutation=mutation):
                before, profile = copy.deepcopy(self.before), copy.deepcopy(self.profile)
                if mutation == "phase":
                    profile["status"]["retirement"]["phase"] = "Cleaning"
                elif mutation == "receipt":
                    del before["metadata"]["annotations"]["brewlet.sh/cleanup-complete"]
                elif mutation == "inventory":
                    before["metadata"]["annotations"]["brewlet.sh/runtime-images"] = '{"x":{}}'
                elif mutation == "capability":
                    before["metadata"]["labels"]["brewlet.sh/runtime.test"] = "ready"
                else:
                    profile["status"]["retirement"]["targets"][0]["uid"] = "foreign"
                with self.assertRaises(ce.Failure):
                    ce.release_teardown(profile, before, self.after, self.config)

    def test_frozen_retirement_generation_not_current_spec_is_cleanup_authority(self):
        config = dict(self.config, generation=99)
        self.assertEqual(ce.release_teardown(self.profile, self.before, self.after, config), 5)
        engine = ce.ReleaseAdmission(self.api, self.events.append)
        allowed, _ = engine.decision(self.request, config)
        self.assertTrue(allowed)
        self.assertEqual(self.events[0]["marker"]["retirementGeneration"], 5)

    def test_preexisting_concurrent_rv_change_does_not_count_as_injection(self):
        self.current["metadata"]["resourceVersion"] = "39"
        allowed, message = self.engine().decision(self.request, self.config)
        self.assertTrue(allowed)
        self.assertIn("no injection", message)
        self.assertFalse(self.events)
        self.assertFalse(any(c[0] == "PATCH" for c in self.calls))

    def test_attempted_mutation_without_storage_commit_is_not_success(self):
        def no_commit(method, path, data=None):
            if method == "PATCH":
                return copy.deepcopy(self.before)
            return self.api(method, path, data)
        engine = ce.ReleaseAdmission(no_commit, self.events.append)
        with self.assertRaises(ce.Failure):
            engine.decision(self.request, self.config)
        self.assertFalse(self.events)

    def test_retry_without_real_conflict_checkpoint_is_not_proof(self):
        engine = self.engine()
        engine.decision(self.request, self.config)
        request = self.retry()
        self.profile["status"]["conditions"] = []
        with self.assertRaises(ce.Failure):
            engine.decision(request, self.config)

    def test_retry_with_stale_request_version_is_rejected(self):
        engine = self.engine()
        engine.decision(self.request, self.config)
        req = self.retry()
        req["object"]["metadata"]["resourceVersion"] = "37"
        with self.assertRaises(ce.Failure):
            engine.decision(req, self.config)
        self.assertEqual(len([c for c in self.calls if c[0] == "PATCH"]), 1)

    def test_actual_cas_evidence_requires_conflict_retry_and_eventual_claim_release(self):
        engine = self.engine()
        engine.decision(self.request, self.config)
        req = self.retry()
        engine.decision(req, self.config)
        released = copy.deepcopy(req["object"])
        proof = ce.verify_release_audit(self.events, released, self.config)
        self.assertEqual(proof["firstRealConflict"]["reason"], "CleanupBlocked")
        for mutation in ("no-retry", "two-injections", "claim-remains", "node-replaced",
                         "no-conflict", "wrong-marker"):
            with self.subTest(mutation=mutation):
                rows, node = copy.deepcopy(self.events), copy.deepcopy(released)
                if mutation == "no-retry":
                    rows.pop()
                elif mutation == "two-injections":
                    rows.append(copy.deepcopy(rows[0]))
                elif mutation == "claim-remains":
                    node["metadata"]["labels"]["brewlet.sh/owner-uid"] = "real-profile-uid"
                elif mutation == "node-replaced":
                    node["metadata"]["uid"] = "replacement"
                elif mutation == "no-conflict":
                    rows[1]["conflictCheckpoint"] = []
                else:
                    node["metadata"]["annotations"][ce.RELEASE_MARKER] = "{}"
                with self.assertRaises(ce.Failure):
                    ce.verify_release_audit(rows, node, self.config)

    def test_nonrelease_nested_annotation_patch_never_recurses(self):
        request = copy.deepcopy(self.request)
        request["object"] = copy.deepcopy(self.before)
        request["object"]["metadata"]["annotations"][ce.RELEASE_MARKER] = "instrumentation"
        allowed, _ = self.engine().decision(request, self.config)
        self.assertTrue(allowed)
        self.assertFalse(self.calls)


class ProviderProofTests(unittest.TestCase):
    def test_fixture_labels_without_actual_tls_refusal_do_not_prove_pin(self):
        h = fake_harness()
        h.kubectl.return_value = subprocess.CompletedProcess([], 0, "ordinary worker log", "")
        provider = ce.ProviderPins(ce.ControlEdges(h))
        provider.revision = 4
        self.assertFalse(provider.refused("brewlet.sh/runtime.test"))

    def test_refusal_audit_requires_exact_key_revision_and_request_uid(self):
        h = fake_harness()
        key = "brewlet.sh/runtime.test"
        valid = {"requestUID": "real-review-uid", "revision": 4, "allowed": False,
                 "message": "provider-pinned label refusal: " + key}
        provider = ce.ProviderPins(ce.ControlEdges(h))
        provider.revision = 4
        for mutation in ({"revision": 3}, {"requestUID": ""}, {"allowed": True},
                         {"message": "provider-pinned label refusal: other"}):
            wrong = dict(valid, **mutation)
            h.kubectl.return_value = subprocess.CompletedProcess([], 0, json.dumps(wrong), "")
            self.assertFalse(provider.refused(key))
        h.kubectl.return_value = subprocess.CompletedProcess([], 0, json.dumps(valid), "")
        self.assertEqual(provider.refused(key), valid)
        self.assertEqual(provider.audit, [valid])

    def test_gaps_are_explicit_not_full_acceptance(self):
        self.assertTrue(any("not production claim-release" in s for s in ce.GAPS))
        self.assertTrue(any("RuntimeImageInstalling" in s for s in ce.GAPS))
        self.assertTrue(any("uninstall" in s for s in ce.GAPS))


if __name__ == "__main__":
    unittest.main()
