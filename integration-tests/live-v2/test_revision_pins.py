"""Offline safeguards only; these do not establish live revision-pin acceptance."""

import copy
import json
from types import SimpleNamespace
import unittest
from unittest.mock import Mock

from harness import IDS, OWNER, Failure
import revision_pins as rp


RUN = "0123456789ab"
NS = "owned-ns"
LANGUAGE = "python"
RUNTIME = IDS[LANGUAGE]
NAME = "revision-pins-" + RUN
DEPLOYMENT_UID = "deployment-uid"
PIN_KEY = rp.PIN_PREFIX + RUNTIME
OWNER_KEY = rp.OWNER_PREFIX + RUNTIME


def metadata(generation):
    return {"inventoryUID": "inventory", "generation": generation,
            "sourceDigest": "sha256:" + str(generation) * 64}


def pin(generation):
    return rp._pin(metadata(generation), LANGUAGE)


def wait(description, predicate, timeout=None):
    result = predicate()
    if not result:
        raise Failure("timed out: " + description)
    return result


class Cluster:
    """A minimal Deployment controller with admission-style revision pins."""

    def __init__(self):
        self.generation = 1
        self.initial_revision = "1"
        self.forward_revision = "2"
        self.copied_annotations = False
        self.deployment = None
        self.replica_sets = []
        self.pods = []
        self.counter = 0
        self.h = SimpleNamespace(
            run_id=RUN, namespace=NS, owned={}, initial={LANGUAGE: {"metadata": metadata(1)}},
            pod=lambda name, language: {"metadata": {"name": name, "annotations": {
                "runtime-image.brewlet.sh/app": IDS[language]}}, "spec": {"containers": []}},
            apply=self.apply, get=self.get, wait=wait, lease=self.lease,
            delete=Mock(side_effect=self.delete), kubectl=Mock(side_effect=self.undo), record=Mock())

    def uid(self, prefix):
        self.counter += 1
        return prefix + "-" + str(self.counter)

    def deployment_object(self, generation, annotations=None):
        return {"metadata": {"name": NAME, "namespace": NS, "uid": DEPLOYMENT_UID,
                             "generation": generation, "labels": {OWNER: RUN},
                             "annotations": annotations or {}},
                "spec": {"replicas": 1},
                "status": {"observedGeneration": generation, "replicas": 1, "updatedReplicas": 1,
                           "readyReplicas": 1, "availableReplicas": 1}}

    def replica_set(self, marker, revision):
        replica_set = {"metadata": {"uid": self.uid("rs"), "labels": {OWNER: RUN},
                                    "ownerReferences": [{"controller": True, "kind": "Deployment",
                                                         "uid": DEPLOYMENT_UID}],
                                    "annotations": {PIN_KEY: json.dumps(pin(self.generation)),
                                                    OWNER_KEY: DEPLOYMENT_UID,
                                                    "deployment.kubernetes.io/revision": revision}},
                       "spec": {"template": {"metadata": {"annotations": {rp.REVISION: marker}}}}}
        self.replica_sets.append(replica_set)
        return replica_set

    def run_pod(self, replica_set):
        uid = self.uid("pod")
        self.pods = [pod for pod in self.pods if pod["metadata"]["ownerReferences"][0]["uid"]
                     == replica_set["metadata"]["uid"]]
        self.pods.append({"metadata": {
            "name": NAME + "-" + uid, "uid": uid, "labels": {OWNER: RUN, rp.APP: NAME},
            "ownerReferences": [{"controller": True, "kind": "ReplicaSet",
                                 "uid": replica_set["metadata"]["uid"]}],
            "annotations": {PIN_KEY: replica_set["metadata"]["annotations"][PIN_KEY]}},
            "status": {"phase": "Running", "conditions": [{"type": "Ready", "status": "True"}]}})

    def apply(self, manifest):
        marker = manifest["spec"]["template"]["metadata"]["annotations"][rp.REVISION]
        if self.deployment is None:
            self.deployment = self.deployment_object(1)
            self.run_pod(self.replica_set(marker, self.initial_revision))
        else:
            self.deployment = self.deployment_object(2)
            self.run_pod(self.replica_set(marker, self.forward_revision))
        return copy.deepcopy(self.deployment)

    def delete(self, kind, name, namespace, *, grace_seconds=None):
        if kind == "pod":
            pod = next(pod for pod in self.pods if pod["metadata"]["name"] == name)
            owner = pod["metadata"]["ownerReferences"][0]["uid"]
            self.pods.remove(pod)
            self.run_pod(next(rs for rs in self.replica_sets if rs["metadata"]["uid"] == owner))
        else:
            self.deployment, self.replica_sets, self.pods = None, [], []

    def undo(self, *args, **kwargs):
        revision = args[-1].removeprefix("--to-revision=")
        target = next(rs for rs in self.replica_sets
                      if rs["metadata"]["annotations"]["deployment.kubernetes.io/revision"] == revision)
        annotations = {PIN_KEY: target["metadata"]["annotations"][PIN_KEY]} if self.copied_annotations else {}
        self.deployment = self.deployment_object(3, annotations)
        self.run_pod(target)

    def get(self, kind, name=None, namespace=None, absent=False):
        if kind == "deployment":
            return copy.deepcopy(self.deployment)
        return {"items": copy.deepcopy(self.replica_sets if kind == "replicasets" else self.pods)}

    def lease(self, pod):
        runtime = json.loads(pod["metadata"]["annotations"][PIN_KEY])
        return {"runtime": {"inventoryUID": runtime["inventoryUID"], "generation": runtime["generation"]}}


class SnapshotTests(unittest.TestCase):
    def setUp(self):
        self.cluster = Cluster()
        self.state = rp.begin(self.cluster.h, LANGUAGE)

    def snapshot(self, **kwargs):
        return rp._snapshot(self.cluster.h, self.state, "one", pin(1), **kwargs)

    def test_foreign_controller_revisions_and_unready_pods_are_not_selected(self):
        foreign = copy.deepcopy(self.cluster.replica_sets[0])
        foreign["metadata"].update(uid="foreign-rs", labels={OWNER: "fedcba987654"})
        foreign["metadata"]["ownerReferences"][0]["uid"] = "foreign-deployment"
        self.cluster.replica_sets.append(foreign)
        self.assertEqual(self.state["oldReplicaSetUID"],
                         self.snapshot()["replicaSet"]["metadata"]["uid"])
        self.assertFalse(self.snapshot(replica_set_uid="other-rs"))
        for change in ({"deletionTimestamp": "now"}, {"phase": "Pending"}, {"ready": "False"}):
            with self.subTest(change=change):
                cluster = Cluster()
                state = rp.begin(cluster.h, LANGUAGE)
                pod = cluster.pods[0]
                if "deletionTimestamp" in change:
                    pod["metadata"]["deletionTimestamp"] = change["deletionTimestamp"]
                elif "phase" in change:
                    pod["status"]["phase"] = change["phase"]
                else:
                    pod["status"]["conditions"][0]["status"] = change["ready"]
                self.assertFalse(rp._snapshot(cluster.h, state, "one", pin(1)))

    def test_snapshot_waits_for_convergence_pins_and_a_replacement_pod(self):
        previous = self.cluster.pods[0]["metadata"]["uid"]
        self.assertFalse(self.snapshot(previous_pod_uid=previous))
        self.cluster.deployment["status"]["observedGeneration"] = 0
        self.assertFalse(self.snapshot())
        self.cluster.deployment["status"]["observedGeneration"] = 1
        for container, key in ((self.cluster.replica_sets[0], PIN_KEY),
                               (self.cluster.replica_sets[0], OWNER_KEY),
                               (self.cluster.pods[0], PIN_KEY)):
            with self.subTest(key=key, kind=container["metadata"]["uid"]):
                value = container["metadata"]["annotations"].pop(key)
                self.assertFalse(self.snapshot())
                container["metadata"]["annotations"][key] = value
        self.assertTrue(self.snapshot())

    def test_wrong_pin_owner_binding_ownership_or_ambiguous_revision_is_refused(self):
        def replica_set_pin(cluster):
            cluster.replica_sets[0]["metadata"]["annotations"][PIN_KEY] = json.dumps(pin(2))

        def owner_binding(cluster):
            cluster.replica_sets[0]["metadata"]["annotations"][OWNER_KEY] = "other-deployment"

        def pod_pin(cluster):
            cluster.pods[0]["metadata"]["annotations"][PIN_KEY] = json.dumps(pin(2))

        def foreign_replica_set(cluster):
            cluster.replica_sets[0]["metadata"]["labels"][OWNER] = "fedcba987654"

        def duplicate_marker(cluster):
            duplicate = copy.deepcopy(cluster.replica_sets[0])
            duplicate["metadata"]["uid"] = "duplicate-rs"
            cluster.replica_sets.append(duplicate)

        for mutate in (replica_set_pin, owner_binding, pod_pin, foreign_replica_set, duplicate_marker):
            with self.subTest(mutate=mutate.__name__):
                cluster = Cluster()
                state = rp.begin(cluster.h, LANGUAGE)
                mutate(cluster)
                with self.assertRaises(Failure):
                    rp._snapshot(cluster.h, state, "one", pin(1))


class RevisionFlowTests(unittest.TestCase):
    def test_begin_requires_a_numbered_revision_and_pinned_leases(self):
        cluster = Cluster()
        state = rp.begin(cluster.h, LANGUAGE)
        self.assertEqual(("1", pin(1)), (state["oldRevision"], state["oldPin"]))
        for revision in ("", "one"):
            with self.subTest(revision=revision), self.assertRaises(Failure):
                cluster = Cluster()
                cluster.initial_revision = revision
                rp.begin(cluster.h, LANGUAGE)
        cluster = Cluster()
        cluster.h.lease = lambda pod: {"runtime": {"inventoryUID": "inventory", "generation": 2}}
        with self.assertRaises(Failure):
            rp.begin(cluster.h, LANGUAGE)

    def test_rollout_undo_reuses_the_pinned_revision_without_copied_annotations(self):
        cluster = Cluster()
        state = rp.begin(cluster.h, LANGUAGE)
        old_pod = cluster.pods[0]["metadata"]
        cluster.generation = 2
        rp.rotate_and_rollback(cluster.h, state, metadata(2))
        cluster.h.delete.assert_any_call("pod", old_pod["name"], NS, grace_seconds=1)
        self.assertEqual(old_pod["uid"], cluster.h.owned[("pod", NS, old_pod["name"])])
        cluster.h.kubectl.assert_called_once_with(
            "-n", NS, "rollout", "undo", "deployment", NAME, "--to-revision=1")
        evidence = cluster.h.record.call_args.args[1]
        self.assertEqual(state["oldReplicaSetUID"], evidence["rollbackReplicaSetUID"])
        self.assertEqual((pin(1), pin(2), "2"), (evidence["generation1Pin"], evidence["generation2Pin"],
                                                 evidence["generation2Revision"]))
        self.assertNotIn(old_pod["uid"], (evidence["generation1ReplacementPodUID"],
                                          evidence["rollbackPodUID"]))

        for change in ({"copied_annotations": True}, {"forward_revision": "1"}):
            with self.subTest(change=change):
                cluster = Cluster()
                state = rp.begin(cluster.h, LANGUAGE)
                cluster.generation = 2
                for key, value in change.items():
                    setattr(cluster, key, value)
                with self.assertRaises(Failure):
                    rp.rotate_and_rollback(cluster.h, state, metadata(2))
                cluster.h.record.assert_not_called()


if __name__ == "__main__":
    unittest.main()
