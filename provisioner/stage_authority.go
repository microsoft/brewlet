package provisioner

import (
	"context"
	"errors"
	"fmt"
	"log"
	"reflect"
	"time"

	api "github.com/microsoft/brewlet/kubernetes/api/v1alpha1"
	"github.com/microsoft/brewlet/pkg/control"
	"github.com/microsoft/brewlet/pkg/node"
)

// renewStageAuthorizations extends only unchanged authorizations with fresh
// approval and ownership. Other runtimes can otherwise expire while this
// single writer is staging a slow image.
func (w *Worker) renewStageAuthorizations(ctx context.Context, snapshot *control.Snapshot, staged *api.RuntimeImage, historical bool) error {
	entries := make(map[string]api.RuntimeEntry, len(snapshot.Spec.RuntimeImages))
	for _, entry := range snapshot.Spec.RuntimeImages {
		entry.Install = entry.Mode()
		entries[entry.ID] = entry
	}
	auths, err := w.Store.Authorizations()
	if err != nil {
		return err
	}
	found := false
	for _, a := range auths {
		isStaged := a.ID == staged.Name
		found = found || isStaged
		entry, offered := entries[a.ID]
		if !offered {
			if isStaged {
				return fmt.Errorf("staged runtime is no longer offered")
			}
			continue
		}
		fresh, err := w.runtime(ctx, a.ID)
		if err != nil {
			if isStaged || ctx.Err() != nil {
				return err
			}
			log.Printf("runtime authorization renewal deferred for %s: %v", a.ID, err)
			continue
		}
		if isStaged && !stagedApproved(fresh, staged, historical) {
			return fmt.Errorf("runtime approval changed during installation")
		}
		expected := authorization(fresh, w.Authority, entry, a.State)
		expected.ExpiresAt = a.ExpiresAt
		if !reflect.DeepEqual(a, expected) {
			if isStaged {
				return fmt.Errorf("local runtime authorization changed during installation")
			}
			log.Printf("runtime authorization renewal deferred for %s: local authorization differs from current approval", a.ID)
			continue
		}
		if _, err := w.check(ctx); err != nil {
			return err
		}
		a.ExpiresAt = time.Now().Add(5 * time.Minute).UTC()
		if err := w.Store.WriteAuthorization(ctx, a); err != nil {
			return fmt.Errorf("renew runtime authorization for %s: %w", a.ID, err)
		}
	}
	if !found {
		return fmt.Errorf("local runtime authorization missing during installation")
	}
	return nil
}

// stage installs r's approved target, or with historical set, the retained
// generation r was rewritten to by historicalRuntime.
func (w *Worker) stage(ctx context.Context, r *api.RuntimeImage, historical bool) (string, node.Metadata, error) {
	completed := errors.New("runtime staging completed")
	ctx, cancel := context.WithCancelCause(ctx)
	stopped := make(chan struct{})
	lost := make(chan error, 1)
	go func() {
		defer close(stopped)
		ticker := time.NewTicker(250 * time.Millisecond)
		defer ticker.Stop()
		var renewed time.Time
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				snapshot, err := w.check(ctx)
				if err == nil {
					current, readErr := w.runtime(ctx, r.Name)
					err = readErr
					if err == nil && !stagedApproved(current, r, historical) {
						err = fmt.Errorf("runtime approval changed during installation")
					}
				}
				if err != nil {
					if errors.Is(err, context.Canceled) && context.Cause(ctx) == completed {
						return
					}
					lost <- err
					cancel(err)
					return
				}
				if time.Since(renewed) >= time.Minute {
					readErr := w.renewStageAuthorizations(ctx, snapshot, r, historical)
					if readErr != nil {
						if errors.Is(readErr, context.Canceled) && context.Cause(ctx) == completed {
							return
						}
						lost <- readErr
						cancel(readErr)
						return
					}
					renewed = time.Now()
				}
			}
		}
	}()
	stage, m, err := w.Installer.Stage(ctx, r, w.Store.Root)
	// Joining a completed stage can cancel an in-flight monitor API read.
	cancel(completed)
	<-stopped
	select {
	case fenceErr := <-lost:
		return stage, m, fenceErr
	default:
	}
	return stage, m, err
}

// stagedApproved reports whether fresh still approves the generation being
// staged: the exact target, or a retained, unrevoked historical generation.
func stagedApproved(fresh, staged *api.RuntimeImage, historical bool) bool {
	if fresh.UID != staged.UID {
		return false
	}
	if !historical {
		return fresh.Status.Generation == staged.Status.Generation &&
			fresh.Status.Digest == staged.Status.Digest &&
			!fresh.GenerationRevoked(staged.Status.Generation)
	}
	g, ok := fresh.GenerationRecord(staged.Status.Generation)
	return ok && g.Digest == staged.Status.Digest && !fresh.GenerationRevoked(g.Generation)
}
