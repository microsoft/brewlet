//go:build linux

package provisioner

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	api "github.com/microsoft/brewlet/kubernetes/api/v1alpha1"
	"github.com/microsoft/brewlet/pkg/node"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

var (
	historicalDigest = "sha256:" + strings.Repeat("1", 64)
	historicalSource = "registry.example.com/static@" + historicalDigest
	targetDigest     = "sha256:" + strings.Repeat("2", 64)
	targetSource     = "registry.example.com/static@" + targetDigest
)

type historicalInstaller struct {
	staged []*api.RuntimeImage
	err    error
	hold   time.Duration
	during func()
}

func (i *historicalInstaller) Stage(ctx context.Context, r *api.RuntimeImage, base string) (string, node.Metadata, error) {
	i.staged = append(i.staged, r.DeepCopy())
	if i.during != nil {
		i.during()
	}
	select {
	case <-time.After(i.hold):
	case <-ctx.Done():
		return "", node.Metadata{}, ctx.Err()
	}
	if i.err != nil {
		return "", node.Metadata{}, i.err
	}
	return new(fixtureInstaller).Stage(ctx, r, base)
}

// historicalFixture approves static at generation 2 with generation 1 retained,
// authorizes both locally as the worker would, and records the given markers.
func historicalFixture(t *testing.T, revoked bool, markers ...string) (*Worker, *api.RuntimeImage, api.RuntimeEntry, []node.Request) {
	t.Helper()
	w, _ := authorityFixture(t)
	requireRootWorkdir(t, w)
	ctx := context.Background()
	r := &api.RuntimeImage{ObjectMeta: metav1.ObjectMeta{Name: "static", UID: "epoch-one", Generation: 2},
		Spec: api.RuntimeImageSpec{Source: api.Source{Image: targetSource}, User: api.User{UID: 1000, GID: 1000}},
		Status: api.RuntimeImageStatus{Generation: 2, Digest: targetDigest, SourceImage: targetSource,
			Conditions: []metav1.Condition{{Type: "Approved", Status: metav1.ConditionTrue, ObservedGeneration: 2}},
			History:    []api.GenerationRecord{{Generation: 1, Digest: historicalDigest, SourceImage: historicalSource}, {Generation: 2, Digest: targetDigest, SourceImage: targetSource}},
			RevocationTargets: []api.InventoryTarget{{NodeName: w.Authority.NodeName, NodeUID: w.Authority.NodeUID, ProfileName: w.Authority.ProfileName,
				ProfileUID: w.Authority.ProfileUID, ProfileGeneration: w.Authority.Generation, Generation: 2, Digest: targetDigest}}}}
	if revoked {
		r.Spec.RevokedGenerations = []int64{1}
	}
	if err := w.Client.Create(ctx, r); err != nil {
		t.Fatal(err)
	}
	entry := api.RuntimeEntry{ID: "static", Install: "OnDemand"}
	if err := w.Store.WriteAuthorization(ctx, authorization(r, w.Authority, entry, "available")); err != nil {
		t.Fatal(err)
	}
	for _, marker := range markers {
		if err := os.WriteFile(filepath.Join(w.Store.Root, ".requests", marker), nil, 0600); err != nil {
			t.Fatal(err)
		}
	}
	requests, err := w.Store.Requests()
	if err != nil {
		t.Fatal(err)
	}
	return w, r, entry, requests
}

func remainingMarkers(t *testing.T, w *Worker) []string {
	t.Helper()
	entries, err := os.ReadDir(filepath.Join(w.Store.Root, ".requests"))
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	return names
}

func TestHistoricalRequestsOutsideRetainedGenerationsAreIgnoredOrDropped(t *testing.T) {
	for _, revoked := range []bool{false, true} {
		name := "unretained"
		markers := []string{"static", "static@2", "other@1", "static@7"}
		if revoked {
			name = "revoked"
			markers = append(markers, "static@1")
		}
		t.Run(name, func(t *testing.T) {
			w, r, entry, requests := historicalFixture(t, revoked, markers...)
			installer := new(historicalInstaller)
			w.Installer = installer
			if err := w.installHistorical(context.Background(), r, entry, requests); err != nil {
				t.Fatal(err)
			}
			if len(installer.staged) != 0 {
				t.Fatal("staged a generation that is not startable", installer.staged)
			}
			// Unpinned, target and foreign-ID markers belong to the target
			// install path; only the unstartable pinned requests are dropped.
			if got, want := remainingMarkers(t, w), []string{"other@1", "static", "static@2"}; !slices.Equal(got, want) {
				t.Fatalf("markers after drop = %v, want %v", got, want)
			}
		})
	}
}

func TestHistoricalRequestForInstalledGenerationIsClearedWithoutStaging(t *testing.T) {
	w, r, entry, requests := historicalFixture(t, false, "static@1")
	installed := filepath.Join(w.Store.Root, "static", string(r.UID), "1")
	if err := os.MkdirAll(installed, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(installed, "metadata.json"), []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	installer := new(historicalInstaller)
	w.Installer = installer
	if err := w.installHistorical(context.Background(), r, entry, requests); err != nil {
		t.Fatal(err)
	}
	if len(installer.staged) != 0 || len(remainingMarkers(t, w)) != 0 {
		t.Fatal("installed generation was staged again or its request kept", installer.staged, remainingMarkers(t, w))
	}
}

func TestHistoricalRequestKeepsMarkerWhenInstallFails(t *testing.T) {
	t.Run("installer unavailable", func(t *testing.T) {
		w, r, entry, requests := historicalFixture(t, false, "static@1")
		w.Installer = nil
		if err := w.installHistorical(context.Background(), r, entry, requests); err == nil || !strings.Contains(err.Error(), "runtime installer unavailable") {
			t.Fatal("missing installer did not fail", err)
		}
		if got := remainingMarkers(t, w); !slices.Equal(got, []string{"static@1"}) {
			t.Fatal("request lost without an installer", got)
		}
	})
	t.Run("staging failed", func(t *testing.T) {
		w, r, entry, requests := historicalFixture(t, false, "static@1")
		failure := errors.New("registry unavailable")
		installer := &historicalInstaller{err: failure}
		w.Installer = installer
		if err := w.installHistorical(context.Background(), r, entry, requests); !errors.Is(err, failure) {
			t.Fatal("staging failure was not reported", err)
		}
		if len(installer.staged) != 1 || installer.staged[0].Spec.Source.Image != historicalSource {
			t.Fatal("historical request did not stage the retained source", installer.staged)
		}
		if got := remainingMarkers(t, w); !slices.Equal(got, []string{"static@1"}) {
			t.Fatal("failed install dropped the pinned request", got)
		}
	})
}

func TestHistoricalRequestPublishesRetainedGenerationWithoutMovingCurrent(t *testing.T) {
	w, r, entry, requests := historicalFixture(t, false, "static@1")
	installer := new(historicalInstaller)
	w.Installer = installer
	if err := w.installHistorical(context.Background(), r, entry, requests); err != nil {
		t.Fatal(err)
	}
	if len(installer.staged) != 1 {
		t.Fatal("retained generation was not staged exactly once", installer.staged)
	}
	staged := installer.staged[0]
	if staged.Spec.Source.Image != historicalSource || staged.Status.SourceImage != historicalSource ||
		staged.Status.Generation != 1 || staged.Status.Digest != historicalDigest || staged.UID != r.UID {
		t.Fatalf("staged %s generation %d digest %s, want the recorded generation 1 source", staged.Spec.Source.Image, staged.Status.Generation, staged.Status.Digest)
	}
	data, err := os.ReadFile(filepath.Join(w.Store.Root, "static", string(r.UID), "1", "metadata.json"))
	if err != nil {
		t.Fatal("historical generation was not published", err)
	}
	var published node.Metadata
	if err := json.Unmarshal(data, &published); err != nil {
		t.Fatal(err)
	}
	if published.Generation != 1 || published.SourceDigest != historicalDigest || published.InventoryUID != string(r.UID) {
		t.Fatalf("published identity %+v, want generation 1 of %s", published, r.UID)
	}
	if _, err := os.Lstat(filepath.Join(w.Store.Root, "static", "current")); !os.IsNotExist(err) {
		t.Fatal("historical install moved current", err)
	}
	if got := remainingMarkers(t, w); len(got) != 0 {
		t.Fatal("published request was kept", got)
	}
}

func TestHistoricalInstallOutlivingStageMonitorTicksIsPublished(t *testing.T) {
	w, r, entry, requests := historicalFixture(t, false, "static@1")
	// Outlive two stage-monitor ticks so the historical approval is rechecked.
	w.Installer = &historicalInstaller{hold: 600 * time.Millisecond}
	if err := w.installHistorical(context.Background(), r, entry, requests); err != nil {
		t.Fatal("staging a retained generation lost authority while the target differs", err)
	}
	if _, err := os.Stat(filepath.Join(w.Store.Root, "static", string(r.UID), "1", "metadata.json")); err != nil {
		t.Fatal("historical generation was not published", err)
	}
}

func TestHistoricalGenerationRevokedDuringStagingIsNotPublished(t *testing.T) {
	w, r, entry, requests := historicalFixture(t, false, "static@1")
	ctx := context.Background()
	w.Installer = &historicalInstaller{during: func() {
		fresh := new(api.RuntimeImage)
		if err := w.Client.Get(ctx, client.ObjectKey{Name: r.Name}, fresh); err != nil {
			t.Error(err)
			return
		}
		fresh.Status.History[0].Revoked = true
		if err := w.Client.Update(ctx, fresh); err != nil {
			t.Error(err)
		}
	}}
	if err := w.installHistorical(ctx, r, entry, requests); err == nil {
		t.Fatal("generation revoked during staging was installed")
	}
	if _, err := os.Lstat(filepath.Join(w.Store.Root, "static", string(r.UID), "1")); !os.IsNotExist(err) {
		t.Fatal("generation revoked during staging was published", err)
	}
}
