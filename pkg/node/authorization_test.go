package node

import (
	"context"
	"strings"
	"testing"
)

func TestAuthorizationCannotAdoptForeignProfileOrReuseGeneration(t *testing.T) {
	ctx := context.Background()
	s := testStore(t)
	a := testAuthorization()
	if err := s.WriteAuthorization(ctx, a); err != nil {
		t.Fatal(err)
	}
	foreign := a
	foreign.ProfileUID = "foreign-profile"
	if err := s.WriteAuthorization(ctx, foreign); reason(err) != "ownership-fence-failed" {
		t.Fatal("foreign authorization adopted", err)
	}
	reused := a
	reused.Digest = "sha256:" + strings.Repeat("c", 64)
	if err := s.WriteAuthorization(ctx, reused); err == nil {
		t.Fatal("generation reused for new digest")
	}
}

func TestRetainedGenerationsKeepTheirDigestAcrossRotation(t *testing.T) {
	ctx := context.Background()
	s := testStore(t)
	first := testAuthorization()
	second, third := "sha256:"+strings.Repeat("c", 64), "sha256:"+strings.Repeat("d", 64)
	if err := s.WriteAuthorization(ctx, first); err != nil {
		t.Fatal(err)
	}
	rotated := first
	rotated.Generation, rotated.Digest = 2, second
	rotated.Generations = []AuthorizedGeneration{{Generation: 1, Digest: third}}
	if err := s.WriteAuthorization(ctx, rotated); err == nil {
		t.Fatal("demoted target was retained with a different digest")
	}
	rotated.Generations = []AuthorizedGeneration{{Generation: 1, Digest: first.Digest}}
	if err := s.WriteAuthorization(ctx, rotated); err != nil {
		t.Fatal(err)
	}
	again := rotated
	again.Generation, again.Digest = 3, third
	again.Generations = []AuthorizedGeneration{{Generation: 1, Digest: second}, {Generation: 2, Digest: second}}
	if err := s.WriteAuthorization(ctx, again); err == nil {
		t.Fatal("retained historical generation changed digest")
	}
}

func TestAuthorizationRejectsInconsistentGenerations(t *testing.T) {
	newer := AuthorizedGeneration{Generation: 2, Digest: "sha256:" + strings.Repeat("c", 64)}
	for name, mutate := range map[string]func(*Authorization){
		"historical newer than target": func(a *Authorization) { a.Generations = []AuthorizedGeneration{newer} },
		"historical generation zero":   func(a *Authorization) { a.Generations = []AuthorizedGeneration{{Digest: a.Digest}} },
		"malformed historical digest": func(a *Authorization) {
			a.Generation = 2
			a.Generations = []AuthorizedGeneration{{Generation: 1, Digest: "sha256:short"}}
		},
		"conflicting target digest": func(a *Authorization) { a.Generations = []AuthorizedGeneration{{Generation: 1, Digest: newer.Digest}} },
		"revoked newer than target": func(a *Authorization) { a.RevokedGenerations = []int64{2} },
	} {
		t.Run(name, func(t *testing.T) {
			s := testStore(t)
			a := testAuthorization()
			mutate(&a)
			if err := s.WriteAuthorization(context.Background(), a); err == nil {
				t.Fatal("accepted inconsistent generations", a)
			}
		})
	}
}
