package node

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestPinnedGenerationsSurviveRotationAndRevocationIsPermanent(t *testing.T) {
	ctx := context.Background()
	s := testStore(t)
	a := testAuthorization()
	old := fixtureGeneration(t, s, 1)
	a.Generation = 2
	a.Digest = "sha256:" + strings.Repeat("c", 64)
	a.Generations = []AuthorizedGeneration{{Generation: 1, Digest: old.SourceDigest}}
	if err := s.WriteAuthorization(ctx, a); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(old.InventoryUID, "1"), filepath.Join(s.Root, old.ID, "current")); err != nil {
		t.Fatal(err)
	}
	lease, _, err := s.Resolve(ctx, old.ID, "k8s.io", "pinned-create", pinFor(a, 1), time.Second)
	if err != nil || lease.Metadata.Generation != 1 || lease.Metadata.SourceDigest != old.SourceDigest {
		t.Fatal("rotation invalidated a retained pinned generation", lease, err)
	}
	if err := s.ValidateLease(ctx, lease); err != nil {
		t.Fatal("final Create gate invalidated a retained pinned generation", err)
	}
	if _, _, err := s.Resolve(ctx, old.ID, "k8s.io", "new-pin-create", pinFor(a, 2), time.Millisecond); reason(err) != "RuntimeImageInstalling" {
		t.Fatal(err)
	}

	revoked := a
	revoked.RevokedGenerations = []int64{1}
	if err := s.WriteAuthorization(ctx, revoked); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.Resolve(ctx, old.ID, "k8s.io", "revoked-create", pinFor(a, 1), time.Millisecond); reason(err) != "RuntimeImageRevoked" {
		t.Fatal("revoked generation started", err)
	}
	if err := s.ValidateLease(ctx, lease); reason(err) != "RuntimeImageRevoked" {
		t.Fatal("revoked generation passed the Create gate", err)
	}
	if err := s.WriteAuthorization(ctx, a); reason(err) != "RuntimeImageRevoked" {
		t.Fatal("revoked generation was reauthorized", err)
	}
	reapproved := revoked
	reapproved.Generation = 3
	reapproved.Digest = old.SourceDigest
	reapproved.Generations = append(reapproved.Generations, AuthorizedGeneration{Generation: 2, Digest: a.Digest})
	if err := s.WriteAuthorization(ctx, reapproved); err != nil {
		t.Fatal("reapproving the same digest as a new generation failed", err)
	}
	if _, _, err := s.Resolve(ctx, old.ID, "k8s.io", "still-revoked", pinFor(a, 1), time.Millisecond); reason(err) != "RuntimeImageRevoked" {
		t.Fatal("reapproval reauthorized the revoked generation", err)
	}

	reapproved.Revoked = true
	if err := s.WriteAuthorization(ctx, reapproved); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.Resolve(ctx, old.ID, "k8s.io", "revoked-id", pinFor(reapproved, 3), time.Millisecond); reason(err) != "RuntimeImageRevoked" {
		t.Fatal("whole-runtime revocation bypassed", err)
	}
	replacement := testAuthorization()
	replacement.InventoryUID = "replacement-epoch"
	if err := s.WriteAuthorization(ctx, replacement); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.Resolve(ctx, old.ID, "k8s.io", "replacement-create", pinFor(a, 1), time.Millisecond); reason(err) != "RuntimeImageEpochMismatch" {
		t.Fatal("epoch replacement adopted old root", err)
	}
	leases, err := s.Leases()
	if err != nil || len(leases) != 1 || leases[0].Metadata.InventoryUID != old.InventoryUID {
		t.Fatal("revocation/epoch replacement discarded running lease", leases, err)
	}
}
