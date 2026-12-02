package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	digest "github.com/opencontainers/go-digest"
	v1 "github.com/opencontainers/image-spec/specs-go/v1"
)

func dockerTestRuntimeRegistry(t *testing.T, username, password string) (string, string) {
	t.Helper()
	config, err := json.Marshal(v1.Image{
		Platform: v1.Platform{OS: "linux", Architecture: "amd64"},
		Config:   v1.ImageConfig{User: "1000:1000", Env: []string{"PATH=/usr/bin"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	configDigest := digest.FromBytes(config)
	manifest, err := json.Marshal(v1.Manifest{
		MediaType: v1.MediaTypeImageManifest,
		Config:    v1.Descriptor{MediaType: v1.MediaTypeImageConfig, Digest: configDigest, Size: int64(len(config))},
		Layers:    []v1.Descriptor{{MediaType: v1.MediaTypeImageLayer, Digest: digest.FromString("layer"), Size: 1}},
	})
	if err != nil {
		t.Fatal(err)
	}
	manifestDigest := digest.FromBytes(manifest)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user, pass, ok := r.BasicAuth()
		if !ok || user != username || pass != password {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch r.URL.Path {
		case "/v2/golden/python/manifests/new", "/v2/golden/python/manifests/" + manifestDigest.String():
			w.Header().Set("Content-Type", v1.MediaTypeImageManifest)
			_, _ = w.Write(manifest)
		case "/v2/golden/python/blobs/" + configDigest.String():
			_, _ = w.Write(config)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return strings.TrimPrefix(srv.URL, "http://"), manifestDigest.String()
}

func TestK8sRuntimeAddUsesDockerHelper(t *testing.T) {
	host, _ := dockerTestRuntimeRegistry(t, "helper-user", "helper-password")
	testDockerConfig(t, map[string]any{"credHelpers": map[string]string{host: "runtime"}})
	testDockerHelper(t, "runtime", `printf '{"Username":"helper-user","Secret":"helper-password"}'`)
	k8sFakeClient(t)
	out, stderr, err := k8sRun("runtime", "add", "python-3.12", "--image", host+"/golden/python:new", "--dry-run")
	if err != nil || !strings.Contains(out, "kind: RuntimeImage") {
		t.Fatalf("runtime preflight: %v\n%s\n%s", err, out, stderr)
	}
}

func TestK8sRuntimeRotateScopesExplicitCredentials(t *testing.T) {
	target, _ := dockerTestRuntimeRegistry(t, "target-user", "target-password")
	old, oldDigest := dockerTestRuntimeRegistry(t, "old-user", "old-password")
	testDockerConfig(t, map[string]any{"credHelpers": map[string]string{old: "old"}})
	testDockerHelper(t, "old", `printf '{"Username":"old-user","Secret":"old-password"}'`)
	t.Setenv("BREWLET_REGISTRY_USERNAME", "target-user")
	t.Setenv("BREWLET_REGISTRY_PASSWORD", "target-password")
	k8sFakeClient(t, k8sApproved("python-3.12", old+"/golden/python@"+oldDigest))
	_, stderr, err := k8sRun("runtime", "rotate", "python-3.12", "--image", target+"/golden/python:new", "--dry-run")
	if err != nil || strings.Contains(stderr, "current source could not be inspected") {
		t.Fatalf("runtime rotation: %v\n%s", err, stderr)
	}
}

func TestK8sSkippedImageChecksDoNotReadDockerConfig(t *testing.T) {
	testDockerConfig(t, map[string]any{"credsStore": "does-not-exist-brewlet-test"})
	credentials := newK8sCLICredentials()
	ref := "example.com/golden/python@sha256:" + strings.Repeat("a", 64)
	rep, err := k8sResolveImage(t.Context(), ref, nil, false, true, credentials)
	if err != nil || !rep.Skipped {
		t.Fatalf("skipped preflight: %v", err)
	}
}
