// Package provisioner implements the exclusive, freshly fenced runtime writer.
package provisioner

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"slices"
	"time"

	containerd "github.com/containerd/containerd/v2/client"
	api "github.com/microsoft/brewlet/kubernetes/api/v1alpha1"
	"github.com/microsoft/brewlet/kubernetes/policy"
	"github.com/microsoft/brewlet/pkg/control"
	"github.com/microsoft/brewlet/pkg/node"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// Installer only acquires approved runtime bytes; it cannot publish current.
type Installer interface {
	Stage(context.Context, *api.RuntimeImage, string) (string, node.Metadata, error)
}
type RuntimePlatformValidator interface {
	ValidatePlatforms(context.Context, *api.RuntimeImage, []ocispec.Platform) error
}
type Baseline interface{ Validate(context.Context) error }
type Activation interface {
	Ensure(context.Context, string, func(context.Context) error) error
	Restore(context.Context, func(context.Context) error) error
}

// errHostRestarting marks a failed check on a host whose containerd and kubelet
// share a service that is down or still starting.
var errHostRestarting = errors.New("host service is restarting")

// hostRestartGrace bounds how long a restarting host stays advertised.
const hostRestartGrace = 2 * time.Minute

type Worker struct {
	Client                 client.Client
	Reader                 client.Reader
	Authority              control.Authority
	Store                  *node.Store
	Installer              Installer
	Baseline               Baseline
	AllowedMirrorHosts     []string
	checkedMutable         map[string]bool
	Activation             Activation
	Evidence               node.Evidence
	lastSweep              time.Time
	Metrics                *Metrics
	CacheDir               string
	CacheHostPath          string
	Tasks                  *containerd.Client
	lastBindingPublication time.Time
	lastBindingInspection  time.Time
	lastBindings           []node.RuntimeBinding
	GCGrace                time.Duration
	GCSweepInterval        time.Duration
	Platforms              RuntimePlatformValidator
	platformProofs         map[string]string
	hostDownSince          time.Time
}

func (w *Worker) check(ctx context.Context) (*control.Snapshot, error) {
	if w.Reader == nil || w.Client == nil || w.Store == nil {
		return nil, fmt.Errorf("worker dependencies missing")
	}
	return control.Check(ctx, w.Reader, w.Authority)
}
func (w *Worker) runtime(ctx context.Context, id string) (*api.RuntimeImage, error) {
	r := new(api.RuntimeImage)
	if err := w.Reader.Get(ctx, client.ObjectKey{Name: id}, r); err != nil {
		return nil, err
	}
	if !policy.Approved(r) {
		if pendingApproval(r) {
			return r, &node.Error{Reason: "RuntimeImageUpdating", Detail: "awaiting allocated approval for " + id}
		}
		return nil, &node.Error{Reason: "RuntimeImageRevoked", Detail: id}
	}
	recorded := false
	for _, target := range r.Status.RevocationTargets {
		if target.NodeUID == w.Authority.NodeUID && target.ProfileUID == w.Authority.ProfileUID && target.NodeName == w.Authority.NodeName && target.ProfileName == w.Authority.ProfileName && !target.Resolved && target.Generation == r.Status.Generation && target.Digest == r.Status.Digest {
			recorded = true
			break
		}
	}
	if !recorded {
		return nil, fmt.Errorf("ownership-fence-failed: runtime target obligation not durably recorded for %s", id)
	}
	return r, nil
}
func authorization(r *api.RuntimeImage, a control.Authority, entry api.RuntimeEntry, state string) node.Authorization {
	auth := node.Authorization{ID: r.Name, InventoryUID: string(r.UID), Generation: r.Status.Generation, Digest: r.Status.Digest, ProfileUID: string(a.ProfileUID), ProfileGeneration: a.Generation, ExpiresAt: time.Now().Add(5 * time.Minute).UTC(), Install: entry.Install, State: state}
	// Retained generations stay startable for revisions pinned to them;
	// revocations are carried forward so a node never substitutes them.
	for _, g := range r.Status.History {
		switch {
		case r.GenerationRevoked(g.Generation):
			auth.RevokedGenerations = append(auth.RevokedGenerations, g.Generation)
		case g.Generation != r.Status.Generation:
			auth.Generations = append(auth.Generations, node.AuthorizedGeneration{Generation: g.Generation, Digest: g.Digest})
		}
	}
	for _, g := range r.Spec.RevokedGenerations {
		if !slices.Contains(auth.RevokedGenerations, g) {
			auth.RevokedGenerations = append(auth.RevokedGenerations, g)
		}
	}
	slices.Sort(auth.RevokedGenerations)
	return auth
}

// revokedTargetState keeps a runtime whose target is revoked schedulable for
// revisions pinned to a retained, unrevoked generation, in either install mode.
func revokedTargetState(auth node.Authorization) string {
	for _, generation := range auth.Generations {
		if !auth.GenerationRevoked(generation.Generation) {
			return "available"
		}
	}
	return "failed"
}

// targetRequested reports a pending install of the approved target, either
// unpinned or pinned to the target generation.
func targetRequested(requests []node.Request, id string, target int64) bool {
	return slices.ContainsFunc(requests, func(q node.Request) bool {
		return q.ID == id && (q.Generation == 0 || q.Generation == target)
	})
}

// historicalRuntime returns r rewritten to an approved, retained generation
// so the installer stages that generation's immutable source.
func historicalRuntime(r *api.RuntimeImage, generation int64) (*api.RuntimeImage, bool) {
	g, ok := r.GenerationRecord(generation)
	if !ok || generation == r.Status.Generation || r.GenerationRevoked(generation) || g.SourceImage == "" {
		return nil, false
	}
	h := r.DeepCopy()
	h.Spec.Source.Image = g.SourceImage
	h.Status.Generation = g.Generation
	h.Status.Digest = g.Digest
	h.Status.SourceImage = g.SourceImage
	return h, true
}

func (w *Worker) withholdBaseline(ctx context.Context) error {
	s, err := w.check(ctx)
	if err != nil {
		return err
	}
	if s.Node.Labels[api.RuntimeLabel] != "ready" || control.StartupFenced(s.Node) {
		return nil
	}
	_, err = control.Withdraw(ctx, w.Client, w.Reader, w.Authority, []string{api.RuntimeLabel})
	return err
}

// withholdAfterHostFailure keeps a restarting host advertised for a short grace
// period. Its kubelet re-admits every pod when it returns, so withdrawing the
// label that RuntimeClass selects on would stop healthy workloads.
func (w *Worker) withholdAfterHostFailure(ctx context.Context, err error) error {
	if errors.Is(err, errHostRestarting) {
		if w.hostDownSince.IsZero() {
			w.hostDownSince = time.Now()
		}
		if time.Since(w.hostDownSince) < hostRestartGrace {
			return nil
		}
	}
	return w.withholdBaseline(ctx)
}

// Reconcile runs synchronously; retargeting/deletion cancellation joins this
// loop before the exclusive writer lock can pass to any successor.
func (w *Worker) Reconcile(ctx context.Context) error {
	s, err := w.check(ctx)
	if err != nil {
		return err
	}
	if w.Authority.Mode != "provisioning" {
		return fmt.Errorf("cleanup requires explicit Cleanup call")
	}
	gcGrace, gcInterval, err := w.collectionPolicy()
	if err != nil {
		return errors.Join(err, w.withholdBaseline(ctx))
	}
	defer func() {
		if err := w.publishBindings(ctx); err != nil {
			log.Printf("runtime binding observation unavailable: %v", err)
		}
	}()
	var profiles api.NodeProfileList
	if err := w.Reader.List(ctx, &profiles); err != nil {
		return errors.Join(err, w.withholdBaseline(ctx))
	}
	if err := policy.Profile(s.Profile, profiles.Items, w.AllowedMirrorHosts); err != nil {
		return errors.Join(err, w.withholdBaseline(ctx))
	}
	if err := w.rejectStaleCapabilities(ctx, s); err != nil {
		return err
	}
	recovery, err := w.recoveryPlan(ctx, s)
	if err != nil {
		return errors.Join(err, w.withholdBaseline(ctx))
	}
	if w.Baseline == nil {
		return errors.Join(fmt.Errorf("baseline validation unavailable; readiness remains fenced"),
			w.withholdBaseline(ctx))
	}
	if w.Activation != nil {
		if _, err := w.check(ctx); err != nil {
			return err
		}
		if err := w.Store.Initialize(); err != nil {
			return errors.Join(err, w.withholdBaseline(ctx))
		}
		if recovery, ok := w.Installer.(interface {
			RecoverStaging(context.Context, string) error
		}); ok {
			if err := recovery.RecoverStaging(ctx, w.Store.Root); err != nil {
				log.Printf("staging reconciliation blocked: %v", err)
			}
		}
		fence := func(ctx context.Context) error { _, err := w.check(ctx); return err }
		if err := w.Activation.Ensure(ctx, s.Spec.Rollout.RestartPolicy(), fence); err != nil {
			return errors.Join(err, w.withholdAfterHostFailure(ctx, err))
		}
	}
	if err := w.Baseline.Validate(ctx); err != nil {
		return errors.Join(err, w.withholdAfterHostFailure(ctx, err))
	}
	w.hostDownSince = time.Time{}
	if _, err = w.check(ctx); err != nil {
		return err
	}
	if err := w.Store.Initialize(); err != nil {
		return errors.Join(err, w.withholdBaseline(ctx))
	}
	requests, err := w.Store.Requests()
	if err != nil {
		return errors.Join(err, w.withholdBaseline(ctx))
	}
	inventory := map[string]api.NodeRuntime{}
	offered := map[string]bool{}
	for _, entry := range s.Spec.RuntimeImages {
		offered[entry.ID] = true
	}
	for id := range w.platformProofs {
		if !offered[id] {
			delete(w.platformProofs, id)
		}
	}
	authorizations, err := w.Store.Authorizations()
	if err != nil {
		return errors.Join(err, w.withholdBaseline(ctx))
	}
	for _, a := range authorizations {
		if a.ProfileUID != string(w.Authority.ProfileUID) {
			return fmt.Errorf("ownership-fence-failed: foreign local inventory")
		}
		if !offered[a.ID] {
			started := time.Now()
			err := w.revokeRuntime(ctx, a.ID)
			if elapsed := time.Since(started); elapsed >= 5*time.Second {
				log.Printf("runtime-revocation-sweep: id=%s duration=%s", a.ID, elapsed.Round(time.Millisecond))
			}
			if err != nil {
				return err
			}
		}
	}
	var failures []error
	revokedTargetFailures := 0
	for _, entry := range s.Spec.RuntimeImages {
		if entry.Install == "" {
			entry.Install = "Eager"
		}
		if err := node.ValidateID(entry.ID); err != nil {
			return err
		}
		r, err := w.runtime(ctx, entry.ID)
		if err != nil {
			delete(w.platformProofs, entry.ID)
			if isUpdating(err) {
				auths, readErr := w.Store.Authorizations()
				if readErr != nil {
					return errors.Join(readErr, w.withholdBaseline(ctx))
				}
				live := false
				for _, a := range auths {
					if a.ID == entry.ID && a.InventoryUID == string(r.UID) && a.ProfileUID == string(w.Authority.ProfileUID) && !a.Revoked && time.Now().Before(a.ExpiresAt) {
						live = true
						break
					}
				}
				if !live {
					if _, withdrawErr := control.Withdraw(ctx, w.Client, w.Reader, w.Authority, []string{"brewlet.sh/runtime." + entry.ID}); withdrawErr != nil {
						return withdrawErr
					}
				}
				if entry.Install == "Eager" {
					current, _, currentErr := w.Store.Current(ctx, entry.ID)
					if !live || currentErr != nil || current.UID != uint32(r.Spec.User.UID) ||
						current.GID != uint32(r.Spec.User.GID) || !slices.Equal(current.VolumeMountPaths, r.Spec.VolumeMountPaths) {
						err = errors.Join(err, w.withholdBaseline(ctx))
					}
				}
				failures = append(failures, err)
				continue
			}
			// Never renew an authorization when a fresh inventory read fails.
			if revokeErr := w.revokeRuntime(ctx, entry.ID); revokeErr != nil {
				return revokeErr
			}
			var reason *node.Error
			if apierrors.IsNotFound(err) || (errors.As(err, &reason) && reason.Reason == "RuntimeImageRevoked") {
				log.Printf("UnknownRuntimeImage: %s is not approved/offered; known approved entries continue: %v", entry.ID, err)
				continue
			}
			if entry.Install == "Eager" {
				err = errors.Join(err, w.withholdBaseline(ctx))
			}
			failures = append(failures, err)
			continue
		}
		if err := w.clearRevocation(ctx, entry.ID); err != nil {
			return err
		}
		platformErr := w.validateRuntimePlatforms(ctx, r)
		if platformErr != nil {
			if entry.Install == "Eager" {
				current, _, currentErr := w.Store.Current(ctx, entry.ID)
				if currentErr != nil || current.InventoryUID != string(r.UID) ||
					current.UID != uint32(r.Spec.User.UID) || current.GID != uint32(r.Spec.User.GID) ||
					!slices.Equal(current.VolumeMountPaths, r.Spec.VolumeMountPaths) {
					platformErr = errors.Join(platformErr, w.withholdBaseline(ctx))
				}
			}
			if _, withdrawErr := control.Withdraw(ctx, w.Client, w.Reader, w.Authority, []string{"brewlet.sh/runtime." + entry.ID}); withdrawErr != nil {
				return errors.Join(platformErr, withdrawErr)
			}
			failures = append(failures, platformErr)
			continue
		}
		fresh, readErr := w.runtime(ctx, entry.ID)
		if readErr != nil {
			return readErr
		}
		if fresh.UID != r.UID || fresh.Status.Generation != r.Status.Generation || fresh.Status.Digest != r.Status.Digest {
			return fmt.Errorf("RuntimeImageUpdating: platform metadata target changed before authorization")
		}
		state := "available"
		installed := false
		current := filepath.Join(w.Store.Root, entry.ID, "current")
		if _, err := os.Readlink(current); err == nil {
			installed = true
		} else if !os.IsNotExist(err) {
			return err
		}
		if installed && !recovery.ids[entry.ID] && entry.Install == "OnDemand" && entry.IdleTTL != "" && !slices.ContainsFunc(requests, func(q node.Request) bool { return q.ID == entry.ID }) && w.Evidence != nil {
			if _, err := w.check(ctx); err != nil {
				return err
			}
			if err := w.Store.WriteAuthorization(ctx, authorization(r, w.Authority, entry, "ready")); err != nil {
				return err
			}
			ttl, err := time.ParseDuration(entry.IdleTTL)
			if err != nil {
				return err
			}
			fence := func(ctx context.Context) error {
				if _, err := w.check(ctx); err != nil {
					return err
				}
				fresh, err := w.runtime(ctx, entry.ID)
				if err != nil {
					return err
				}
				if fresh.UID != r.UID || fresh.Status.Generation != r.Status.Generation || fresh.Status.Digest != r.Status.Digest {
					return fmt.Errorf("idle reclamation target changed")
				}
				return nil
			}
			reclaimed, err := w.Store.IdleUninstall(ctx, entry.ID, ttl, w.Evidence, fence)
			if err != nil {
				return err
			}
			if reclaimed {
				installed = false
			}
		}
		needed := entry.Install == "Eager" || installed || targetRequested(requests, entry.ID, r.Status.Generation) || recovery.installed[entry.ID]
		if needed {
			state = "installing"
		}
		if _, err := w.check(ctx); err != nil {
			return err
		}
		auth := authorization(r, w.Authority, entry, state)
		if err := w.Store.WriteAuthorization(ctx, auth); err != nil {
			return err
		}
		if err := w.installHistorical(ctx, r, entry, requests); err != nil {
			failures = append(failures, err)
		}
		if r.GenerationRevoked(r.Status.Generation) {
			// A revoked target fences only this ID; the node-wide baseline
			// stays published for every other runtime (§7.1).
			state := revokedTargetState(auth)
			auth.State = state
			if err := w.Store.WriteAuthorization(ctx, auth); err != nil {
				return err
			}
			inventory[entry.ID] = api.NodeRuntime{Install: entry.Install, State: state, InventoryUID: r.UID, Generation: r.Status.Generation, Digest: r.Status.Digest}
			detail := fmt.Sprintf("%s target generation %d is permanently revoked", entry.ID, r.Status.Generation)
			if state == "failed" {
				failures = append(failures, &node.Error{Reason: "RuntimeImageRevoked", Detail: detail})
				revokedTargetFailures++
			} else {
				log.Printf("RuntimeImageRevoked: %s; retained generations stay startable for pinned revisions", detail)
			}
			continue
		}
		if needed {
			m, _, currentErr := w.Store.Current(ctx, entry.ID)
			usableCurrent := currentErr == nil && m.InventoryUID == string(r.UID) &&
				m.UID == uint32(r.Spec.User.UID) && m.GID == uint32(r.Spec.User.GID) &&
				slices.Equal(m.VolumeMountPaths, r.Spec.VolumeMountPaths)
			upToDate := usableCurrent && m.Generation == r.Status.Generation && m.SourceDigest == r.Status.Digest
			var executionMetadata node.Metadata
			executionMetadataKnown := false
			if upToDate && m.ExecutionConfigKnown {
				executionMetadata = m
				executionMetadataKnown = true
			}
			if entry.Install == "Eager" && !usableCurrent {
				if err := w.withholdBaseline(ctx); err != nil {
					return err
				}
			}
			if !upToDate {
				if entry.Install == "OnDemand" {
					if err := w.advertiseAvailable(ctx, entry.ID); err != nil {
						return err
					}
				}
				if w.Installer == nil {
					return fmt.Errorf("runtime installer unavailable")
				}
				installStart := time.Now()
				log.Printf("runtime-install-stage-start id=%s generation=%d digest=%s", r.Name, r.Status.Generation, r.Status.Digest)
				stage, m, err := w.stage(ctx, r, false)
				if err != nil {
					log.Printf("runtime-install-stage-failed id=%s generation=%d digest=%s duration=%s: %v",
						r.Name, r.Status.Generation, r.Status.Digest, time.Since(installStart).Round(time.Millisecond), err)
					if entry.Install == "OnDemand" {
						w.Metrics.install(entry.ID, "failed", installStart)
					}
					var readinessErr error
					if entry.Install == "Eager" {
						readinessErr = w.withholdBaseline(ctx)
					}
					failures = append(failures, errors.Join(w.installFailed(ctx, auth, err), readinessErr))
					continue
				}
				log.Printf("runtime-install-stage-complete id=%s generation=%d digest=%s duration=%s",
					r.Name, r.Status.Generation, r.Status.Digest, time.Since(installStart).Round(time.Millisecond))
				// No deletion of staged data after losing authority.
				if _, err := w.check(ctx); err != nil {
					return err
				}
				fresh, err := w.runtime(ctx, entry.ID)
				if err != nil {
					return err
				}
				if fresh.UID != r.UID || fresh.Status.Generation != r.Status.Generation || fresh.Status.Digest != r.Status.Digest {
					return fmt.Errorf("approved runtime changed while installing")
				}
				if err := w.Store.WriteAuthorization(ctx, authorization(fresh, w.Authority, entry, "installing")); err != nil {
					return err
				}
				m.ID = r.Name
				m.InventoryUID = string(r.UID)
				m.Generation = r.Status.Generation
				m.SourceDigest = r.Status.Digest
				fence := func(ctx context.Context) error {
					if _, err := w.check(ctx); err != nil {
						return err
					}
					target, err := w.runtime(ctx, entry.ID)
					if err != nil {
						return err
					}
					if target.UID != r.UID || target.Status.Generation != r.Status.Generation || target.Status.Digest != r.Status.Digest {
						return fmt.Errorf("runtime target changed at publication fence")
					}
					return nil
				}
				publishStart := time.Now()
				log.Printf("runtime-install-stage-publish-start id=%s generation=%d", r.Name, r.Status.Generation)
				if err := w.Store.Publish(ctx, stage, m, fence); err != nil {
					log.Printf("runtime-install-stage-publish-failed id=%s generation=%d duration=%s: %v",
						r.Name, r.Status.Generation, time.Since(publishStart).Round(time.Millisecond), err)
					if entry.Install == "OnDemand" {
						w.Metrics.install(entry.ID, "failed", installStart)
					}
					return err
				}
				log.Printf("runtime-install-stage-publish-complete id=%s generation=%d duration=%s",
					r.Name, r.Status.Generation, time.Since(publishStart).Round(time.Millisecond))
				if m.ExecutionConfigKnown {
					executionMetadata = m
					executionMetadataKnown = true
				}
				if entry.Install == "OnDemand" {
					w.Metrics.install(entry.ID, "ready", installStart)
				}
			}
			if _, err := w.check(ctx); err != nil {
				return err
			}
			state = "ready"
			auth = authorization(r, w.Authority, entry, state)
			if err := w.Store.WriteAuthorization(ctx, auth); err != nil {
				return err
			}
			for _, g := range []int64{0, r.Status.Generation} {
				if err := w.Store.RemoveGenerationRequest(entry.ID, g); err != nil {
					return err
				}
			}
			local := api.NodeRuntime{Install: entry.Install, State: state, Installed: true, InventoryUID: r.UID, Generation: r.Status.Generation, Digest: r.Status.Digest}
			if executionMetadataKnown {
				local.Entrypoint = slices.Clone(executionMetadata.Entrypoint)
				local.Cmd = slices.Clone(executionMetadata.Cmd)
				local.ExecutionConfigKnown = true
			}
			inventory[entry.ID] = local
			continue
		}
		inventory[entry.ID] = api.NodeRuntime{Install: entry.Install, State: state, Installed: state == "ready", InventoryUID: r.UID, Generation: r.Status.Generation, Digest: r.Status.Digest}
	}
	for _, q := range requests {
		if id := q.ID; !offered[id] {
			if _, err := w.check(ctx); err != nil {
				return err
			}
			if err := w.Store.RemoveRequest(id); err != nil {
				return err
			}
			log.Printf("unauthorized-runtime-request: removed id=%s not offered by profile=%s uid=%s generation=%d",
				id, w.Authority.ProfileName, w.Authority.ProfileUID, w.Authority.Generation)
		}
	}
	if len(failures) > 0 {
		// A revoked target fences only its own ID (§7.1): when it is the only
		// failure, every other runtime and the node-wide baseline are published.
		if revokedTargetFailures == len(failures) {
			if err := w.publish(ctx, inventory); err != nil {
				failures = append(failures, err)
			}
		}
		return errors.Join(failures...)
	}
	if err := w.publish(ctx, inventory); err != nil {
		return err
	}
	if w.Evidence != nil && time.Since(w.lastSweep) >= gcInterval {
		if _, err := w.check(ctx); err != nil {
			return err
		}
		sweepCtx, cancelSweep := context.WithTimeout(ctx, 10*time.Second)
		recovered := false
		if err := w.recoverLeases(sweepCtx); err != nil {
			log.Printf("runtime collection blocked: %v", err)
		} else {
			recovered = true
			for id, state := range inventory {
				if state.State != "ready" {
					continue
				}
				fence := func(ctx context.Context) error { _, err := w.check(ctx); return err }
				if err := w.Store.Collect(sweepCtx, id, gcGrace, w.Evidence, fence); err != nil {
					log.Printf("runtime collection blocked for %s: %v", id, err)
				}
			}
		}
		cancelSweep()
		if mounts, ok := w.Evidence.(node.MountEvidence); recovered && ok && w.CacheDir != "" {
			cacheCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
			fence := func(ctx context.Context) error { _, err := w.check(ctx); return err }
			if err := CollectLayerCache(cacheCtx, w.Store, w.CacheDir, w.CacheHostPath, gcGrace, mounts, fence); err != nil {
				log.Printf("layer cache collection blocked: %v", err)
			}
			cancel()
		}
		w.lastSweep = time.Now()
	}
	return nil
}

func (w *Worker) advertiseAvailable(ctx context.Context, id string) error {
	s, err := w.check(ctx)
	if err != nil {
		return err
	}
	n := s.Node.DeepCopy()
	if n.Labels == nil {
		n.Labels = map[string]string{}
	}
	n.Labels["brewlet.sh/runtime."+id] = "available"
	if err := w.Client.Update(ctx, n); err != nil {
		if _, withdrawErr := control.Withdraw(ctx, w.Client, w.Reader, w.Authority, []string{"brewlet.sh/runtime." + id}); withdrawErr != nil {
			return withdrawErr
		}
		return fmt.Errorf("node-advertisement-failed: mutable OnDemand capability required: %w", err)
	}
	s, err = w.check(ctx)
	if err != nil {
		return err
	}
	if s.Node.Labels["brewlet.sh/runtime."+id] != "available" {
		return fmt.Errorf("node-advertisement-failed: available capability readback")
	}
	return nil
}
func (w *Worker) installFailed(ctx context.Context, a node.Authorization, cause error) error {
	if _, err := w.check(ctx); err != nil {
		return err
	}
	current, approvalErr := w.runtime(ctx, a.ID)
	if isUpdating(approvalErr) {
		return approvalErr
	}
	if approvalErr != nil || string(current.UID) != a.InventoryUID {
		if err := w.revokeRuntime(ctx, a.ID); err != nil {
			return err
		}
		return fmt.Errorf("runtime approval changed during installation: %w", cause)
	}
	if current.Status.Generation != a.Generation || current.Status.Digest != a.Digest {
		// A compatible newer target is not an install failure for the old
		// validated current. Normal reconciliation will renew the new target.
		return fmt.Errorf("runtime target changed during installation: %w", cause)
	}
	a.State = "failed"
	stateErr := w.Store.WriteAuthorization(ctx, a)
	_, err := control.Withdraw(ctx, w.Client, w.Reader, w.Authority, []string{"brewlet.sh/runtime." + a.ID})
	if err != nil {
		return errors.Join(stateErr, err)
	}
	if stateErr != nil {
		return stateErr
	}
	return fmt.Errorf("runtime install failed: %w", cause)
}
func (w *Worker) publish(ctx context.Context, inventory map[string]api.NodeRuntime) error {
	s, err := w.check(ctx)
	if err != nil {
		return err
	}
	recovery, err := w.validatePublication(ctx, s, inventory)
	if err != nil {
		return err
	}
	recovering := recovery.wide
	for _, value := range recovery.ids {
		recovering = recovering || value
	}
	if err := w.probePublicationMutability(ctx, inventory, recovering); err != nil {
		return err
	}
	s, err = w.check(ctx)
	if err != nil {
		return err
	}
	if _, err := w.validatePublication(ctx, s, inventory); err != nil {
		return err
	}
	n := s.Node.DeepCopy()
	if n.Labels == nil {
		n.Labels = map[string]string{}
	}
	if n.Annotations == nil {
		n.Annotations = map[string]string{}
	}
	for key := range n.Labels {
		if len(key) > len("brewlet.sh/runtime.") && key[:len("brewlet.sh/runtime.")] == "brewlet.sh/runtime." {
			if _, ok := inventory[key[len("brewlet.sh/runtime."):]]; !ok {
				if err := w.rejectStaleCapabilities(ctx, s); err != nil {
					return err
				}
				return fmt.Errorf("node-advertisement-failed: stale runtime capability requires withdrawal")
			}
		}
	}
	for id, state := range inventory {
		n.Labels["brewlet.sh/runtime."+id] = state.State
	}
	n.Labels[api.RuntimeLabel] = "ready"
	b, err := json.Marshal(inventory)
	if err != nil {
		return err
	}
	n.Annotations[api.InventoryAnnotation] = string(b)
	if err := w.Client.Update(ctx, n); err != nil {
		return fmt.Errorf("node-advertisement-failed: %w", err)
	}
	// Readback precedes startup-fence release.
	s, err = w.check(ctx)
	if err != nil {
		return err
	}
	if _, err := w.validatePublication(ctx, s, inventory); err != nil {
		return err
	}
	for id, state := range inventory {
		if s.Node.Labels["brewlet.sh/runtime."+id] != state.State {
			return fmt.Errorf("node-advertisement-failed: capability readback")
		}
	}
	if control.HasStartupTaint(s.Node) {
		n = s.Node.DeepCopy()
		n.Spec.Taints = slices.DeleteFunc(n.Spec.Taints, func(t corev1.Taint) bool {
			return t.Key == api.StartupTaint && t.Effect == corev1.TaintEffectNoSchedule
		})
		if err := w.Client.Update(ctx, n); err != nil {
			return fmt.Errorf("node-advertisement-failed: startup fence release: %w", err)
		}
	}
	s, err = w.check(ctx)
	if err != nil {
		return err
	}
	if control.HasStartupTaint(s.Node) {
		return fmt.Errorf("node-advertisement-failed: startup fence remains")
	}
	return nil
}
