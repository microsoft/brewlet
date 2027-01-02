package provisioner

import (
	"fmt"
	"path/filepath"
	"slices"

	"github.com/pelletier/go-toml/v2"
)

const (
	legacyCRIPlugin  = "io.containerd.grpc.v1.cri"
	splitCRIPlugin   = "io.containerd.cri.v1.runtime"
	splitImagePlugin = "io.containerd.cri.v1.images"
)

func mapAt(parent map[string]any, key string) map[string]any {
	child, _ := parent[key].(map[string]any)
	if child == nil {
		child = map[string]any{}
		parent[key] = child
	}
	return child
}

func runtimePlugin(version int64) (string, error) {
	switch version {
	case 2:
		return legacyCRIPlugin, nil
	case 3, 4:
		// containerd 2.x migrates version 2 files and dumps version 4, which
		// keeps the version 3 split CRI runtime and image plugin layout.
		return splitCRIPlugin, nil
	default:
		return "", fmt.Errorf("containerd config version 2, 3 or 4 required")
	}
}

func runtimePluginForConfig(config map[string]any) (string, error) {
	version, _ := config["version"].(int64)
	plugin, err := runtimePlugin(version)
	if err != nil {
		return "", err
	}
	if version == 2 && configAt(config, "plugins", splitCRIPlugin) != nil {
		return splitCRIPlugin, nil
	}
	return plugin, nil
}

func splitImageConfig(config map[string]any, plugin string) bool {
	version, _ := config["version"].(int64)
	return version != 2 || plugin == splitCRIPlugin && configAt(config, "plugins", splitImagePlugin) != nil
}

func refuseUnmanagedHandler(data []byte) error {
	var config map[string]any
	if err := toml.Unmarshal(data, &config); err != nil {
		return err
	}
	for _, name := range []string{legacyCRIPlugin, splitCRIPlugin} {
		if _, exists := configAt(config, "plugins", name, "containerd", "runtimes")["brewlet"]; exists {
			return fmt.Errorf("unmanaged brewlet handler cannot be adopted")
		}
	}
	return nil
}

func configuredRuntime(original []byte) ([]byte, error) {
	var config map[string]any
	if err := toml.Unmarshal(original, &config); err != nil {
		return nil, err
	}
	plugin, err := runtimePluginForConfig(config)
	if err != nil {
		return nil, err
	}
	if err := refuseUnmanagedHandler(original); err != nil {
		return nil, err
	}
	useSplitImages := splitImageConfig(config, plugin)
	plugins := mapAt(config, "plugins")
	containerd := mapAt(mapAt(plugins, plugin), "containerd")
	runtimes := mapAt(containerd, "runtimes")
	options := map[string]any{}
	if runc, ok := runtimes["runc"].(map[string]any); ok {
		if existing, ok := runc["options"].(map[string]any); ok {
			for k, v := range existing {
				options[k] = v
			}
		}
	}
	runtimes["brewlet"] = map[string]any{
		"runtime_type": "io.containerd.brewlet.v2",
		"pod_annotations": []string{
			"runtime-image.brewlet.sh/*",
			"runtime-generation.brewlet.sh/*",
		},
		"options": options,
	}
	if useSplitImages {
		mapAt(plugins, splitImagePlugin)["discard_unpacked_layers"] = false
	} else {
		mapAt(mapAt(plugins, legacyCRIPlugin), "containerd")["discard_unpacked_layers"] = false
	}
	return toml.Marshal(config)
}

// runtimeDropIn returns only Brewlet's additions, for hosts that merge drop-ins
// into a generated config. base supplies the runc options to copy and must import
// path, because activation would otherwise restart the host for nothing.
func runtimeDropIn(base []byte, path string) ([]byte, error) {
	full, err := configuredRuntime(base)
	if err != nil {
		return nil, err
	}
	var config map[string]any
	if err := toml.Unmarshal(full, &config); err != nil {
		return nil, err
	}
	version, _ := config["version"].(int64)
	if version != 3 {
		return nil, fmt.Errorf("k3s containerd config version 3 required, got %d", version)
	}
	imports, _ := config["imports"].([]any)
	if !slices.ContainsFunc(imports, func(v any) bool {
		pattern, _ := v.(string)
		matched, _ := filepath.Match(pattern, path)
		return matched
	}) {
		return nil, fmt.Errorf("k3s containerd config does not import %s", path)
	}
	return toml.Marshal(map[string]any{"version": version, "plugins": map[string]any{
		splitCRIPlugin: map[string]any{"containerd": map[string]any{"runtimes": map[string]any{
			"brewlet": configAt(config, "plugins", splitCRIPlugin, "containerd", "runtimes")["brewlet"]}}},
		splitImagePlugin: map[string]any{"discard_unpacked_layers": false},
	}})
}

func configAt(parent map[string]any, keys ...string) map[string]any {
	for _, key := range keys {
		parent, _ = parent[key].(map[string]any)
	}
	return parent
}

func validatePackedLayerRetention(config map[string]any) error {
	plugin, err := runtimePluginForConfig(config)
	if err != nil {
		return err
	}
	imageConfig := configAt(config, "plugins", legacyCRIPlugin, "containerd")
	if splitImageConfig(config, plugin) {
		imageConfig = configAt(config, "plugins", splitImagePlugin)
	}
	discard, exposed := imageConfig["discard_unpacked_layers"].(bool)
	if !exposed || discard {
		return fmt.Errorf("effective packed-layer retention requires explicit discard_unpacked_layers=false")
	}
	return nil
}

func validatePackedLayerConfig(data []byte) error {
	var config map[string]any
	if err := toml.Unmarshal(data, &config); err != nil {
		return err
	}
	return validatePackedLayerRetention(config)
}
