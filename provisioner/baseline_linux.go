//go:build linux

package provisioner

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"syscall"

	"github.com/microsoft/brewlet/pkg/node"
	"github.com/pelletier/go-toml/v2"
)

// HostBaseline validates the effective host config rather than assuming that
// editing a drop-in makes containerd consume it. Activation is an explicit
// platform operation; this validator never restarts containerd speculatively.
type HostBaseline struct {
	HostRoot string
	Layout   node.HostLayout
}

func (b HostBaseline) Validate(ctx context.Context) error {
	return b.validate(ctx, false)
}

// effectiveConfig returns the host's containerd config with all imports merged.
func (b HostBaseline) effectiveConfig(ctx context.Context) ([]byte, error) {
	args := []string{"--mount=" + b.HostRoot + "/proc/1/ns/mnt", "--root=" + b.HostRoot + "/proc/1/root", "--wd=/", "--"}
	cmd := exec.CommandContext(ctx, "nsenter", append(args, b.Layout.ConfigDump...)...)
	output, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("containerd effective config validation: %w", err)
	}
	return output, nil
}

func (b HostBaseline) validate(ctx context.Context, waitForReady bool) error {
	output, err := b.effectiveConfig(ctx)
	if err != nil {
		return err
	}
	if err := validateEffectiveConfig(output); err != nil {
		return err
	}
	live, err := hostCRIStatus(ctx, b.HostRoot, b.Layout, true, waitForReady)
	if err != nil {
		return fmt.Errorf("running CRI handler validation: %w", err)
	}
	liveBytes, err := json.Marshal(map[string]any{"info": live.Info})
	if err != nil {
		return fmt.Errorf("encoding CRI status info: %w", err)
	}
	if err := validateLiveConfig(liveBytes); err != nil {
		return err
	}
	p := b.HostRoot + "/usr/local/bin/containerd-shim-brewlet-v2"
	st, err := os.Lstat(p)
	if err != nil || !st.Mode().IsRegular() || st.Mode().Perm()&0022 != 0 || st.Mode().Perm()&0111 == 0 {
		return fmt.Errorf("trusted executable host shim missing")
	}
	if stat, ok := st.Sys().(*syscall.Stat_t); !ok || stat.Uid != 0 {
		return fmt.Errorf("host shim must be root owned")
	}
	if strings.Contains(b.HostRoot, "\x00") {
		return fmt.Errorf("invalid host root")
	}
	return nil
}

func validateEffectiveConfig(data []byte) error {
	var config map[string]any
	if err := toml.Unmarshal(data, &config); err != nil {
		return err
	}
	if err := validatePackedLayerRetention(config); err != nil {
		return err
	}
	plugin, err := runtimePluginForConfig(config)
	if err != nil {
		return err
	}
	handler := configAt(config, "plugins", plugin, "containerd", "runtimes", "brewlet")
	allow, _ := handler["pod_annotations"].([]any)
	selection, pin := false, false
	for _, raw := range allow {
		annotation, _ := raw.(string)
		selection = selection || annotation == "runtime-image.brewlet.sh/*"
		pin = pin || annotation == "runtime-generation.brewlet.sh/*"
	}
	if handler["runtime_type"] != "io.containerd.brewlet.v2" || !selection || !pin {
		return fmt.Errorf("brewlet handler or required pod_annotations forwarding missing")
	}
	return nil
}

func validateLiveConfig(data []byte) error {
	var response map[string]json.RawMessage
	if err := json.Unmarshal(data, &response); err != nil {
		return err
	}
	config := response["config"]
	if config == nil {
		var info map[string]json.RawMessage
		if err := json.Unmarshal(response["info"], &info); err != nil {
			return fmt.Errorf("CRI info configuration unavailable")
		}
		config = info["config"]
	}
	var encoded string
	if json.Unmarshal(config, &encoded) == nil {
		config = []byte(encoded)
	}
	var live map[string]json.RawMessage
	if err := json.Unmarshal(config, &live); err != nil {
		return fmt.Errorf("invalid live CRI config: %w", err)
	}
	var containerd map[string]json.RawMessage
	if err := json.Unmarshal(live["containerd"], &containerd); err != nil {
		return fmt.Errorf("invalid live CRI containerd config: %w", err)
	}
	// containerd 1.x exposes this in containerd; 2.x separates image
	// configuration and may omit it from runtime-service CRI info entirely.
	// Absence is not a default: effective TOML is checked independently.
	for _, section := range []map[string]json.RawMessage{live, containerd} {
		if raw, exposed := section["discardUnpackedLayers"]; exposed {
			var discard *bool
			if err := json.Unmarshal(raw, &discard); err != nil || discard == nil || *discard {
				return fmt.Errorf("running CRI packed-layer retention is not enabled")
			}
		}
	}
	var runtimeConfig struct {
		Containerd struct {
			Runtimes map[string]struct {
				Type        string   `json:"runtimeType"`
				Annotations []string `json:"PodAnnotations"`
			} `json:"runtimes"`
		} `json:"containerd"`
	}
	if err := json.Unmarshal(config, &runtimeConfig); err != nil {
		return fmt.Errorf("invalid live CRI config: %w", err)
	}
	handler, ok := runtimeConfig.Containerd.Runtimes["brewlet"]
	if !ok || handler.Type != "io.containerd.brewlet.v2" {
		return fmt.Errorf("running CRI brewlet handler missing")
	}
	selection, pin := false, false
	for _, annotation := range handler.Annotations {
		selection = selection || annotation == "runtime-image.brewlet.sh/*"
		pin = pin || annotation == "runtime-generation.brewlet.sh/*"
	}
	if !selection || !pin {
		return fmt.Errorf("running CRI required annotation forwarding missing")
	}
	return nil
}
