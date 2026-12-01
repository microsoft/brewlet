package provisioner

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strconv"
	"time"

	api "github.com/microsoft/brewlet/kubernetes/api/v1alpha1"
	"github.com/microsoft/brewlet/pkg/node"
)

// installHistorical serves pinned starts of retained generations. The shim
// records id@generation when a Pod pinned to a non-target generation finds no
// local root; each request is installed from the generation's recorded
// immutable source without moving current, or dropped when that generation is
// no longer startable so the shim reports the denial rather than waiting.
func (w *Worker) installHistorical(ctx context.Context, r *api.RuntimeImage, entry api.RuntimeEntry, requests []node.Request) error {
	var failures []error
	for _, q := range requests {
		if q.ID != entry.ID || q.Generation == 0 || q.Generation == r.Status.Generation {
			continue
		}
		h, ok := historicalRuntime(r, q.Generation)
		if !ok {
			log.Printf("runtime-generation-request-dropped id=%s generation=%d: revoked or no longer retained", entry.ID, q.Generation)
			if err := w.removeGenerationRequest(ctx, entry.ID, q.Generation); err != nil {
				return err
			}
			continue
		}
		metadata := filepath.Join(w.Store.Root, entry.ID, string(r.UID), strconv.FormatInt(q.Generation, 10), "metadata.json")
		if _, err := os.Lstat(metadata); err == nil {
			if err := w.removeGenerationRequest(ctx, entry.ID, q.Generation); err != nil {
				return err
			}
			continue
		} else if !os.IsNotExist(err) {
			return err
		}
		if w.Installer == nil {
			return fmt.Errorf("runtime installer unavailable")
		}
		started := time.Now()
		log.Printf("runtime-install-stage-start id=%s generation=%d digest=%s historical=true", h.Name, h.Status.Generation, h.Status.Digest)
		stage, m, err := w.stage(ctx, h, true)
		if err != nil {
			log.Printf("runtime-install-stage-failed id=%s generation=%d digest=%s historical=true duration=%s: %v",
				h.Name, h.Status.Generation, h.Status.Digest, time.Since(started).Round(time.Millisecond), err)
			failures = append(failures, err)
			continue
		}
		m.ID = h.Name
		m.InventoryUID = string(h.UID)
		m.Generation = h.Status.Generation
		m.SourceDigest = h.Status.Digest
		fence := func(ctx context.Context) error {
			if _, err := w.check(ctx); err != nil {
				return err
			}
			fresh, err := w.runtime(ctx, entry.ID)
			if err != nil {
				return err
			}
			if !stagedApproved(fresh, h, true) {
				return fmt.Errorf("historical runtime generation no longer approved at publication fence")
			}
			return nil
		}
		if err := w.Store.Publish(ctx, stage, m, fence); err != nil {
			return err
		}
		log.Printf("runtime-install-stage-complete id=%s generation=%d digest=%s historical=true duration=%s",
			h.Name, h.Status.Generation, h.Status.Digest, time.Since(started).Round(time.Millisecond))
		if err := w.removeGenerationRequest(ctx, entry.ID, q.Generation); err != nil {
			return err
		}
	}
	return errors.Join(failures...)
}

func (w *Worker) removeGenerationRequest(ctx context.Context, id string, generation int64) error {
	if _, err := w.check(ctx); err != nil {
		return err
	}
	return w.Store.RemoveGenerationRequest(id, generation)
}
