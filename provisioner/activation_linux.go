//go:build linux

package provisioner

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"time"

	"github.com/microsoft/brewlet/pkg/node"
)

type activationRecord struct {
	ProfileUID         string `json:"profileUID"`
	NodeUID            string `json:"nodeUID"`
	OriginalConfig     string `json:"originalConfig"`
	DesiredConfig      string `json:"desiredConfig"`
	DesiredBinary      string `json:"desiredBinary"`
	BinaryFile         string `json:"binaryFile,omitempty"`
	PreviousBinary     string `json:"previousBinary,omitempty"`
	PreviousBinaryFile string `json:"previousBinaryFile,omitempty"`
	RestartRequired    bool   `json:"restartRequired"`
	RestartPending     bool   `json:"restartPending,omitempty"`
	ConfigChanged      bool   `json:"configChanged"`
	Service            string `json:"service,omitempty"`
	Phase              string `json:"phase"`
}

// HostActivation journals the original host state before installing anything.
// The worker's exclusive writer lock must cover Ensure and Restore.
type HostActivation struct {
	HostRoot         string
	Layout           node.HostLayout
	InventoryRoot    string
	SourceBinary     string
	ProfileUID       string
	NodeUID          string
	runHost          func(context.Context, ...string) error
	runCRI           func(context.Context, bool) error
	validateBaseline func(context.Context, bool) error
	dumpConfig       func(context.Context) ([]byte, error)
}

func (a HostActivation) journal() string { return filepath.Join(a.InventoryRoot, ".host") }
func (a HostActivation) config() string {
	return filepath.Join(a.HostRoot, a.Layout.Managed)
}

// service returns the active systemd unit that runs containerd on this host.
func (a HostActivation) service(ctx context.Context) (string, error) {
	var last error
	for _, unit := range a.Layout.Services {
		if last = a.host(ctx, "systemctl", "is-active", "--quiet", unit); last == nil {
			return unit, nil
		}
	}
	if a.Layout.RestartsKubelet() {
		last = fmt.Errorf("%w: %w", errHostRestarting, last)
	}
	return "", last
}

const emptyDropIn = "version = 3\n"

// ensureDropIn creates the empty drop-in that the activation journal then treats
// as the original config, so Restore returns k3s to its own generated config.
// Hosts that cannot use a drop-in are refused before anything is written.
func (a HostActivation) ensureDropIn(ctx context.Context) error {
	if !a.Layout.UsesDropIn() {
		return nil
	}
	if _, err := a.desiredConfig(nil); err != nil {
		return err
	}
	// Another imported drop-in may define the handler that this one would override.
	merged, err := a.effectiveConfig(ctx)
	if err != nil {
		return err
	}
	if err := refuseUnmanagedHandler(merged); err != nil {
		return err
	}
	if err := trustedFile(a.config()); err == nil {
		b, err := os.ReadFile(a.config())
		if err == nil && string(b) != emptyDropIn {
			err = fmt.Errorf("unmanaged containerd drop-in %s cannot be adopted", a.Layout.Managed)
		}
		return err
	} else if !os.IsNotExist(err) {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(a.config()), 0755); err != nil {
		return err
	}
	return writeDurable(a.config(), []byte(emptyDropIn), 0644)
}

// removeDropIn deletes a drop-in that holds nothing but the placeholder.
func (a HostActivation) removeDropIn() error {
	if !a.Layout.UsesDropIn() {
		return nil
	}
	b, err := os.ReadFile(a.config())
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil || string(b) != emptyDropIn {
		return err
	}
	if err := os.Remove(a.config()); err != nil {
		return err
	}
	return syncDir(filepath.Dir(a.config()))
}

func (a HostActivation) desiredConfig(original []byte) ([]byte, error) {
	if !a.Layout.UsesDropIn() {
		return configuredRuntime(original)
	}
	path := filepath.Join(a.HostRoot, a.Layout.Config)
	if err := trustedFile(path); err != nil {
		return nil, err
	}
	base, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return runtimeDropIn(base, a.Layout.Managed)
}
func (a HostActivation) binary() string {
	return filepath.Join(a.HostRoot, "usr/local/bin/containerd-shim-brewlet-v2")
}
func (a HostActivation) shimFile(record activationRecord) string {
	name := record.BinaryFile
	if name == "" {
		name = "desired-shim"
	}
	return filepath.Join(a.journal(), name)
}
func (a HostActivation) host(ctx context.Context, args ...string) error {
	if a.runHost != nil {
		return a.runHost(ctx, args...)
	}
	callCtx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	command := []string{"--mount=" + a.HostRoot + "/proc/1/ns/mnt", "--root=" + a.HostRoot + "/proc/1/root", "--wd=/", "--"}
	command = append(command, args...)
	out, err := exec.CommandContext(callCtx, "nsenter", command...).CombinedOutput()
	if err != nil {
		return fmt.Errorf("host %s: %w: %.2048s", args[0], err, out)
	}
	return nil
}

func (a HostActivation) checkCRI(ctx context.Context, verbose, waitForReady bool) error {
	if a.runCRI != nil {
		return a.runCRI(ctx, verbose)
	}
	_, err := hostCRIStatus(ctx, a.HostRoot, a.Layout, verbose, waitForReady)
	return err
}

func (a HostActivation) validateHostBaseline(ctx context.Context, restarted bool) error {
	if a.validateBaseline != nil {
		return a.validateBaseline(ctx, restarted)
	}
	return (HostBaseline{HostRoot: a.HostRoot, Layout: a.Layout}).validate(ctx, restarted)
}

func (a HostActivation) effectiveConfig(ctx context.Context) ([]byte, error) {
	if a.dumpConfig != nil {
		return a.dumpConfig(ctx)
	}
	return (HostBaseline{HostRoot: a.HostRoot, Layout: a.Layout}).effectiveConfig(ctx)
}

// interrupted reports whether an unfinished activation may have left the
// recorded unit inactive. Only then may Ensure start a unit that is down.
func (a HostActivation) interrupted(record activationRecord) bool {
	return a.Layout.RestartsKubelet() && record.Phase == "Applied" && slices.Contains(a.Layout.Services, record.Service)
}

// restartContainerd clears systemd's start rate limit first so back-to-back
// activation and rollback restarts cannot leave containerd in start-limit-hit.
// recorded names the journaled unit, which a failed restart may leave inactive.
func (a HostActivation) restartContainerd(ctx context.Context, recorded string) error {
	unit := a.Layout.Services[0]
	if len(a.Layout.Services) > 1 {
		active, err := a.service(ctx)
		if err != nil {
			if !slices.Contains(a.Layout.Services, recorded) {
				return fmt.Errorf("no active containerd service: %w", err)
			}
			active = recorded
		}
		unit = active
	}
	_ = a.host(ctx, "systemctl", "reset-failed", unit)
	if err := a.host(ctx, "systemctl", "restart", unit); err != nil {
		return fmt.Errorf("restarting %s: %w", unit, err)
	}
	return nil
}
func fileHash(path string) (string, error) {
	if err := trustedFile(path); err != nil {
		return "", err
	}
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}
func writeDurable(path string, data []byte, mode os.FileMode) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".activation-file-")
	if err != nil {
		return err
	}

	defer os.Remove(f.Name())
	if err = f.Chmod(mode); err == nil {
		_, err = f.Write(data)
	}
	if err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	if err = os.Rename(f.Name(), path); err != nil {
		return err
	}
	d, err := os.Open(filepath.Dir(path))
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}
func copyDurable(source, target string, mode os.FileMode) error {
	if err := trustedFile(source); err != nil {
		return err
	}
	in, err := os.Open(source)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.CreateTemp(filepath.Dir(target), ".activation-copy-")
	if err != nil {
		return err
	}
	defer os.Remove(out.Name())
	if err = out.Chmod(mode); err == nil {
		_, err = io.Copy(out, in)
	}
	if err == nil {
		err = out.Sync()
	}
	closeErr := out.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	if err := os.Rename(out.Name(), target); err != nil {
		return err
	}
	d, err := os.Open(filepath.Dir(target))
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}
func (a HostActivation) save(record activationRecord) error {
	b, err := json.Marshal(record)
	if err != nil {
		return err
	}
	return writeDurable(filepath.Join(a.journal(), "state.json"), b, 0600)
}
func (a HostActivation) load() (activationRecord, error) {
	var record activationRecord
	if err := node.NewStore(a.journal()).Check(); err != nil {
		return record, err
	}
	p := filepath.Join(a.journal(), "state.json")
	if err := trustedFile(p); err != nil {
		return record, err
	}
	b, err := os.ReadFile(p)
	if err != nil {
		return record, err
	}
	if err := json.Unmarshal(b, &record); err != nil {
		return record, err
	}
	if record.ProfileUID != a.ProfileUID || record.NodeUID != a.NodeUID {
		return record, fmt.Errorf("ownership-fence-failed: foreign host activation journal")
	}
	for _, name := range []string{record.BinaryFile, record.PreviousBinaryFile} {
		if name != "" && (filepath.Base(name) != name || name == "." || name == "..") {
			return record, fmt.Errorf("invalid activation binary journal path")
		}
	}
	switch record.Phase {
	case "Prepared", "Applied", "Committed", "Restored":
	default:
		return record, fmt.Errorf("unknown activation transaction phase")
	}
	return record, nil
}
func (a HostActivation) prepare(ctx context.Context, policy string, fence func(context.Context) error) (activationRecord, error) {
	var record activationRecord
	if entries, err := os.ReadDir(filepath.Join(a.InventoryRoot, ".staging")); err == nil && len(entries) > 0 {
		return record, fmt.Errorf("unmanaged staging workspace cannot be adopted before activation")
	} else if err != nil && !os.IsNotExist(err) {
		return record, err
	}
	if err := a.ensureDropIn(ctx); err != nil {
		return record, err
	}
	if err := trustedFile(a.config()); err != nil {
		return record, err
	}
	if _, err := os.Lstat(a.binary()); err == nil {
		return record, fmt.Errorf("unmanaged shim binary cannot be adopted")
	} else if !os.IsNotExist(err) {
		return record, err
	}
	if err := node.NewStore(filepath.Dir(a.binary())).Check(); err != nil {
		return record, err
	}
	original, err := os.ReadFile(a.config())
	if err != nil {
		return record, err
	}
	desired := original
	if policy == "validated" {
		desired, err = a.desiredConfig(original)
	} else {
		err = validatePackedLayerConfig(original)
	}
	if err != nil {
		return record, err
	}
	if err := fence(ctx); err != nil {
		return record, err
	}
	stage, err := os.MkdirTemp(a.InventoryRoot, ".activation-")
	if err != nil {
		return record, err
	}
	if err := writeDurable(filepath.Join(stage, "original-config"), original, 0600); err != nil {
		return record, err
	}
	if err := writeDurable(filepath.Join(stage, "desired-config"), desired, 0600); err != nil {
		return record, err
	}
	if err := copyDurable(a.SourceBinary, filepath.Join(stage, "desired-shim"), 0755); err != nil {
		return record, err
	}
	record = activationRecord{ProfileUID: a.ProfileUID, NodeUID: a.NodeUID, ConfigChanged: policy == "validated", RestartRequired: policy == "validated", Phase: "Prepared"}
	record.OriginalConfig, err = fileHash(filepath.Join(stage, "original-config"))
	if err != nil {
		return record, err
	}
	record.DesiredConfig, err = fileHash(filepath.Join(stage, "desired-config"))
	if err != nil {
		return record, err
	}
	record.DesiredBinary, err = fileHash(filepath.Join(stage, "desired-shim"))
	if err != nil {
		return record, err
	}
	b, err := json.Marshal(record)
	if err != nil {
		return record, err
	}
	if err := writeDurable(filepath.Join(stage, "state.json"), b, 0600); err != nil {
		return record, err
	}
	if err := fence(ctx); err != nil {
		return record, err
	}
	if _, err := os.Lstat(a.journal()); !os.IsNotExist(err) {
		return record, fmt.Errorf("activation journal unexpectedly exists")
	}
	if err := os.Rename(stage, a.journal()); err != nil {
		return record, err
	}
	d, err := os.Open(a.InventoryRoot)
	if err != nil {
		return record, err
	}
	err = d.Sync()
	d.Close()
	if err != nil {
		return record, err
	}
	return record, nil
}
func (a HostActivation) Ensure(ctx context.Context, policy string, fence func(context.Context) error) error {
	if fence == nil || a.ProfileUID == "" || a.NodeUID == "" {
		return fmt.Errorf("activation requires UID-bound fresh fence")
	}
	if policy != "validated" && policy != "none" {
		return fmt.Errorf("unsupported containerd restart policy")
	}
	if policy == "none" && a.Layout.UsesDropIn() {
		return fmt.Errorf("the %s containerd layout requires containerdRestart: validated", a.Layout.Name)
	}
	if err := fence(ctx); err != nil {
		return err
	}
	if err := a.host(ctx, a.Layout.ConfigDump[0], "--version"); err != nil {
		return fmt.Errorf("host activation prerequisite missing: %w", err)
	}
	record, err := a.load()
	fresh := os.IsNotExist(err)
	if err != nil && !fresh {
		return err
	}
	service, err := a.service(ctx)
	if err == nil {
		err = a.checkCRI(ctx, false, false)
	}
	if err != nil {
		if !a.interrupted(record) {
			return fmt.Errorf("host activation prerequisite missing: %w", err)
		}
		service = record.Service
	}
	if fresh {
		if record, err = a.prepare(ctx, policy, fence); err != nil {
			return err
		}
	}
	sourceHash, err := fileHash(a.SourceBinary)
	if err != nil {
		return err
	}
	if sourceHash != record.DesiredBinary && record.Phase == "Committed" {
		if hash, err := fileHash(a.binary()); err != nil || hash != record.DesiredBinary {
			return fmt.Errorf("shim upgrade found an externally changed binary")
		}
		if err := fence(ctx); err != nil {
			return err
		}
		name := "shim-" + sourceHash
		if err := copyDurable(a.SourceBinary, filepath.Join(a.journal(), name), 0755); err != nil {
			return err
		}
		record.PreviousBinary = record.DesiredBinary
		record.PreviousBinaryFile = record.BinaryFile
		if record.PreviousBinaryFile == "" {
			record.PreviousBinaryFile = "desired-shim"
		}
		record.DesiredBinary = sourceHash
		record.BinaryFile = name
		record.RestartRequired = policy == "validated"
		record.Phase = "Prepared"
		if err := fence(ctx); err != nil {
			return err
		}
		if err := a.save(record); err != nil {
			return err
		}
	}
	if hash, err := fileHash(a.shimFile(record)); err != nil || hash != record.DesiredBinary {
		return fmt.Errorf("staged shim verification failed")
	}
	if hash, err := fileHash(filepath.Join(a.journal(), "desired-config")); err != nil || hash != record.DesiredConfig {
		return fmt.Errorf("staged containerd config verification failed")
	}
	configHash, err := fileHash(a.config())
	if err != nil {
		return err
	}
	resumingApplied := record.Phase == "Applied"
	binaryHash, binaryErr := fileHash(a.binary())
	if record.Phase == "Committed" && configHash == record.DesiredConfig && binaryErr == nil && binaryHash == record.DesiredBinary {
		return nil
	}
	if configHash != record.OriginalConfig && configHash != record.DesiredConfig {
		return fmt.Errorf("host config changed outside the activation transaction")
	}
	if policy == "none" && configHash != record.DesiredConfig {
		return fmt.Errorf("none policy cannot change or repair containerd configuration")
	}
	if binaryErr != nil && !os.IsNotExist(binaryErr) {
		return binaryErr
	}
	if binaryErr == nil && binaryHash != record.DesiredBinary && binaryHash != record.PreviousBinary {
		return fmt.Errorf("host shim changed outside the activation transaction")
	}
	if err := fence(ctx); err != nil {
		return err
	}
	if err := copyDurable(a.shimFile(record), a.binary(), 0755); err != nil {
		return err
	}
	if record.RestartRequired {
		if err := fence(ctx); err != nil {
			return err
		}
		if record.ConfigChanged && (configHash != record.DesiredConfig || resumingApplied) {
			record.RestartPending = true
		}
	}
	record.Service = service
	record.Phase = "Applied"
	if err := fence(ctx); err != nil {
		return err
	}
	if err := a.save(record); err != nil {
		return err
	}
	if record.RestartRequired {
		if err := fence(ctx); err != nil {
			return err
		}
		if err := copyDurable(filepath.Join(a.journal(), "desired-config"), a.config(), 0644); err != nil {
			return err
		}
	}
	activate := func() error {
		if err := fence(ctx); err != nil {
			return err
		}
		if err := a.host(ctx, a.Layout.ConfigDump...); err != nil {
			return err
		}
		restart := record.RestartPending ||
			(record.ConfigChanged && configHash != record.DesiredConfig) ||
			(resumingApplied && record.ConfigChanged && record.RestartRequired)
		if restart {
			if !record.RestartPending {
				record.RestartPending = true
				if err := fence(ctx); err != nil {
					return err
				}
				if err := a.save(record); err != nil {
					return err
				}
			}
			if err := fence(ctx); err != nil {
				return err
			}
			if err := a.restartContainerd(ctx, record.Service); err != nil {
				return err
			}
		}
		if err := a.validateHostBaseline(ctx, restart); err != nil {
			return err
		}
		if err := fence(ctx); err != nil {
			return err
		}
		committed := record
		committed.Phase = "Committed"
		committed.RestartPending = false
		committed.PreviousBinary = ""
		committed.PreviousBinaryFile = ""
		if err := a.save(committed); err != nil {
			return err
		}
		record = committed
		return nil
	}
	if err := activate(); err != nil {
		if fenceErr := fence(ctx); fenceErr != nil {
			return fenceErr
		}
		restore := func() error { return a.Restore(ctx, fence) }
		if record.PreviousBinary != "" {
			restore = func() error { return a.restorePrevious(ctx, record, fence) }
		}
		if restoreErr := restore(); restoreErr != nil {
			return fmt.Errorf("activation: %v; rollback blocked: %v", err, restoreErr)
		}
		// Not wrapped: the handler is gone, so a restarting host must not stay advertised.
		return fmt.Errorf("activation rolled back: %v", err)
	}
	if sourceHash != record.DesiredBinary {
		return a.Ensure(ctx, policy, fence)
	}
	return nil
}

func (a HostActivation) restorePrevious(ctx context.Context, record activationRecord, fence func(context.Context) error) error {
	previous := filepath.Join(a.journal(), record.PreviousBinaryFile)
	if hash, err := fileHash(previous); err != nil || hash != record.PreviousBinary {
		return fmt.Errorf("previous committed shim backup corrupt")
	}
	if err := fence(ctx); err != nil {
		return err
	}
	if err := copyDurable(previous, a.binary(), 0755); err != nil {
		return err
	}
	if record.RestartRequired {
		if err := fence(ctx); err != nil {
			return err
		}
		record.RestartPending = true
		if err := a.save(record); err != nil {
			return err
		}
		if err := a.restartContainerd(ctx, record.Service); err != nil {
			return err
		}
	}
	if err := a.validateHostBaseline(ctx, record.RestartRequired); err != nil {
		return err
	}
	record.DesiredBinary = record.PreviousBinary
	record.BinaryFile = record.PreviousBinaryFile
	record.PreviousBinary = ""
	record.PreviousBinaryFile = ""
	record.Phase = "Committed"
	record.RestartPending = false
	if err := fence(ctx); err != nil {
		return err
	}
	return a.save(record)
}
func (a HostActivation) Restore(ctx context.Context, fence func(context.Context) error) error {
	if fence == nil {
		return fmt.Errorf("fresh cleanup fence required")
	}
	if err := fence(ctx); err != nil {
		return err
	}
	record, err := a.load()
	if os.IsNotExist(err) {
		return a.removeDropIn()
	}
	if err != nil {
		return err
	}
	original, err := fileHash(filepath.Join(a.journal(), "original-config"))
	if err != nil {
		return err
	}
	if original != record.OriginalConfig {
		return fmt.Errorf("activation backup config corrupt")
	}
	current, err := fileHash(a.config())
	if err != nil {
		return err
	}
	if current != record.OriginalConfig && current != record.DesiredConfig {
		return fmt.Errorf("refusing to overwrite externally changed containerd config")
	}
	if record.ConfigChanged {
		if err := fence(ctx); err != nil {
			return err
		}
		if err := copyDurable(filepath.Join(a.journal(), "original-config"), a.config(), 0644); err != nil {
			return err
		}
	}
	if hash, err := fileHash(a.binary()); err == nil {
		if hash != record.DesiredBinary && hash != record.PreviousBinary {
			return fmt.Errorf("refusing to remove externally changed shim binary")
		}
		if err := fence(ctx); err != nil {
			return err
		}
		if err := os.Remove(a.binary()); err != nil {
			return err
		}
		if err := syncDir(filepath.Dir(a.binary())); err != nil {
			return err
		}
	} else if !os.IsNotExist(err) {
		return err
	}
	if record.ConfigChanged {
		if err := fence(ctx); err != nil {
			return err
		}
		record.RestartPending = true
		if err := a.save(record); err != nil {
			return err
		}
		if err := a.restartContainerd(ctx, record.Service); err != nil {
			return err
		}
		if _, err := a.service(ctx); err != nil {
			return err
		}
		if err := a.checkCRI(ctx, true, true); err != nil {
			return err
		}
	}
	if hash, err := fileHash(a.config()); err != nil || hash != record.OriginalConfig {
		return fmt.Errorf("original containerd config restoration not observed")
	}
	if _, err := os.Lstat(a.binary()); !os.IsNotExist(err) {
		return fmt.Errorf("owned shim removal not observed")
	}
	if err := fence(ctx); err != nil {
		return err
	}
	record.Phase = "Restored"
	record.RestartPending = false
	if err := a.save(record); err != nil {
		return err
	}
	if err := fence(ctx); err != nil {
		return err
	}
	archive := filepath.Join(a.InventoryRoot, fmt.Sprintf(".host-restored-%s-%d", a.ProfileUID, time.Now().UnixNano()))
	if err := os.Rename(a.journal(), archive); err != nil {
		return err
	}
	if err := syncDir(a.InventoryRoot); err != nil {
		return err
	}
	return a.removeDropIn()
}
