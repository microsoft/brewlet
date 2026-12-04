"""Offline safeguards only; these do not establish lifecycle acceptance."""

import ast
import copy
from datetime import datetime, timedelta, timezone
import inspect
import json
from pathlib import Path
import subprocess
from types import SimpleNamespace
import unittest
from unittest.mock import Mock, patch

from harness import Failure, OWNER
import lifecycle as l


RUN = "0123456789ab"
CONTAINER = "a" * 64
RUNTIME = l.fixture_id(RUN, "epoch")
NOW = datetime(2026, 10, 16, 18, tzinfo=timezone.utc)


def identity():
    return {"id": RUNTIME, "inventoryUID": "inventory-old", "generation": 9,
            "sourceDigest": "sha256:" + "b" * 64}


def lease():
    return {"taskID": CONTAINER, "namespace": "k8s.io", "runtime": identity()}


def authorization():
    return {**identity(), "profileUID": "profile-uid", "profileGeneration": 3,
            "expiresAt": (NOW - timedelta(seconds=1)).isoformat(), "revoked": False}


def profile():
    return {"apiVersion": "node.brewlet.sh/v1alpha1", "kind": "NodeProfile",
            "metadata": {"name": "private", "uid": "profile-uid",
                         "resourceVersion": "92", "labels": {OWNER: RUN}},
            "spec": {"runtimeImages": [{"id": "fixture-python", "install": "OnDemand"}]},
            "status": {"provisioningGeneration": 3}}


class WorkerRestartTests(unittest.TestCase):
    def orphan_fixture(self):
        base = {"metadata": {"name": "python-old", "uid": "base-pod", "labels": {OWNER: RUN}},
                "status": {"containerStatuses": [{"name": "app", "image": "sha256:" + CONTAINER,
                                                   "state": {"running": {}}}]}}
        fixture = l.Lifecycle.__new__(l.Lifecycle)
        fixture.h = SimpleNamespace(run_id=RUN, namespace="private",
                                    app_images={"python": "fixture@sha256:" + CONTAINER},
                                    initial={"python": {"pod": base}}, get=Mock(return_value=base))
        fixture.inventory = Mock(return_value=RUNTIME)
        fixture.current = Mock(return_value=identity())
        return fixture

    def test_direct_cri_sandbox_declares_systemd_parent_and_shared_pod_pid_namespace(self):
        fixture = self.orphan_fixture()
        fixture.cri_file = Mock(side_effect=Failure("stop before CRI file write"))
        with self.assertRaisesRegex(Failure, "stop before CRI"):
            fixture.orphan_exec_cri(RUNTIME, Mock())
        name, sandbox = fixture.cri_file.call_args.args
        self.assertEqual(name, "sandbox.json")
        self.assertEqual(sandbox["linux"]["cgroup_parent"], "system.slice")
        self.assertEqual(sandbox["linux"]["security_context"]["namespace_options"],
                         {"network": 2, "pid": 0})
        self.assertEqual(sandbox["metadata"]["namespace"], "private")
        self.assertTrue(sandbox["metadata"]["uid"])

    def test_direct_cri_container_declares_its_actual_sandbox_identity(self):
        fixture = self.orphan_fixture()
        fixture.cri_file = Mock(side_effect=["/owned/sandbox.json", Failure("stop before CRI create")])
        with self.assertRaisesRegex(Failure, "stop before CRI"):
            fixture.orphan_exec_cri(RUNTIME, Mock())
        sandbox = fixture.cri_file.call_args_list[0].args[1]
        name, container = fixture.cri_file.call_args_list[1].args
        self.assertEqual(name, "container.json")
        self.assertEqual(container["labels"]["io.kubernetes.pod.uid"], sandbox["metadata"]["uid"])
        self.assertEqual(container["labels"]["io.kubernetes.pod.namespace"], "private")
        self.assertEqual(container["labels"]["io.kubernetes.pod.name"], sandbox["metadata"]["name"])
        self.assertEqual(container["labels"]["io.kubernetes.container.name"], container["metadata"]["name"])
        self.assertEqual(RUNTIME, sandbox["annotations"][
            "runtime-image.brewlet.sh/" + container["metadata"]["name"]])
        self.assertEqual(l.pin(identity()), json.loads(
            sandbox["annotations"]["runtime-generation.brewlet.sh/" + RUNTIME]))
        self.assertTrue(container["linux"]["security_context"]["readonly_rootfs"])
        self.assertEqual(container["image"],
                         {"image": "sha256:" + CONTAINER, "user_specified_image": "fixture@sha256:" + CONTAINER})

    def test_orphan_cri_scope_always_resumes_only_the_exact_owned_kubelet(self):
        fixture = l.Lifecycle.__new__(l.Lifecycle)
        fixture.inventory = Mock(return_value=RUNTIME)
        fixture.guard = Mock()
        fixture.orphan_exec_cri = Mock(side_effect=Failure("controlled orphan failure"))
        results = [
            subprocess.CompletedProcess([], 0, "4321", ""),
            subprocess.CompletedProcess([], 0, "/usr/bin/kubelet", ""),
            subprocess.CompletedProcess([], 0, "4321 (kubelet) " + " ".join(
                ["S"] + ["0"] * 18 + ["98765"]), ""),
            subprocess.CompletedProcess([], 0, "", ""),
            subprocess.CompletedProcess([], 0, "", "")]
        fixture.h = SimpleNamespace(node_exec=Mock(side_effect=results))
        with self.assertRaisesRegex(Failure, "controlled orphan"):
            fixture.orphan_exec()
        signals = fixture.h.node_exec.call_args_list[-2:]
        self.assertEqual([call.args[-1] for call in signals], ["STOP", "CONT"])
        self.assertTrue(all(call.args[-4:-1] == ("4321", "98765", "/usr/bin/kubelet")
                            for call in signals))

    def test_kubelet_pause_rejects_foreign_or_reused_process_identity(self):
        command = l.kubelet_signal_command(4321, "98765", "/usr/bin/kubelet", "STOP")
        self.assertIn("systemctl show kubelet --property=MainPID --value", command[2])
        for args in ((1, "123", "/usr/bin/kubelet", "STOP"),
                     (4321, "1;kill", "/usr/bin/kubelet", "STOP"),
                     (4321, "123", "/usr/bin/containerd", "STOP"),
                     (4321, "123", "/usr/bin/kubelet", "KILL")):
            with self.subTest(args=args), self.assertRaises(Failure):
                l.kubelet_signal_command(*args)

    def test_orphan_pid_observation_uses_kernel_identity_not_exited_task_metadata(self):
        fixture = l.Lifecycle.__new__(l.Lifecycle)
        identities = {4321: {"start": "98765", "executable": "/usr/bin/python3"}}
        def stat(state="S", start="98765"):
            return "4321 (python3) " + " ".join([state] + ["0"] * 18 + [start])
        fixture.h = SimpleNamespace(node_exec=Mock(
            return_value=subprocess.CompletedProcess([], 0, stat(), "")))
        self.assertEqual(fixture.orphan_pids(identities), [4321])
        fixture.h.node_exec.return_value.stdout = stat("Z")
        self.assertEqual(fixture.orphan_pids(identities), [])
        fixture.h.node_exec.return_value.stdout = stat(start="reused")
        with self.assertRaisesRegex(Failure, "PID was reused"):
            fixture.orphan_pids(identities)
        fixture.h.node_exec.side_effect = [
            subprocess.CompletedProcess([], 1, "", "unreadable"),
            subprocess.CompletedProcess([], 1, "", "")]
        with self.assertRaisesRegex(Failure, "evidence unavailable"):
            fixture.orphan_pids(identities)
        fixture.h.node_exec.side_effect = [
            subprocess.CompletedProcess([], 1, "", "gone"),
            subprocess.CompletedProcess([], 0, "", "")]
        self.assertEqual(fixture.orphan_pids(identities), [])

    def test_orphan_signal_requires_exact_pid_start_and_executable(self):
        command = l.orphan_signal_command(4321, "98765", "/usr/local/bin/python3")
        self.assertEqual(command[-3:], ["4321", "98765", "/usr/local/bin/python3"])
        self.assertIn('readlink /proc/$1/exe', command[2])
        self.assertIn('kill -TERM "$1"', command[2])
        for args in ((1, "123", "/bin/python"), (4321, "1;kill", "/bin/python"),
                     (4321, "123", "python")):
            with self.subTest(args=args), self.assertRaises(Failure):
                l.orphan_signal_command(*args)

    def test_recovery_observes_real_stderr_logs_and_requires_fresh_marker(self):
        report = {"complete": True, "retainedTasks": [CONTAINER], "removedTasks": []}
        message = "2026/10/16 runtime-lease-recovery: " + json.dumps(report) + "\n"
        worker = l.Lifecycle.__new__(l.Lifecycle)
        worker.inspect = Mock()
        current = {"cid": "b" * 64, "podUID": "worker-pod"}
        for stream in ("stdout", "stderr"):
            with self.subTest(stream=stream):
                output = {"stdout": "", "stderr": "", stream: message}
                worker.h = SimpleNamespace(node_exec=Mock(
                    return_value=subprocess.CompletedProcess([], 0, **output)))
                self.assertTrue(worker.recovery_log(current, lease()))
                self.assertFalse(worker.recovery_log(current, lease(), after_prefix=message))
        worker.inspect.assert_called_with(current["cid"], pod_uid="worker-pod")

    def fixture(self):
        worker = l.Lifecycle.__new__(l.Lifecycle)
        worker.profile_uid = "profile-uid"
        worker.guard = Mock()
        current = profile()
        current["metadata"]["generation"] = 3
        container = {"name": "provisioner", "env": [
            {"name": "BREWLET_PROFILE_UID", "value": "profile-uid"},
            {"name": "BREWLET_PROFILE_GENERATION", "value": "3"},
            {"name": "BREWLET_MODE", "value": "provisioning"}]}
        pod = {"metadata": {"name": "worker", "uid": "worker-pod", "ownerReferences": [
            {"kind": "DaemonSet", "name": "worker-ds", "uid": "ds-uid", "controller": True}]},
               "spec": {"nodeName": "private-node", "containers": [container]},
               "status": {"containerStatuses": [{"name": "provisioner",
                   "containerID": "containerd://" + CONTAINER, "state": {"running": {}}}]}}
        ds = {"metadata": {"uid": "ds-uid", "ownerReferences": [
            {"kind": "NodeProfile", "uid": "profile-uid", "controller": True}]}}
        worker.h = SimpleNamespace(run_id=RUN, profile="private", node="private-node",
                                   control_namespace="private-system")
        worker.h.get = Mock(side_effect=lambda kind, *args, **kwargs:
                            current if kind == "nodeprofile" else
                            {"items": [pod]} if kind == "pods" else ds)
        worker.inspect = Mock(return_value={"info": {"pid": 1234}})
        def node_exec(*args):
            output = ("/brewlet-node\n" if args[0] == "readlink" else
                      "1234 (brewlet-node) " + " ".join(["S"] + ["0"] * 18 + ["98765"])
                      if args[0] == "cat" else "")
            return subprocess.CompletedProcess(args, 0, output, "")
        worker.h.node_exec = Mock(side_effect=node_exec)
        return worker, pod, ds

    def test_successor_wait_retries_stopped_or_previous_container(self):
        worker, pod, _ = self.fixture()
        self.assertFalse(worker.worker_if_running(CONTAINER))
        worker.inspect.assert_not_called()
        pod["status"]["containerStatuses"][0]["state"] = {"terminated": {"exitCode": 1}}
        self.assertFalse(worker.worker_if_running(CONTAINER))
        worker.inspect.assert_not_called()
        with self.assertRaisesRegex(Failure, "not actually running"):
            worker.worker()

    def test_successor_selection_uses_one_pod_snapshot_and_checks_owner_chain(self):
        worker, pod, ds = self.fixture()
        successor = "b" * 64
        pod["status"]["containerStatuses"][0]["containerID"] = "containerd://" + successor
        result = worker.worker_if_running(CONTAINER)
        self.assertEqual(result["cid"], successor)
        self.assertEqual(result["podUID"], "worker-pod")
        self.assertEqual(result["start"], "98765")
        self.assertEqual(sum(call.args[0] == "pods" for call in worker.h.get.call_args_list), 1)
        ds["metadata"]["uid"] = "foreign-ds"
        with self.assertRaisesRegex(Failure, "ownership chain changed"):
            worker.worker_if_running(CONTAINER)


class EpochTests(unittest.TestCase):
    def test_fixture_ids_do_not_overlap_base_or_other_invocations(self):
        for purpose in l.PREFIXES:
            value = l.fixture_id(RUN, purpose)
            self.assertLessEqual(len(value), 55)
            self.assertNotIn(value, ("fixture-python", "fixture-java", "fixture-node", "fixture-dotnet"))
            self.assertNotEqual(value, l.fixture_id("ffffffffffff", purpose))
        for run in ("", "../../outside", "A" * 12, "a" * 64):
            with self.subTest(run=run), self.assertRaises(Failure):
                l.fixture_id(run, "epoch")

    def test_epoch_identity_rejects_unsafe_paths_and_fake_generations(self):
        for key, values in (
            ("id", ("fixture-python", "../escape", RUNTIME + "/root", None)),
            ("inventoryUID", ("../escape", "", "a/b", "a b", None)),
            ("generation", (0, -1, True, "1", 1.0, None))):
            for value in values:
                with self.subTest(key=key, value=value), self.assertRaises(Failure):
                    l.root_path(dict(identity(), **{key: value}))
        self.assertEqual(l.root_path(identity()),
                         f"/opt/brewlet/runtimes/{RUNTIME}/inventory-old/9")

    def test_recreation_compares_uids_not_cross_epoch_generations(self):
        old = identity()
        new = dict(old, inventoryUID="inventory-new", generation=1)
        self.assertEqual(l.recreated(old, new),
                         {"id": RUNTIME, "inventoryUID": "inventory-old", "generation": 9,
                          "digest": "sha256:" + "b" * 64})
        for bad in (dict(new, inventoryUID="inventory-old"), dict(new, generation=2),
                    dict(new, id=l.fixture_id(RUN, "cold"))):
            with self.subTest(bad=bad), self.assertRaises(Failure):
                l.recreated(old, bad)


class IdleTTLTests(unittest.TestCase):
    def fixture(self):
        fixture = l.Lifecycle.__new__(l.Lifecycle)
        fixture.exists = Mock(return_value=True)
        fixture.current = Mock(return_value=identity())
        fixture.h = SimpleNamespace(namespace="private", get=Mock(return_value={}),
                                    lease=Mock(return_value=lease()), node_snapshot=Mock(),
                                    advertised=Mock())
        return fixture

    def node(self, label="ready", **changes):
        runtime = identity()
        detail = {"install": "OnDemand", "state": "ready", "installed": True,
                  "inventoryUID": runtime["inventoryUID"], "generation": runtime["generation"],
                  "digest": runtime["sourceDigest"]}
        detail.update(changes)
        labels = {} if label is None else {"brewlet.sh/runtime." + RUNTIME: label}
        return {"metadata": {"labels": labels, "annotations": {
            "brewlet.sh/runtime-images": json.dumps({RUNTIME: detail})}}}

    def run_hold(self, fixture):
        clock = SimpleNamespace(now=0)
        with patch.object(l, "IDLE_TTL", 2), patch.object(l, "IDLE_ADVERTISEMENT_GRACE", 4), \
             patch.object(l.time, "monotonic", side_effect=lambda: clock.now), \
             patch.object(l.time, "sleep", side_effect=lambda duration: setattr(
                 clock, "now", clock.now + duration)):
            return fixture.hold_idle_runtime(RUNTIME, "held", lease())

    def test_mode_transition_waits_for_current_ondemand_profile_authority(self):
        fixture = self.fixture()
        detail = json.loads(self.node()["metadata"]["annotations"]["brewlet.sh/runtime-images"])[RUNTIME]
        fixture.h.advertised.return_value = dict(detail, install="Eager")
        auth = {**identity(), "digest": identity()["sourceDigest"], "profileGeneration": 7,
                "install": "OnDemand", "state": "ready", "revoked": False,
                "expiresAt": (datetime.now(timezone.utc) + timedelta(minutes=5)).isoformat()}
        fixture.auth = Mock(return_value=auth)
        self.assertFalse(fixture.warm_on_demand(RUNTIME, identity(), 8, "held", lease()))
        fixture.h.advertised.return_value = detail
        self.assertFalse(fixture.warm_on_demand(RUNTIME, identity(), 8, "held", lease()))
        auth["profileGeneration"] = 8
        self.assertEqual(fixture.warm_on_demand(RUNTIME, identity(), 8, "held", lease()), detail)
        fixture.h.lease.return_value = dict(lease(), taskID="f" * 64)
        with self.assertRaisesRegex(Failure, "exact CRI task"):
            fixture.warm_on_demand(RUNTIME, identity(), 8, "held", lease())
        fixture.h.lease.return_value = lease()
        fixture.exists.return_value = False
        with self.assertRaisesRegex(Failure, "removed an existing installation"):
            fixture.warm_on_demand(RUNTIME, identity(), 8, "held", lease())

    def test_brief_capability_withdrawal_keeps_checking_real_root_and_lease(self):
        fixture = self.fixture()
        fixture.h.node_snapshot.side_effect = [
            self.node(), self.node(None), self.node(), self.node()]
        self.assertEqual(self.run_hold(fixture), 1)
        self.assertEqual(fixture.exists.call_count, 4)
        self.assertEqual(fixture.h.lease.call_count, 4)

        fixture = self.fixture()
        fixture.h.node_snapshot.return_value = self.node(None)
        fixture.exists.side_effect = [True, False]
        with self.assertRaisesRegex(Failure, "removed the root"):
            self.run_hold(fixture)

        fixture = self.fixture()
        fixture.h.node_snapshot.return_value = self.node(None)
        fixture.h.lease.side_effect = [lease(), dict(lease(), taskID="f" * 64)]
        with self.assertRaisesRegex(Failure, "exact CRI task"):
            self.run_hold(fixture)

    def test_persistent_or_inconsistent_advertisement_still_fails(self):
        fixture = self.fixture()
        fixture.h.node_snapshot.return_value = self.node(None)
        with self.assertRaisesRegex(Failure, "readiness was not confirmed"):
            self.run_hold(fixture)
        self.assertEqual(fixture.h.lease.call_count, 3)

        fixture = self.fixture()
        fixture.h.node_snapshot.side_effect = [self.node(None), self.node(None), self.node(), self.node()]
        with self.assertRaisesRegex(Failure, "readiness was not confirmed"):
            self.run_hold(fixture)

        fixture = self.fixture()
        fixture.h.node_snapshot.return_value = self.node("available")
        with self.assertRaisesRegex(Failure, "advertisement changed.*available"):
            self.run_hold(fixture)


class ProfileSafetyTests(unittest.TestCase):
    def test_profile_replacement_preserves_base_uid_and_resource_version(self):
        original = profile()
        value = l.profile_update(original, RUN, "profile-uid", {RUNTIME: None},
                                 {RUNTIME: {"id": RUNTIME, "install": "OnDemand"}})
        self.assertEqual(original, profile(), "builder mutated its input")
        self.assertEqual(value["metadata"], original["metadata"])
        self.assertEqual(value["status"], original["status"])
        self.assertEqual(value["spec"]["runtimeImages"][0], original["spec"]["runtimeImages"][0])
        self.assertEqual(value["metadata"]["resourceVersion"], "92")
        entry = value["spec"]["runtimeImages"][1]
        removed = l.profile_update(value, RUN, "profile-uid", {RUNTIME: entry}, {RUNTIME: None})
        self.assertEqual(removed, original)

    def test_replaced_foreign_deleting_and_unversioned_profiles_rejected(self):
        for mutate in (
            lambda p: p["metadata"].update(uid="replacement"),
            lambda p: p["metadata"].update(resourceVersion=""),
            lambda p: p["metadata"].update(deletionTimestamp="now"),
            lambda p: p["metadata"]["labels"].update({OWNER: "ffffffffffff"})):
            value = profile()
            mutate(value)
            with self.assertRaises(Failure):
                l.profile_update(value, RUN, "profile-uid", {RUNTIME: None},
                                 {RUNTIME: {"id": RUNTIME}})

    def test_never_overwrites_base_foreign_or_concurrently_edited_entries(self):
        for rid in ("fixture-python", l.fixture_id("ffffffffffff", "epoch")):
            with self.subTest(rid=rid), self.assertRaises(Failure):
                l.profile_update(profile(), RUN, "profile-uid", {rid: None}, {rid: None})
        value = profile()
        value["spec"]["runtimeImages"].append({"id": RUNTIME, "install": "Eager"})
        with self.assertRaises(Failure):
            l.profile_update(value, RUN, "profile-uid",
                             {RUNTIME: {"id": RUNTIME, "install": "OnDemand"}}, {RUNTIME: None})
        with self.assertRaises(Failure):
            l.profile_update(profile(), RUN, "profile-uid", {}, {RUNTIME: None})

    def test_uid_scoped_finalization_refuses_another_epoch_before_read_or_mutation(self):
        h = SimpleNamespace(run_id=RUN, profile="private",
                            owned={("nodeprofile", "", "private"): "profile-uid"},
                            wait=Mock(), get=Mock(), node_exec=Mock())
        fixture = l.Lifecycle(h)
        fixture.inventories[RUNTIME] = {"uid": "inventory-new", "deleted": False}
        with self.assertRaises(Failure):
            fixture.finalize(RUNTIME, identity())
        h.wait.assert_not_called()
        h.get.assert_not_called()
        h.node_exec.assert_not_called()

    def test_dedicated_pod_pin_is_keyed_by_its_selected_runtime(self):
        applied = []
        h = SimpleNamespace(run_id=RUN, namespace="ns", profile="private",
                            owned={("nodeprofile", "", "private"): "profile-uid"},
                            pod=lambda name, language, **kwargs: {
                                "metadata": {"name": name, "annotations": {
                                    "runtime-image.brewlet.sh/app": "fixture-python"}},
                                "spec": {"containers": [{"name": "app", "readinessProbe": {}}]}},
                            apply=lambda obj: (applied.append(obj),
                                               h.owned.__setitem__(("pod", "ns", obj["metadata"]["name"]), "uid")))
        fixture = l.Lifecycle(h)
        fixture.pod(RUNTIME, "old-epoch-pin", pin=l.pin(identity()))
        annotations = applied[0]["metadata"]["annotations"]
        self.assertEqual(RUNTIME, annotations["runtime-image.brewlet.sh/app"])
        self.assertEqual(l.pin(identity()),
                         json.loads(annotations["runtime-generation.brewlet.sh/" + RUNTIME]))
        self.assertNotIn("runtime-generation.brewlet.sh/fixture-python", annotations)

    def test_retired_generation_is_revoked_in_its_own_epoch_before_collection(self):
        h = SimpleNamespace(run_id=RUN, profile="private",
                            owned={("nodeprofile", "", "private"): "profile-uid"},
                            wait=Mock())
        fixture = l.Lifecycle(h)
        fixture.guard = Mock()
        built = []
        fixture.replace_owned = Mock(side_effect=lambda kind, name, uid, build:
                                     built.append(build({"spec": {"revokedGenerations": [7]}})))
        fixture.inventories[RUNTIME] = {"uid": "inventory-new", "deleted": False}
        with self.assertRaises(Failure):
            fixture.revoke_generation(RUNTIME, identity())
        fixture.replace_owned.assert_not_called()
        fixture.inventories[RUNTIME]["uid"] = identity()["inventoryUID"]
        fixture.revoke_generation(RUNTIME, identity())
        self.assertEqual([7, identity()["generation"]], built[0]["spec"]["revokedGenerations"])
        h.wait.assert_called_once()

    def test_pinned_inventory_deletion_must_be_refused_for_the_live_pod(self):
        denial = ("RuntimeImageReferenced: RuntimeImage x cannot be deleted while workloads "
                  "pin its generations: Pod ns/life-epoch-old (generation 1)")
        for returncode, stderr, ok in ((1, denial, True), (0, "", False),
                                       (1, denial.replace("life-epoch-old", "other"), False)):
            with self.subTest(returncode=returncode, stderr=stderr):
                h = SimpleNamespace(run_id=RUN, namespace="ns", profile="private",
                                    owned={("nodeprofile", "", "private"): "profile-uid"},
                                    kubectl=Mock(return_value=SimpleNamespace(
                                        returncode=returncode, stderr=stderr)),
                                    get=Mock(return_value={"metadata": {}}))
                fixture = l.Lifecycle(h)
                if ok:
                    fixture.refused_deletion(RUNTIME, "life-epoch-old")
                else:
                    with self.assertRaises(Failure):
                        fixture.refused_deletion(RUNTIME, "life-epoch-old")
                self.assertEqual(["All"], json.loads(h.kubectl.call_args.kwargs["input"])["dryRun"])

    def test_failed_profile_replace_never_updates_local_ownership_tracking(self):
        h = SimpleNamespace(run_id=RUN, profile="private",
                            owned={("nodeprofile", "", "private"): "profile-uid"},
                            get=Mock(return_value=profile()),
                            kubectl=Mock(side_effect=Failure("409 conflict")), wait=Mock())
        fixture = l.Lifecycle(h)
        fixture.guard = Mock()
        with self.assertRaises(Failure):
            fixture.edit_profile({RUNTIME: {"id": RUNTIME, "install": "OnDemand"}})
        self.assertEqual(fixture.entries, {})
        args, kwargs = h.kubectl.call_args
        self.assertEqual(args, ("replace", "-f", "-", "-o", "json"))
        self.assertEqual(json.loads(kwargs["input"])["metadata"]["resourceVersion"], "92")
        h.wait.assert_not_called()

    def test_resource_version_conflicts_reread_and_preserve_new_uid_fences(self):
        h = SimpleNamespace(run_id=RUN, profile="private",
                            owned={("nodeprofile", "", "private"): "profile-uid"},
                            get=Mock(), kubectl=Mock())
        fixture = l.Lifecycle(h)
        fixture.guard = Mock()
        first, newer = profile(), profile()
        newer["metadata"]["resourceVersion"] = "93"
        h.get.side_effect = [first, newer]
        h.kubectl.side_effect = [
            SimpleNamespace(returncode=1, stderr="Error from server (Conflict): changed"),
            SimpleNamespace(returncode=0, stdout=json.dumps(newer))]
        with patch.object(l.time, "sleep"):
            result = fixture.replace_owned("nodeprofile", "private", "profile-uid",
                                            lambda current: current)
        self.assertEqual(result["metadata"]["resourceVersion"], "93")
        sent = [json.loads(call.kwargs["input"])["metadata"]["resourceVersion"]
                for call in h.kubectl.call_args_list]
        self.assertEqual(sent, ["92", "93"])
        replaced = profile()
        replaced["metadata"]["uid"] = "foreign-recreated"
        h.get.side_effect = [first, replaced]
        h.kubectl.reset_mock()
        h.kubectl.side_effect = [
            SimpleNamespace(returncode=1, stderr="Error from server (Conflict): changed")]
        with patch.object(l.time, "sleep"), self.assertRaises(Failure):
            fixture.replace_owned("nodeprofile", "private", "profile-uid", lambda value: value)
        self.assertEqual(h.kubectl.call_count, 1)


class ExpiryTests(unittest.TestCase):
    def test_gc_timing_uses_positive_production_configuration_without_zero_grace(self):
        for value, expected in (("20s", 20), ("2s", 2), ("1h", 3600),
                                ("1m", 60), ("500ms", 0.5), ("0.5s", 0.5)):
            with self.subTest(value=value):
                self.assertEqual(l.duration_seconds(value), expected)
        for value in ("0s", "-1s", "inf", "", "1", None, "nan", "1d"):
            with self.subTest(value=value), self.assertRaises(Failure):
                l.duration_seconds(value)
        h = SimpleNamespace(run_id=RUN, profile="private", timeout=600,
                            owned={("nodeprofile", "", "private"): "profile-uid"})
        fixture = l.Lifecycle(h)
        worker = {"cid": CONTAINER, "gcSettings": {
            "BREWLET_GC_GRACE": "20s", "BREWLET_GC_SWEEP_INTERVAL": "2s"}}
        self.assertEqual(fixture.gc_timing(worker)["graceSeconds"], 20)
        with self.assertRaises(Failure):
            fixture.gc_timing({"cid": CONTAINER, "gcSettings": {}})
        worker["gcSettings"]["BREWLET_GC_GRACE"] = "0s"
        with self.assertRaises(Failure):
            fixture.gc_timing(worker)

    def test_expiry_requires_unchanged_real_record_stopped_renewal_and_elapsed_time(self):
        record = authorization()
        proof = l.expiry_proof(record, copy.deepcopy(record), NOW, elapsed=301.2, stopped=True)
        self.assertEqual(proof["realElapsedSeconds"], 301.2)
        for kwargs in (
            {"stopped": False}, {"elapsed": 0},
            {"observed_at": NOW - timedelta(seconds=5)},
            {"observed_at": NOW.replace(tzinfo=None)},
            {"after": dict(record, expiresAt=(NOW + timedelta(minutes=5)).isoformat())}):
            options = dict(before=record, after=copy.deepcopy(record), observed_at=NOW,
                           elapsed=301, stopped=True)
            options.update(kwargs)
            with self.subTest(kwargs=kwargs), self.assertRaises(Failure):
                l.expiry_proof(**options)
        revoked = dict(record, revoked=True)
        with self.assertRaises(Failure):
            l.expiry_proof(revoked, revoked, NOW, elapsed=301, stopped=True)

    def test_missing_timezone_or_malformed_expiry_rejected(self):
        for value in (None, "", "tomorrow", "2026-10-16T18:00:00", 42):
            with self.subTest(value=value), self.assertRaises(Failure):
                l.timestamp(value)

    def test_live_path_uses_real_time_and_no_protected_record_writes(self):
        source = Path(l.__file__).read_text()
        tree = ast.parse(source)
        calls = [node for node in ast.walk(tree) if isinstance(node, ast.Call)]
        forbidden = {"clock_settime", "utime", "settimeofday", "freeze_time", "mock", "patch"}
        for call in calls:
            name = call.func.attr if isinstance(call.func, ast.Attribute) else (
                call.func.id if isinstance(call.func, ast.Name) else "")
            self.assertNotIn(name, forbidden)
        self.assertNotIn("write_text", source)
        self.assertNotIn("write_bytes", source)
        self.assertNotIn("finalizers] =", source)
        expiry = inspect.getsource(l.Lifecycle.expiry_and_recovery)
        suspension = inspect.getsource(l.Lifecycle.stop_renewal_outside_start_locks)
        self.assertIn('signal_command(worker["pid"], worker["start"], "/brewlet-node", "STOP")', suspension)
        self.assertIn("self.stop_renewal_outside_start_locks(worker, rid)", expiry)
        self.assertIn('signal_command(worker["pid"], worker["start"], "/brewlet-node", "CONT")', expiry)
        self.assertIn("datetime.now(timezone.utc)", expiry)
        self.assertIn("initial == observed", expiry)
        self.assertIn('self.rotate(rid, "after")', expiry)
        self.assertIn("finally:", expiry)


class ExpirySuspensionTests(unittest.TestCase):
    def fixture(self, outcomes):
        fixture = object.__new__(l.Lifecycle)
        calls, results = [], iter(outcomes)

        def execute(*args, **kwargs):
            calls.append(args)
            return SimpleNamespace(returncode=next(results) if args[0] == "flock" else 0,
                                   stderr="probe error")

        fixture.h = SimpleNamespace(node_exec=execute, result={})
        fixture.guard = Mock()
        fixture.worker_stopped = Mock(return_value=True)
        worker = {"pid": 4321, "start": "123456"}
        return fixture, worker, calls

    def test_busy_start_lock_resumes_before_retry_and_only_free_locks_remain_paused(self):
        fixture, worker, calls = self.fixture([1, 0])
        with patch.object(l.time, "sleep"):
            fixture.stop_renewal_outside_start_locks(worker, RUNTIME)
        signals = [call[-1] for call in calls if call[0] == "sh"]
        self.assertEqual(signals, ["STOP", "CONT", "STOP"])
        probes = [call for call in calls if call[0] == "flock"]
        self.assertEqual(probes[0], (
            "flock", "--nonblock", "--shared", "/var/lib/brewlet/layers/.consumers-lock",
            "flock", "--nonblock", "--exclusive", l.STORE + "/.locks/" + RUNTIME, "true"))
        self.assertEqual(fixture.h.result["expirySuspension"]["attempts"], 2)
        self.assertTrue(fixture.h.result["expirySuspension"]["outsideStartLocks"])

    def test_exhausted_or_failed_lock_inspection_never_leaves_renewal_paused(self):
        for outcomes in ([1] * 10, [2]):
            with self.subTest(outcomes=outcomes):
                fixture, worker, calls = self.fixture(outcomes)
                with patch.object(l.time, "sleep"), self.assertRaises(Failure):
                    fixture.stop_renewal_outside_start_locks(worker, RUNTIME)
                signals = [call[-1] for call in calls if call[0] == "sh"]
                self.assertEqual(signals[-1], "CONT")
                self.assertEqual(signals.count("STOP"), signals.count("CONT"))
                self.assertNotIn("expirySuspension", fixture.h.result)


class ProcessAndReferenceTests(unittest.TestCase):
    def test_only_exact_owned_cid_and_exec_are_signal_targets(self):
        self.assertEqual(l.task_command("terminate-main", CONTAINER),
                         ["ctr", "-n", "k8s.io", "tasks", "kill", "--signal", "SIGTERM", CONTAINER])
        command = l.task_command("terminate-exec", CONTAINER, exec_id="life-exec-" + RUN)
        self.assertEqual(command[-1], CONTAINER)
        self.assertIn("--exec-id", command)
        self.assertNotIn("--all", command)
        for value in ("app", CONTAINER[:12], CONTAINER + ";kill 1", "", None):
            with self.subTest(value=value), self.assertRaises(Failure):
                l.task_command("terminate-main", value)
        for value in ("foreign", "life-exec-../../", "", None):
            with self.subTest(value=value), self.assertRaises(Failure):
                l.task_command("terminate-exec", CONTAINER, exec_id=value)

    def test_pause_checks_pid_starttime_and_exact_executable(self):
        command = l.signal_command(4321, "123456", "/brewlet-node", "STOP")
        self.assertEqual(command[-4:], ["4321", "123456", "/brewlet-node", "STOP"])
        self.assertIn("readlink /proc/$1/exe", command[2])
        self.assertIn('test "$(printf', command[2])
        self.assertIn('kill -"$4" "$1"', command[2])
        for args in ((1, "123", "/brewlet-node", "STOP"),
                     (True, "123", "/brewlet-node", "STOP"),
                     (4321, "1;kill", "/brewlet-node", "STOP"),
                     (4321, "123", "/usr/bin/python", "STOP"),
                     (4321, "123", "/brewlet-node", "KILL")):
            with self.subTest(args=args), self.assertRaises(Failure):
                l.signal_command(*args)

    def test_detached_exec_uses_real_shim_rpc_and_explicit_nonroot_identity(self):
        command = l.exec_command(CONTAINER, "life-exec-" + RUN)
        self.assertEqual(command[:6], ["ctr", "-n", "k8s.io", "tasks", "exec", "--exec-id"])
        self.assertEqual(command[command.index("--user") + 1], "65532:65532")
        self.assertIn("--detach", command)
        self.assertEqual(command[-4:], [CONTAINER, "python3", "-c", l.MAIN])
        with self.assertRaises(Failure):
            l.exec_command("app-name", "life-exec-" + RUN)
        with self.assertRaises(Failure):
            l.exec_command(CONTAINER, "../foreign-exec")

    def test_daemon_restart_requires_service_pid_start_identity_and_containerd_binary(self):
        command = l.daemon_restart_command(4321, "123456", "/usr/local/bin/containerd")
        self.assertEqual(command[-3:], ["4321", "123456", "/usr/local/bin/containerd"])
        self.assertIn('systemctl show containerd --property=MainPID --value', command[2])
        self.assertIn('readlink /proc/$1/exe', command[2])
        self.assertIn('systemctl restart containerd', command[2])
        for args in ((1, "123", "/usr/bin/containerd"),
                     (4321, "1;kill", "/usr/bin/containerd"),
                     (4321, "123", "/usr/bin/kubelet")):
            with self.subTest(args=args), self.assertRaises(Failure):
                l.daemon_restart_command(*args)

    def test_daemon_signal_is_guarded_by_exact_service_binary_and_starttime(self):
        command = l.daemon_signal_command(4321, "123456", "/usr/local/bin/containerd", "STOP")
        self.assertEqual(command[-4:], ["4321", "123456", "/usr/local/bin/containerd", "STOP"])
        self.assertIn('systemctl show containerd --property=MainPID --value', command[2])
        self.assertIn('readlink /proc/$1/exe', command[2])
        for args in ((1, "123", "/usr/bin/containerd", "STOP"),
                     (4321, "1;kill", "/usr/bin/containerd", "STOP"),
                     (4321, "123", "/usr/bin/kubelet", "STOP"),
                     (4321, "123", "/usr/bin/containerd", "KILL")):
            with self.subTest(args=args), self.assertRaises(Failure):
                l.daemon_signal_command(*args)

    def test_signal_guard_rejects_reused_or_foreign_pid_without_sending_signal(self):
        # Read-only failure before kill: this PID is this test's shell child,
        # never /brewlet-node. No cluster, Docker, or host service is accessed.
        command = l.signal_command(2147483647, "123", "/brewlet-node", "STOP")
        result = subprocess.run(command, text=True, capture_output=True, check=False)
        self.assertNotEqual(result.returncode, 0)

    def test_lease_requires_exact_task_namespace_epoch_generation_and_digest(self):
        self.assertEqual(l.validate_lease(lease(), identity(), CONTAINER), lease())
        mutations = (
            lambda v: v.update(taskID="b" * 64),
            lambda v: v.update(namespace="foreign"),
            lambda v: v["runtime"].update(inventoryUID="new-epoch"),
            lambda v: v["runtime"].update(generation=1),
            lambda v: v["runtime"].update(sourceDigest="sha256:" + "c" * 64))
        for mutation in mutations:
            value = lease()
            mutation(value)
            with self.assertRaises(Failure):
                l.validate_lease(value, identity(), CONTAINER)

    def test_reference_proof_requires_live_exec_actual_main_state_and_exact_mount(self):
        mount = "lowerdir=" + l.root_path(identity()) + "/rootfs,/app-cache"
        good = dict(main_exited=True, exec_pids=[5432], mountinfo=[mount])
        self.assertTrue(l.retained_refs(lease(), identity(), CONTAINER, **good)["mountReferenced"])
        self.assertFalse(l.retained_refs(lease(), identity(), CONTAINER,
                                        **dict(good, main_exited=False))["mainExited"])
        for patch in ({"main_exited": None}, {"exec_pids": []}, {"exec_pids": [1]},
                      {"mountinfo": []}, {"mountinfo": [mount.replace("/9/", "/8/")]},
                      {"mountinfo": [mount.replace("/rootfs", "/rootfs-other")]}):
            with self.subTest(patch=patch), self.assertRaises(Failure):
                l.retained_refs(lease(), identity(), CONTAINER, **dict(good, **patch))

    def test_fresh_recovery_proof_requires_complete_actual_task_identity_sets(self):
        report = {"retainedTasks": [CONTAINER], "removedTasks": [], "complete": True}
        proof = l.recovery_proof(report, identity(), CONTAINER, retained=True)
        self.assertTrue(proof["retained"])
        self.assertEqual(proof["observation"], report)
        for value in (None, {}, {"error": "incomplete task evidence", **report},
                      dict(report, complete=False),
                      dict(report, retainedTasks=[]),
                      dict(report, retainedTasks=[CONTAINER, CONTAINER]),
                      dict(report, retainedTasks=["foreign-pid"]),
                      dict(report, removedTasks=[CONTAINER])):
            with self.subTest(value=value), self.assertRaises(Failure):
                l.recovery_proof(value, identity(), CONTAINER, retained=True)
        self.assertFalse(l.recovery_proof({"retainedTasks": [], "removedTasks": [CONTAINER],
                                          "complete": True},
                                         identity(), CONTAINER, retained=False)["retained"])
        self.assertTrue(l.recovery_proof(dict(report, removedTasks=None),
                                         identity(), CONTAINER, retained=True)["retained"])
        with self.assertRaises(Failure):
            l.recovery_proof(report, identity(), CONTAINER, retained=False)

    def test_recovery_marker_must_come_from_exact_fresh_worker_container_logs(self):
        h = SimpleNamespace(run_id=RUN, profile="private",
                            owned={("nodeprofile", "", "private"): "profile-uid"},
                            node_exec=Mock())
        fixture = l.Lifecycle(h)
        fixture.inspect = Mock()
        worker = {"cid": "c" * 64, "podUID": "real-worker-pod"}
        report = {"retainedTasks": [CONTAINER], "removedTasks": [], "complete": True}
        h.node_exec.return_value = SimpleNamespace(
            stdout="2026/10/16 12:00:00 runtime-lease-recovery: " + json.dumps(report), stderr="")
        self.assertTrue(fixture.recovery_log(worker, lease())["retained"])
        fixture.inspect.assert_called_once_with("c" * 64, pod_uid="real-worker-pod")
        h.node_exec.assert_called_once_with("crictl", "logs", "c" * 64)
        for output in ("", "unrelated error", "runtime-lease-recovery: " + json.dumps(
                dict(report, retainedTasks=["b" * 64])),
                "runtime-lease-recovery: " + json.dumps(dict(report, complete=False))):
            h.node_exec.return_value = SimpleNamespace(stdout=output, stderr="")
            self.assertFalse(fixture.recovery_log(worker, lease()))
        h.node_exec.return_value = SimpleNamespace(
            stdout="runtime-lease-recovery: " + json.dumps(dict(report, removedTasks=[CONTAINER])), stderr="")
        with self.assertRaises(Failure):
            fixture.recovery_log(worker, lease())
        prefix = "old runtime-lease-recovery: " + json.dumps(report) + "\n"
        h.node_exec.return_value = SimpleNamespace(stdout=prefix, stderr="")
        self.assertFalse(fixture.recovery_log(worker, lease(), after_prefix=prefix))
        h.node_exec.return_value = SimpleNamespace(
            stdout=prefix + "new runtime-lease-recovery: " + json.dumps(report), stderr="")
        self.assertTrue(fixture.recovery_log(worker, lease(), after_prefix=prefix)["retained"])
        h.node_exec.return_value = SimpleNamespace(stdout="rotated-log\n", stderr="")
        with self.assertRaises(Failure):
            fixture.recovery_log(worker, lease(), after_prefix=prefix)

    def test_uncertainty_injection_requires_real_api_timeout_and_fresh_recovery(self):
        source = inspect.getsource(l.Lifecycle.uncertain_runtime_evidence)
        self.assertIn('require_owned(obj, self.h.run_id, self.pods[name])', source)
        self.assertIn('daemon_signal_command(pid, start, executable, "STOP")', source)
        self.assertIn('finally:', source)
        self.assertIn('daemon_signal_command(pid, start, executable, "CONT")', source)
        self.assertIn('after_prefix=prefix', source)
        self.assertIn('unavailable.returncode == 124', source)
        self.assertIn('response.get("gone") is False and not response.get("error")', source)
        self.assertIn('"--brewlet-evidence"', source)
        self.assertNotIn("SIGKILL", source)
        self.assertNotIn("killall", source)
        self.assertNotIn("pkill", source)

    def test_callbacks_do_not_execute_at_import_or_claim_shim_crash_reconstruction(self):
        tree = ast.parse(Path(l.__file__).read_text())
        for node in tree.body:
            if isinstance(node, ast.Expr) and isinstance(node.value, ast.Call):
                self.fail("import performs a top-level operation")
        callback = inspect.getsource(l.Lifecycle.execute)
        self.assertIn('"shimCrashReconstructionVerified": False', callback)
        self.assertIn('"fullAcceptance": False', callback)
        self.assertNotIn("skip", callback)


if __name__ == "__main__":
    unittest.main()
