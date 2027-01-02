package node

import (
	"fmt"
	"path/filepath"
)

// HostLayout names the containerd paths and service of a supported host.
type HostLayout struct {
	Name          string
	Root          string   // containerd persistent root
	State         string   // containerd state directory, which also holds the socket
	Config        string   // main config file, read by containerd
	Managed       string   // file Brewlet edits; equals Config on standard hosts
	RegistryHosts string   // registry hosts directory
	ConfigDump    []string // host command that prints the effective config
	Services      []string // systemd units that may own containerd
}

func (l HostLayout) Socket() string { return filepath.Join(l.State, "containerd.sock") }

var StandardLayout = HostLayout{
	Name: "standard", Root: "/var/lib/containerd", State: "/run/containerd",
	Config: "/etc/containerd/config.toml", Managed: "/etc/containerd/config.toml",
	RegistryHosts: "/etc/containerd/certs.d", ConfigDump: []string{"containerd", "config", "dump"},
	Services: []string{"containerd"},
}

// K3sLayout uses a drop-in because k3s regenerates config.toml at every start.
var K3sLayout = HostLayout{
	Name: "k3s", Root: "/var/lib/rancher/k3s/agent/containerd", State: "/run/k3s/containerd",
	Config:        "/var/lib/rancher/k3s/agent/etc/containerd/config.toml",
	Managed:       "/var/lib/rancher/k3s/agent/etc/containerd/config-v3.toml.d/50-brewlet.toml",
	RegistryHosts: "/var/lib/rancher/k3s/agent/etc/containerd/certs.d",
	ConfigDump: []string{"/var/lib/rancher/k3s/data/current/bin/containerd", "-c",
		"/var/lib/rancher/k3s/agent/etc/containerd/config.toml", "config", "dump"},
	Services: []string{"k3s", "k3s-agent"},
}

// LayoutByName resolves the configured layout name; empty means standard.
// Hosts are never probed, so leftover k3s files cannot change the layout.
func LayoutByName(name string) (HostLayout, error) {
	switch name {
	case "", StandardLayout.Name:
		return StandardLayout, nil
	case K3sLayout.Name:
		return K3sLayout, nil
	}
	return HostLayout{}, fmt.Errorf("unknown containerd layout %q: want standard or k3s", name)
}

// RestartsKubelet reports whether restarting containerd also restarts the
// kubelet, which then re-admits every pod against the node's current labels.
func (l HostLayout) RestartsKubelet() bool { return l.Name == K3sLayout.Name }

// UsesDropIn reports whether Brewlet edits a drop-in instead of the main config.
func (l HostLayout) UsesDropIn() bool { return l.Managed != l.Config }
