//go:build linux

package provisioner

import (
	"context"
	"errors"
	"testing"
	"time"

	api "github.com/microsoft/brewlet/kubernetes/api/v1alpha1"
	"github.com/microsoft/brewlet/pkg/node"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

type heldStageInstaller struct {
	started chan struct{}
	release chan struct{}
}

func (i heldStageInstaller) Stage(ctx context.Context, _ *api.RuntimeImage, _ string) (string, node.Metadata, error) {
	close(i.started)
	select {
	case <-i.release:
		return "stage", node.Metadata{}, nil
	case <-ctx.Done():
		return "", node.Metadata{}, ctx.Err()
	}
}

func stageRenewalFixture(t *testing.T) (*Worker, *api.RuntimeImage, time.Time) {
	t.Helper()
	w, _ := recoveryFixture(t, map[string]string{"static": "Eager", "unaffected": "Eager"}, false)
	ctx := context.Background()
	auths, err := w.Store.Authorizations()
	if err != nil {
		t.Fatal(err)
	}
	expires := time.Now().Add(time.Minute).UTC()
	for _, a := range auths {
		a.ExpiresAt = expires
		if err := w.Store.WriteAuthorization(ctx, a); err != nil {
			t.Fatal(err)
		}
	}
	r := new(api.RuntimeImage)
	if err := w.Client.Get(ctx, client.ObjectKey{Name: "static"}, r); err != nil {
		t.Fatal(err)
	}
	return w, r, expires
}

func stageAuthorization(t *testing.T, w *Worker, id string) node.Authorization {
	t.Helper()
	auths, err := w.Store.Authorizations()
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range auths {
		if a.ID == id {
			return a
		}
	}
	t.Fatalf("authorization for %s not found", id)
	return node.Authorization{}
}

func TestStageRenewsOtherApprovedRuntimeWhileInstallationIsHeld(t *testing.T) {
	w, staged, oldExpiry := stageRenewalFixture(t)
	installer := heldStageInstaller{started: make(chan struct{}), release: make(chan struct{})}
	w.Installer = installer
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, _, err := w.stage(ctx, staged, false)
		done <- err
	}()
	<-installer.started

	for {
		if stageAuthorization(t, w, "static").ExpiresAt.After(oldExpiry.Add(3*time.Minute)) &&
			stageAuthorization(t, w, "unaffected").ExpiresAt.After(oldExpiry.Add(3*time.Minute)) {
			break
		}
		select {
		case err := <-done:
			t.Fatalf("staging stopped before both authorizations were refreshed: %v", err)
		case <-ctx.Done():
			t.Fatal("unaffected runtime authorization expired while staging another runtime")
		case <-time.After(25 * time.Millisecond):
		}
	}
	close(installer.release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestStageDoesNotRenewChangedOrRevokedRuntimeAuthorization(t *testing.T) {
	for _, change := range []string{"revoked-local", "revoked-generation", "unapproved", "new-target"} {
		t.Run(change, func(t *testing.T) {
			w, staged, oldExpiry := stageRenewalFixture(t)
			ctx := context.Background()
			other := new(api.RuntimeImage)
			if err := w.Client.Get(ctx, client.ObjectKey{Name: "unaffected"}, other); err != nil {
				t.Fatal(err)
			}
			switch change {
			case "revoked-local":
				if err := w.Store.Revoke(ctx, "unaffected", string(w.Authority.ProfileUID)); err != nil {
					t.Fatal(err)
				}
			case "revoked-generation":
				other.Spec.RevokedGenerations = []int64{other.Status.Generation}
			case "unapproved":
				other.Status.Conditions[0].Status = metav1.ConditionFalse
			case "new-target":
				digest := "sha256:dddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddd"
				other.Spec.Source.Image = "registry.example.com/unaffected@" + digest
				other.Status.Generation++
				other.Status.Digest = digest
				other.Status.SourceImage = other.Spec.Source.Image
				other.Status.RevocationTargets[0].Generation = other.Status.Generation
				other.Status.RevocationTargets[0].Digest = digest
			}
			if change != "revoked-local" {
				if err := w.Client.Update(ctx, other); err != nil {
					t.Fatal(err)
				}
			}
			snapshot, err := w.check(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if err := w.renewStageAuthorizations(ctx, snapshot, staged, false); err != nil {
				t.Fatal(err)
			}
			if got := stageAuthorization(t, w, "unaffected"); !got.ExpiresAt.Equal(oldExpiry) {
				t.Fatalf("changed authorization was renewed: %+v", got)
			}
			if got := stageAuthorization(t, w, "static"); !got.ExpiresAt.After(oldExpiry.Add(3 * time.Minute)) {
				t.Fatal("unrelated change blocked renewal of the staged runtime")
			}
		})
	}
}

func TestStageDoesNotRenewAfterOwnershipLoss(t *testing.T) {
	w, staged, oldExpiry := stageRenewalFixture(t)
	ctx := context.Background()
	snapshot, err := w.check(ctx)
	if err != nil {
		t.Fatal(err)
	}
	profile := new(api.NodeProfile)
	if err := w.Client.Get(ctx, client.ObjectKey{Name: w.Authority.ProfileName}, profile); err != nil {
		t.Fatal(err)
	}
	profile.Generation++
	if err := w.Client.Update(ctx, profile); err != nil {
		t.Fatal(err)
	}
	if err := w.renewStageAuthorizations(ctx, snapshot, staged, false); err == nil || errors.Is(err, context.Canceled) {
		t.Fatalf("ownership loss did not block renewal: %v", err)
	}
	for _, id := range []string{"static", "unaffected"} {
		if got := stageAuthorization(t, w, id); !got.ExpiresAt.Equal(oldExpiry) {
			t.Fatalf("%s was renewed after ownership loss", id)
		}
	}
}

func TestHistoricalStageRenewsOnlyWhileGenerationRemainsApproved(t *testing.T) {
	w, current, oldExpiry := stageRenewalFixture(t)
	ctx := context.Background()
	digest := "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	current.Status.History = []api.GenerationRecord{{
		Generation: 1, Digest: digest, SourceImage: "registry.example.com/static@" + digest,
	}}
	if err := w.Client.Update(ctx, current); err != nil {
		t.Fatal(err)
	}
	a := stageAuthorization(t, w, "static")
	a.Generations = []node.AuthorizedGeneration{{Generation: 1, Digest: digest}}
	if err := w.Store.WriteAuthorization(ctx, a); err != nil {
		t.Fatal(err)
	}
	staged, ok := historicalRuntime(current, 1)
	if !ok {
		t.Fatal("historical runtime missing")
	}
	snapshot, err := w.check(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := w.renewStageAuthorizations(ctx, snapshot, staged, true); err != nil {
		t.Fatal(err)
	}
	renewed := stageAuthorization(t, w, "static").ExpiresAt
	if !renewed.After(oldExpiry.Add(3 * time.Minute)) {
		t.Fatal("approved historical installation did not renew")
	}
	current.Spec.RevokedGenerations = []int64{1}
	if err := w.Client.Update(ctx, current); err != nil {
		t.Fatal(err)
	}
	if err := w.renewStageAuthorizations(ctx, snapshot, staged, true); err == nil {
		t.Fatal("revoked historical installation continued")
	}
	if got := stageAuthorization(t, w, "static").ExpiresAt; !got.Equal(renewed) {
		t.Fatal("revoked historical generation extended its authorization")
	}
}
