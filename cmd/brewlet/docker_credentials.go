package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/microsoft/brewlet/pkg/artifact"
)

const dockerHubKey = "https://index.docker.io/v1/"

type dockerAuth struct {
	Auth          string `json:"auth"`
	Username      string `json:"username"`
	Password      string `json:"password"`
	IdentityToken string `json:"identitytoken"`
	RegistryToken string `json:"registrytoken"`
}

type dockerClientConfig struct {
	Auths       map[string]dockerAuth `json:"auths"`
	CredsStore  string                `json:"credsStore"`
	CredHelpers map[string]string     `json:"credHelpers"`
}

func dockerRegistryKeys(reg *artifact.Registry) []string {
	host := reg.Origin.Host
	if host == "docker.io" {
		return []string{dockerHubKey, "docker.io", "index.docker.io"}
	}
	return []string{host, reg.Origin.Scheme + "://" + host, reg.Origin.Scheme + "://" + host + "/v1/"}
}

func dockerCredentials(ctx context.Context, reg *artifact.Registry) (registryCredential, error) {
	dir := os.Getenv("DOCKER_CONFIG")
	if dir == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return registryCredential{}, fmt.Errorf("Docker configuration home: %w", err)
		}
		dir = filepath.Join(home, ".docker")
	}
	file, err := os.Open(filepath.Join(dir, "config.json"))
	if errors.Is(err, os.ErrNotExist) {
		return registryCredential{}, nil
	}
	if err != nil {
		return registryCredential{}, fmt.Errorf("open Docker configuration: %w", err)
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, 4<<20+1))
	if err != nil {
		return registryCredential{}, fmt.Errorf("read Docker configuration: %w", err)
	}
	if len(data) > 4<<20 {
		return registryCredential{}, fmt.Errorf("Docker configuration exceeds 4 MiB")
	}
	var config *dockerClientConfig
	decoder := json.NewDecoder(bytes.NewReader(data))
	if err := decoder.Decode(&config); err != nil {
		return registryCredential{}, fmt.Errorf("decode Docker configuration: %w", err)
	}
	if config == nil {
		return registryCredential{}, fmt.Errorf("decode Docker configuration: expected an object")
	}
	if err := decoder.Decode(&struct{}{}); err != io.EOF {
		return registryCredential{}, fmt.Errorf("decode Docker configuration: unexpected trailing data")
	}
	keys := dockerRegistryKeys(reg)
	server := keys[0]
	helper := ""
	for _, key := range keys {
		if configured, ok := config.CredHelpers[key]; ok {
			helper = configured
			server = key
			if helper == "" {
				return registryCredential{}, fmt.Errorf("empty Docker credential helper for %s", key)
			}
			break
		}
	}
	if helper == "" {
		helper = config.CredsStore
	}
	if helper != "" {
		return dockerHelperCredentials(ctx, helper, server)
	}
	for _, key := range keys {
		auth, ok := config.Auths[key]
		if !ok {
			continue
		}
		if auth.IdentityToken != "" || auth.RegistryToken != "" {
			return registryCredential{}, fmt.Errorf("Docker identity or registry token for %s is unsupported", key)
		}
		if auth.Auth != "" {
			raw, err := base64.StdEncoding.DecodeString(auth.Auth)
			if err != nil {
				raw, err = base64.RawStdEncoding.DecodeString(auth.Auth)
			}
			if err != nil {
				return registryCredential{}, fmt.Errorf("invalid Docker auth for %s", key)
			}
			username, password, ok := strings.Cut(string(raw), ":")
			if !ok || username == "" {
				return registryCredential{}, fmt.Errorf("invalid Docker auth for %s", key)
			}
			if username == "<token>" {
				return registryCredential{}, fmt.Errorf("Docker identity token for %s is unsupported", key)
			}
			return registryCredential{Username: username, Password: password}, nil
		}
		if auth.Username == "<token>" {
			return registryCredential{}, fmt.Errorf("Docker identity token for %s is unsupported", key)
		}
		if auth.Username == "" && auth.Password != "" {
			return registryCredential{}, fmt.Errorf("invalid Docker auth for %s", key)
		}
		return registryCredential{Username: auth.Username, Password: auth.Password}, nil
	}
	return registryCredential{}, nil
}

var dockerHelperName = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]*$`)

// boundedHelperOutput names its buffer instead of embedding it so io.Copy
// cannot bypass the bound through a promoted bytes.Buffer.ReadFrom.
type boundedHelperOutput struct {
	buffer   bytes.Buffer
	overflow bool
}

func (b *boundedHelperOutput) Write(p []byte) (int, error) {
	n := len(p)
	remaining := (1 << 20) - b.buffer.Len()
	if len(p) > remaining {
		b.overflow = true
		p = p[:remaining]
	}
	_, _ = b.buffer.Write(p)
	return n, nil
}

func dockerHelperCredentials(ctx context.Context, helper, server string) (registryCredential, error) {
	if !dockerHelperName.MatchString(helper) {
		return registryCredential{}, fmt.Errorf("invalid Docker credential helper name")
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "docker-credential-"+helper, "get")
	cmd.Stdin = strings.NewReader(server + "\n")
	cmd.WaitDelay = time.Second
	var output boundedHelperOutput
	cmd.Stdout = &output
	err := cmd.Run()
	if ctx.Err() != nil {
		return registryCredential{}, fmt.Errorf("Docker credential helper %q for %s: %w", helper, server, ctx.Err())
	}
	if output.overflow {
		return registryCredential{}, fmt.Errorf("Docker credential helper %q returned too much data", helper)
	}
	if err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) && strings.TrimSpace(output.buffer.String()) == "credentials not found in native keychain" {
			return registryCredential{}, nil
		}
		return registryCredential{}, fmt.Errorf("Docker credential helper %q for %s failed: %w", helper, server, err)
	}
	var result struct {
		Username string `json:"Username"`
		Secret   string `json:"Secret"`
	}
	if err := json.Unmarshal(output.buffer.Bytes(), &result); err != nil || result.Username == "" {
		return registryCredential{}, fmt.Errorf("Docker credential helper %q for %s returned invalid credentials", helper, server)
	}
	if result.Username == "<token>" {
		return registryCredential{}, fmt.Errorf("Docker credential helper %q returned an unsupported identity token", helper)
	}
	return registryCredential{Username: result.Username, Password: result.Secret}, nil
}

func setDockerCredentials(ctx context.Context, reg *artifact.Registry) error {
	credential, err := dockerCredentials(ctx, reg)
	if err != nil {
		return err
	}
	reg.Username, reg.Password = credential.Username, credential.Password
	return nil
}
