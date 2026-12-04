package node

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
)

// Recover reconciles durable leases rather than resetting reference counts at
// shim/provisioner restart. Uncertainty is an error, never permission to collect.
func (s *Store) Recover(ctx context.Context, evidence Evidence) error {
	if evidence == nil {
		return fmt.Errorf("complete evidence required")
	}
	if err := s.Check(); err != nil {
		return err
	}
	entries, err := os.ReadDir(filepath.Join(s.Root, ".tasks"))
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if !uidPattern.MatchString(entry.Name()) {
			return fmt.Errorf("unrecognized durable lease")
		}
		var lease Lease
		if err := s.read(filepath.Join(s.Root, ".tasks", entry.Name(), "lease.json"), &lease); err != nil {
			return err
		}
		if err := s.recoverLease(ctx, entry.Name(), lease, evidence); err != nil {
			return err
		}
	}
	return nil
}

// RecoverRuntime reconciles only leases for id while validating the complete
// local lease inventory. Other runtimes do not gate this runtime's retirement.
func (s *Store) RecoverRuntime(ctx context.Context, id string, evidence Evidence) error {
	if evidence == nil {
		return fmt.Errorf("complete evidence required")
	}
	if err := ValidateID(id); err != nil {
		return err
	}
	leases, err := s.Leases()
	if err != nil {
		return err
	}
	for _, lease := range leases {
		if lease.Metadata.ID != id {
			continue
		}
		scoped := runtimeRecoveryEvidence{Evidence: evidence, id: id, task: lease.TaskID}
		if err := s.recoverLease(ctx, lease.TaskID, lease, scoped); err != nil {
			return err
		}
	}
	return nil
}

type runtimeRecoveryEvidence struct {
	Evidence
	id   string
	task string
}

func (e runtimeRecoveryEvidence) Gone(ctx context.Context, lease Lease) (bool, error) {
	// Release re-reads the lease under the task guard; its identity may have changed.
	if lease.TaskID != e.task || lease.Metadata.ID != e.id {
		return false, fmt.Errorf("durable lease identity changed during scoped recovery")
	}
	return e.Evidence.Gone(ctx, lease)
}

func (s *Store) recoverLease(ctx context.Context, task string, lease Lease, evidence Evidence) error {
	gone, err := evidence.Gone(ctx, lease)
	if err != nil {
		return err
	}
	if !gone {
		return nil
	}
	return s.Release(ctx, task, evidence)
}
