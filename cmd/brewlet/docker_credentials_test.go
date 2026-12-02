package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/microsoft/brewlet/pkg/artifact"
)

func testDockerConfig(t *testing.T, config any) string {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("DOCKER_CONFIG", dir)
	t.Setenv("BREWLET_REGISTRY_USERNAME", "")
	t.Setenv("BREWLET_REGISTRY_PASSWORD", "")
	t.Setenv("BREWLET_REGISTRY_ORIGIN", "")
	if config != nil {
		data, err := json.Marshal(config)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "config.json"), data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func testDockerHelper(t *testing.T, name, script string) {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "docker-credential-"+name)
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"+script+"\n"), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
}

func testDockerRegistry(t *testing.T, ref string) *artifact.Registry {
	t.Helper()
	reg, err := artifact.NewRegistry(ref, false)
	if err != nil {
		t.Fatal(err)
	}
	return reg
}

func TestDockerCredentialSelection(t *testing.T) {
	t.Run("per-registry helper overrides store and auths", func(t *testing.T) {
		testDockerConfig(t, map[string]any{
			"credHelpers": map[string]string{"one.example:5000": "specific"},
			"credsStore":  "missing",
			"auths":       map[string]any{"one.example:5000": map[string]string{"auth": base64.StdEncoding.EncodeToString([]byte("inline:secret"))}},
		})
		testDockerHelper(t, "specific", `read server
[ "$1" = get ] && [ "$server" = one.example:5000 ] || exit 3
printf '{"Username":"specific","Secret":"secret"}'`)
		got, err := dockerCredentials(context.Background(), testDockerRegistry(t, "one.example:5000/app:latest"))
		if err != nil || got != (registryCredential{"specific", "secret"}) {
			t.Fatalf("got %+v, %v", got, err)
		}
	})
	t.Run("default store", func(t *testing.T) {
		testDockerConfig(t, map[string]any{
			"credsStore": "default",
			"auths":      map[string]any{"two.example": map[string]string{"auth": base64.StdEncoding.EncodeToString([]byte("inline:secret"))}},
		})
		testDockerHelper(t, "default", `read server
[ "$server" = two.example ] || exit 3
printf '{"Username":"default","Secret":"secret"}'`)
		got, err := dockerCredentials(context.Background(), testDockerRegistry(t, "two.example/app:latest"))
		if err != nil || got != (registryCredential{"default", "secret"}) {
			t.Fatalf("got %+v, %v", got, err)
		}
	})
	t.Run("Docker Hub legacy key", func(t *testing.T) {
		testDockerConfig(t, map[string]any{"credHelpers": map[string]string{dockerHubKey: "hub"}})
		testDockerHelper(t, "hub", `read server
[ "$server" = https://index.docker.io/v1/ ] || exit 3
printf '{"Username":"hub","Secret":"secret"}'`)
		got, err := dockerCredentials(context.Background(), testDockerRegistry(t, "docker.io/library/alpine:latest"))
		if err != nil || got.Username != "hub" {
			t.Fatalf("got %+v, %v", got, err)
		}
	})
	t.Run("Docker Hub inline auth aliases", func(t *testing.T) {
		for _, key := range []string{dockerHubKey, "docker.io", "index.docker.io"} {
			testDockerConfig(t, map[string]any{"auths": map[string]any{key: map[string]string{"username": "hub", "password": "secret"}}})
			for _, ref := range []string{"alpine", "index.docker.io/library/alpine:latest"} {
				got, err := dockerCredentials(context.Background(), testDockerRegistry(t, ref))
				if err != nil || got != (registryCredential{"hub", "secret"}) {
					t.Fatalf("%s with %s: got %+v, %v", ref, key, got, err)
				}
			}
		}
	})
	t.Run("inline auth and origin isolation", func(t *testing.T) {
		testDockerConfig(t, map[string]any{"auths": map[string]any{
			"https://one.example": map[string]string{"auth": base64.StdEncoding.EncodeToString([]byte("inline:secret:extra"))},
			"two.example":         map[string]string{"username": "other", "password": "other-secret"},
		}})
		for _, tc := range []struct {
			ref  string
			want registryCredential
		}{
			{"one.example/app:latest", registryCredential{"inline", "secret:extra"}},
			{"one.example:5000/app:latest", registryCredential{}},
			{"two.example/app:latest", registryCredential{"other", "other-secret"}},
			{"three.example/app:latest", registryCredential{}},
		} {
			got, err := dockerCredentials(context.Background(), testDockerRegistry(t, tc.ref))
			if err != nil || got != tc.want {
				t.Fatalf("%s: got %+v, %v", tc.ref, got, err)
			}
		}
	})
	t.Run("missing configuration", func(t *testing.T) {
		testDockerConfig(t, nil)
		got, err := dockerCredentials(context.Background(), testDockerRegistry(t, "one.example/app:latest"))
		if err != nil || got != (registryCredential{}) {
			t.Fatalf("got %+v, %v", got, err)
		}
	})
	t.Run("default configuration directory", func(t *testing.T) {
		dir := t.TempDir()
		t.Setenv("HOME", dir)
		t.Setenv("DOCKER_CONFIG", "")
		if err := os.Mkdir(filepath.Join(dir, ".docker"), 0700); err != nil {
			t.Fatal(err)
		}
		data := `{"auths":{"one.example":{"auth":"dXNlcjpwYXNz"}}}`
		if err := os.WriteFile(filepath.Join(dir, ".docker", "config.json"), []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
		got, err := dockerCredentials(context.Background(), testDockerRegistry(t, "one.example/app:latest"))
		if err != nil || got != (registryCredential{"user", "pass"}) {
			t.Fatalf("got %+v, %v", got, err)
		}
	})
}

func TestDockerCredentialFailures(t *testing.T) {
	for _, tc := range []struct {
		name, script, want string
		anonymous          bool
	}{
		{"missing login", `printf 'credentials not found in native keychain'; exit 1`, "", true},
		{"helper failure", `printf 'do-not-print-secret'; exit 1`, "failed", false},
		{"invalid output", `printf 'do-not-print-secret'`, "invalid credentials", false},
		{"identity token", `printf '{"Username":"<token>","Secret":"do-not-print-secret"}'`, "unsupported identity token", false},
		{"oversized output", `printf '{"Username":"user","Secret":"'; head -c 1100000 /dev/zero | tr '\0' a; printf '"}'`, "too much data", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			testDockerConfig(t, map[string]any{
				"credsStore": "test",
				"auths":      map[string]any{"one.example": map[string]string{"auth": base64.StdEncoding.EncodeToString([]byte("inline:secret"))}},
			})
			testDockerHelper(t, "test", tc.script)
			got, err := dockerCredentials(context.Background(), testDockerRegistry(t, "one.example/app:latest"))
			if tc.anonymous {
				if err != nil || got != (registryCredential{}) {
					t.Fatalf("got %+v, %v", got, err)
				}
			} else if err == nil || !strings.Contains(err.Error(), tc.want) || strings.Contains(err.Error(), "do-not-print-secret") {
				t.Fatalf("unexpected error: %v", err)
			}
		})
	}
	for _, tc := range []struct {
		name   string
		config any
	}{
		{"invalid helper name", map[string]any{"credsStore": "../helper"}},
		{"missing helper", map[string]any{"credsStore": "does-not-exist-brewlet-test"}},
		{"invalid auth", map[string]any{"auths": map[string]any{"one.example": map[string]string{"auth": "not-base64"}}}},
		{"inline identity token", map[string]any{"auths": map[string]any{"one.example": map[string]string{"identitytoken": "secret"}}}},
		{"encoded identity token", map[string]any{"auths": map[string]any{"one.example": map[string]string{"auth": base64.StdEncoding.EncodeToString([]byte("<token>:secret"))}}}},
		{"inline registry token", map[string]any{"auths": map[string]any{"one.example": map[string]string{"registrytoken": "secret"}}}},
		{"password without username", map[string]any{"auths": map[string]any{"one.example": map[string]string{"password": "secret"}}}},
		{"empty registry helper", map[string]any{
			"credHelpers": map[string]string{"one.example": ""},
			"auths":       map[string]any{"one.example": map[string]string{"username": "user", "password": "secret"}},
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			testDockerConfig(t, tc.config)
			_, err := dockerCredentials(context.Background(), testDockerRegistry(t, "one.example/app:latest"))
			if err == nil || strings.Contains(err.Error(), "secret") {
				t.Fatalf("unexpected error: %v", err)
			}
		})
	}
	t.Run("malformed config", func(t *testing.T) {
		for _, data := range []string{"{", "null", `{} {"auths":{}}`} {
			dir := testDockerConfig(t, nil)
			if err := os.WriteFile(filepath.Join(dir, "config.json"), []byte(data), 0600); err != nil {
				t.Fatal(err)
			}
			if _, err := dockerCredentials(context.Background(), testDockerRegistry(t, "one.example/app:latest")); err == nil {
				t.Fatalf("malformed config %q accepted", data)
			}
		}
	})
	t.Run("cancelled helper", func(t *testing.T) {
		testDockerConfig(t, map[string]any{"credsStore": "test"})
		testDockerHelper(t, "test", `exec sleep 30`)
		ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
		defer cancel()
		if _, err := dockerCredentials(ctx, testDockerRegistry(t, "one.example/app:latest")); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("got %v", err)
		}
	})
}

func TestDockerExplicitCredentialPrecedence(t *testing.T) {
	testDockerConfig(t, map[string]any{"credsStore": "does-not-exist-brewlet-test"})
	t.Setenv("BREWLET_REGISTRY_USERNAME", "explicit")
	t.Setenv("BREWLET_REGISTRY_PASSWORD", "secret")
	flags := &registryFlags{insecure: new(bool), scheme: new(string)}
	reg, err := flags.registry(context.Background(), "one.example/app:latest")
	if err != nil || reg.Username != "explicit" {
		t.Fatalf("explicit single-target credentials: %v", err)
	}
	t.Setenv("BREWLET_REGISTRY_ORIGIN", "https://one.example")
	options, err := loadRegistries("", false, false)
	if err != nil {
		t.Fatal(err)
	}
	reg, err = options.registry(context.Background(), "one.example/app:latest")
	if err != nil || reg.Username != "explicit" {
		t.Fatalf("explicit origin credentials: %v", err)
	}
	if _, err := options.registry(context.Background(), "two.example/app:latest"); err == nil {
		t.Fatal("unrelated registry did not use configured helper")
	}
	dir := t.TempDir()
	file := filepath.Join(dir, "auth.json")
	if err := os.WriteFile(file, []byte(`{"https://one.example":{"username":"file","password":"file-secret"}}`), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("BREWLET_REGISTRY_USERNAME", "")
	t.Setenv("BREWLET_REGISTRY_PASSWORD", "")
	options, err = loadRegistries(file, false, false)
	if err != nil {
		t.Fatal(err)
	}
	reg, err = options.registry(context.Background(), "one.example/app:latest")
	if err != nil || reg.Username != "file" || reg.Password != "file-secret" {
		t.Fatalf("explicit file credentials: %v", err)
	}
	t.Setenv("BREWLET_REGISTRY_USERNAME", "explicit")
	t.Setenv("BREWLET_REGISTRY_PASSWORD", "secret")
	if _, err := loadRegistries(file, false, false); err == nil || !strings.Contains(err.Error(), "duplicate") {
		t.Fatalf("expected duplicate origin error, got %v", err)
	}
}
