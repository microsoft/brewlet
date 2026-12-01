"""Exercise generation pins across real workload revisions and rollback."""

import json

from harness import IDS, OWNER, require, require_owned


APP = "acceptance.brewlet.test/revision-pin"
REVISION = "acceptance.brewlet.test/revision"
PIN_PREFIX = "runtime-generation.brewlet.sh/"
OWNER_PREFIX = "runtime-owner.brewlet.sh/"


def _pin(metadata, language):
    return {
        "id": IDS[language],
        "inventoryUID": metadata["inventoryUID"],
        "generation": metadata["generation"],
        "digest": metadata["sourceDigest"],
    }


def _controller_uid(obj, kind):
    owners = [owner for owner in obj.get("metadata", {}).get("ownerReferences", [])
              if owner.get("controller") is True and owner.get("kind") == kind]
    return owners[0].get("uid") if len(owners) == 1 else None


def _ready(pod):
    return (not pod["metadata"].get("deletionTimestamp")
            and pod.get("status", {}).get("phase") == "Running"
            and any(condition.get("type") == "Ready" and condition.get("status") == "True"
                    for condition in pod.get("status", {}).get("conditions", [])))


def _deployment(h, name, uid):
    obj = h.get("deployment", name, h.namespace, absent=True)
    if obj is None:
        return False
    require_owned(obj, h.run_id, uid)
    spec, status = obj["spec"], obj.get("status", {})
    replicas = spec.get("replicas", 1)
    if (status.get("observedGeneration", 0) < obj["metadata"]["generation"]
            or status.get("replicas", 0) != replicas
            or status.get("updatedReplicas", 0) != replicas
            or status.get("readyReplicas", 0) != replicas
            or status.get("availableReplicas", 0) != replicas):
        return False
    return obj


def _replicasets(h, deployment_uid):
    objects = h.get("replicasets", namespace=h.namespace)["items"]
    result = []
    for obj in objects:
        if _controller_uid(obj, "Deployment") != deployment_uid:
            continue
        require_owned(obj, h.run_id)
        result.append(obj)
    return result


def _pods(h, name, replica_set_uid):
    objects = h.get("pods", namespace=h.namespace)["items"]
    result = []
    for obj in objects:
        labels = obj.get("metadata", {}).get("labels", {})
        if labels.get(APP) != name or _controller_uid(obj, "ReplicaSet") != replica_set_uid:
            continue
        require_owned(obj, h.run_id)
        if _ready(obj):
            result.append(obj)
    return result


def _snapshot(h, state, marker, expected_pin, replica_set_uid=None, previous_pod_uid=None):
    deployment = _deployment(h, state["name"], state["deploymentUID"])
    if not deployment:
        return False
    matches = [
        obj for obj in _replicasets(h, state["deploymentUID"])
        if obj["spec"]["template"].get("metadata", {}).get("annotations", {}).get(REVISION) == marker
        and (replica_set_uid is None or obj["metadata"]["uid"] == replica_set_uid)
    ]
    if not matches:
        return False
    require(len(matches) == 1, "revision marker matched multiple owned ReplicaSets")
    replica_set = matches[0]
    pin_key = PIN_PREFIX + state["runtimeID"]
    owner_key = OWNER_PREFIX + state["runtimeID"]
    annotations = replica_set["metadata"].get("annotations", {})
    if pin_key not in annotations or owner_key not in annotations:
        return False
    require(json.loads(annotations[pin_key]) == expected_pin,
            "ReplicaSet pin does not match the expected runtime generation")
    require(annotations[owner_key] == state["deploymentUID"],
            "ReplicaSet owner binding does not match its Deployment UID")
    replicas = deployment["spec"].get("replicas", 1)
    pods = _pods(h, state["name"], replica_set["metadata"]["uid"])
    if len(pods) != replicas or any(pod["metadata"]["uid"] == previous_pod_uid for pod in pods):
        return False
    for pod in pods:
        pod_pin = pod.get("metadata", {}).get("annotations", {}).get(pin_key)
        if pod_pin is None:
            return False
        require(json.loads(pod_pin) == expected_pin,
                "Pod pin does not match its ReplicaSet generation")
    return {"deployment": deployment, "replicaSet": replica_set, "pods": pods}


def _assert_leases(h, snapshot, expected_pin):
    for pod in snapshot["pods"]:
        lease = h.lease(pod)
        require(lease["runtime"]["inventoryUID"] == expected_pin["inventoryUID"]
                and lease["runtime"]["generation"] == expected_pin["generation"],
                "running Pod lease does not use its revision's pinned generation")


def begin(h, language):
    name = "revision-pins-" + h.run_id
    labels = {OWNER: h.run_id, APP: name}
    pod = h.pod(name, language)
    annotations = dict(pod["metadata"]["annotations"])
    annotations[REVISION] = "one"
    manifest = {
        "apiVersion": "apps/v1",
        "kind": "Deployment",
        "metadata": {"name": name, "namespace": h.namespace, "labels": {OWNER: h.run_id}},
        "spec": {
            "replicas": 1,
            "revisionHistoryLimit": 5,
            "selector": {"matchLabels": {OWNER: h.run_id, APP: name}},
            "template": {"metadata": {"labels": labels, "annotations": annotations},
                         "spec": pod["spec"]},
        },
    }
    deployment = h.apply(manifest)
    state = {"name": name, "language": language, "runtimeID": IDS[language],
             "deploymentUID": deployment["metadata"]["uid"], "manifest": manifest}
    old_pin = _pin(h.initial[language]["metadata"], language)
    initial = h.wait("generation-1 Deployment revision is running",
                     lambda: _snapshot(h, state, "one", old_pin))
    old_revision = initial["replicaSet"]["metadata"].get("annotations", {}).get(
        "deployment.kubernetes.io/revision")
    require(old_revision and old_revision.isdecimal(),
            "initial Deployment ReplicaSet has no Kubernetes revision number")
    _assert_leases(h, initial, old_pin)
    state.update(oldReplicaSetUID=initial["replicaSet"]["metadata"]["uid"],
                 oldRevision=old_revision, oldPin=old_pin)
    return state


def rotate_and_rollback(h, state, target_metadata):
    language = state["language"]
    new_pin = _pin(target_metadata, language)

    replacement = _snapshot(h, state, "one", state["oldPin"],
                            replica_set_uid=state["oldReplicaSetUID"])
    require(bool(replacement), "original pinned Deployment revision is not running after rotation")
    old_pod = replacement["pods"][0]
    old_pod_name = old_pod["metadata"]["name"]
    h.owned[("pod", h.namespace, old_pod_name)] = old_pod["metadata"]["uid"]
    h.delete("pod", old_pod_name, h.namespace, grace_seconds=1)
    replaced = h.wait("replacement Pod retains its old revision pin",
                      lambda: _snapshot(h, state, "one", state["oldPin"],
                                        replica_set_uid=state["oldReplicaSetUID"],
                                        previous_pod_uid=old_pod["metadata"]["uid"]))
    _assert_leases(h, replaced, state["oldPin"])

    updated = json.loads(json.dumps(state["manifest"]))
    updated["spec"]["template"]["metadata"]["annotations"][REVISION] = "two"
    h.apply(updated)
    forward = h.wait("new Deployment revision pins the rotated generation",
                     lambda: _snapshot(h, state, "two", new_pin))
    _assert_leases(h, forward, new_pin)
    new_revision = forward["replicaSet"]["metadata"].get("annotations", {}).get(
        "deployment.kubernetes.io/revision")
    require(new_revision and new_revision.isdecimal() and new_revision != state["oldRevision"],
            "forward rollout did not create a distinct Deployment revision")

    h.kubectl("-n", h.namespace, "rollout", "undo", "deployment", state["name"],
              "--to-revision=" + state["oldRevision"])
    restored = h.wait("Deployment undo reuses the retained generation-1 ReplicaSet",
                      lambda: _snapshot(h, state, "one", state["oldPin"],
                                        replica_set_uid=state["oldReplicaSetUID"]))
    _assert_leases(h, restored, state["oldPin"])
    require(restored["replicaSet"]["metadata"]["uid"] == state["oldReplicaSetUID"],
            "Deployment undo recreated the old revision instead of reusing its pinned ReplicaSet")
    deployment_annotations = restored["deployment"]["metadata"].get("annotations", {})
    require(not any(key.startswith((PIN_PREFIX, OWNER_PREFIX)) for key in deployment_annotations),
            "Deployment retained copied revision pin or owner annotations after rollout undo")
    h.delete("deployment", state["name"], h.namespace)
    h.wait("revision pin workload is removed", lambda:
           h.get("deployment", state["name"], h.namespace, absent=True) is None)
    h.wait("revision pin workload Pods are removed", lambda:
           not any(pod.get("metadata", {}).get("labels", {}).get(APP) == state["name"]
                   for pod in h.get("pods", namespace=h.namespace)["items"]))
    pin_key = PIN_PREFIX + state["runtimeID"]
    h.wait("revision pin workload ReplicaSets are removed", lambda:
           not any(pin_key in obj.get("metadata", {}).get("annotations", {})
                   for obj in h.get("replicasets", namespace=h.namespace)["items"]))
    h.record("revision pin survives rotation, replacement, forward rollout and Deployment undo",
             {"deploymentUID": state["deploymentUID"],
              "generation1ReplicaSetUID": state["oldReplicaSetUID"],
              "generation1Pin": state["oldPin"],
              "generation1ReplacementPodUID": replaced["pods"][0]["metadata"]["uid"],
              "generation2ReplicaSetUID": forward["replicaSet"]["metadata"]["uid"],
              "generation2Pin": new_pin,
              "generation2Revision": new_revision,
              "rollbackReplicaSetUID": restored["replicaSet"]["metadata"]["uid"],
              "rollbackPodUID": restored["pods"][0]["metadata"]["uid"]})
