package node

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	specs "github.com/opencontainers/runtime-spec/specs-go"
)

func testDirectory(t *testing.T) string {
	t.Helper()
	p, err := os.MkdirTemp(".", ".node-test-")
	if err != nil {
		t.Fatal(err)
	}
	abs, err := filepath.Abs(p)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(abs) })
	return abs
}
func reason(err error) string {
	var e *Error
	if errors.As(err, &e) {
		return e.Reason
	}
	return ""
}
func testProcess() specs.Process {
	return specs.Process{Args: []string{"tool", "two words", ""}, Cwd: "/app", Env: []string{"PATH=/untrusted", "X=cri"}, User: specs.User{UID: 1000, GID: 1000}, NoNewPrivileges: true}
}
func testMetadata() Metadata {
	return Metadata{ID: "python-3.12", InventoryUID: "epoch-one", Generation: 1, SourceDigest: "sha256:" + strings.Repeat("a", 64), ManifestDigest: "sha256:" + strings.Repeat("b", 64), Env: []string{"PATH=/usr/bin:/bin", "X=runtime", "BASE=yes"}, UID: 1000, GID: 1000, Home: "/home/app", Homes: map[uint32]string{1000: "/home/app"}}
}
func TestProcessPrecedenceAndExec(t *testing.T) {
	p := testProcess()
	originalArgs := append([]string(nil), p.Args...)
	if err := MergeProcess(&p, testMetadata()); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(p.Args, originalArgs) || p.Cwd != "/app" {
		t.Fatal("argv/cwd changed")
	}
	want := []string{"PATH=/usr/bin:/bin", "X=cri", "BASE=yes", "HOME=/home/app"}
	if !reflect.DeepEqual(p.Env, want) {
		t.Fatalf("environment %v", p.Env)
	}
	exec := testProcess()
	exec.Args = []string{"probe"}
	exec.Cwd = "/"
	exec.Env = []string{"PATH=/wrong"}
	if err := RewriteExec(&exec, InitialState{Process: p}); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(exec.Env, want) || exec.Args[0] != "probe" || exec.Cwd != "/" {
		t.Fatal("exec parity")
	}
}
func TestHomeAndRestrictions(t *testing.T) {
	p := testProcess()
	p.User.UID = 42
	if err := MergeProcess(&p, testMetadata()); err != nil {
		t.Fatal(err)
	}
	if p.Env[len(p.Env)-1] != "HOME=/tmp" {
		t.Fatal(p.Env)
	}
	p = testProcess()
	p.Env = append(p.Env, "HOME=/custom")
	if err := MergeProcess(&p, testMetadata()); err != nil {
		t.Fatal(err)
	}
	if p.Env[len(p.Env)-1] != "HOME=/custom" {
		t.Fatal(p.Env)
	}
	for _, mutate := range []func(*specs.Process){
		func(p *specs.Process) { p.User.UID = 0 }, func(p *specs.Process) { p.User.GID = 0 }, func(p *specs.Process) { p.User.AdditionalGids = []uint32{0} },
	} {
		p := testProcess()
		mutate(&p)
		if reason(MergeProcess(&p, testMetadata())) != "RootNotSupported" {
			t.Fatal("accepted root")
		}
	}
	for _, capability := range []*specs.LinuxCapabilities{
		{Effective: []string{"CAP_CHOWN"}}, {Bounding: []string{"CAP_CHOWN"}},
		{Permitted: []string{"CAP_CHOWN"}}, {Inheritable: []string{"CAP_CHOWN"}},
		{Ambient: []string{"CAP_CHOWN"}},
	} {
		p = testProcess()
		p.Capabilities = capability
		if reason(MergeProcess(&p, testMetadata())) != "PrivilegeEscalationNotSupported" {
			t.Fatal("accepted capability set", capability)
		}
	}
	p = testProcess()
	p.NoNewPrivileges = false
	if reason(MergeProcess(&p, testMetadata())) != "PrivilegeEscalationNotSupported" {
		t.Fatal("accepted escalation")
	}
}
func TestRuntimePATH(t *testing.T) {
	for _, p := range []string{"", ".", "relative", "/bin:", "/app", "/app/bin", "/bin:relative", "/bin/../app", "/bin::/usr/bin", "/bin/.", "/bin//tools", "/bin\x00bad", "/bin:."} {
		if _, err := runtimeEnvironment([]string{"PATH=" + p}); err == nil {
			t.Fatalf("accepted PATH %q", p)
		}
	}
	if _, err := runtimeEnvironment([]string{"PATH=/bin", "PATH=/usr/bin"}); err == nil {
		t.Fatal("duplicate PATH")
	}
}

const pinDigest = `"digest":"sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"`

func TestPin(t *testing.T) {
	if _, err := ParsePin("", "x"); reason(err) != "RuntimeGenerationPinMissing" {
		t.Fatal("missing pin accepted", err)
	}
	for _, raw := range []string{`{}`, `{"id":"other","inventoryUID":"x","generation":1,` + pinDigest + `}`, `{"id":"x","inventoryUID":"x","generation":0,` + pinDigest + `}`, `{"id":"x","inventoryUID":"x","generation":1}`, `{"id":"x","inventoryUID":"x","generation":1,"digest":"sha256:short"}`, `{"id":"x","inventoryUID":"x","generation":1,` + pinDigest + `,"unknown":true}`, `{"id":"x","inventoryUID":"x","generation":1,` + pinDigest + `} {}`} {
		if _, err := ParsePin(raw, "x"); reason(err) != "InvalidRuntimeGeneration" {
			t.Fatalf("accepted %s", raw)
		}
	}
	p, err := ParsePin(`{"id":"x","inventoryUID":"epoch-one","generation":2,`+pinDigest+`}`, "x")
	if err != nil || p.Generation != 2 {
		t.Fatal(p, err)
	}
}
func TestPinRejectsAmbiguousOrNonintegerGeneration(t *testing.T) {
	for _, raw := range []string{
		`{"id":"x","inventoryUID":"epoch","generation":99,"generation":1,` + pinDigest + `}`,
		`{"id":"foreign","id":"x","inventoryUID":"epoch","generation":1,` + pinDigest + `}`,
		`{"id":"x","inventoryUID":"old","inventoryUID":"epoch","generation":1,` + pinDigest + `}`,
		`{"id":"x","inventoryUID":"epoch","generation":99,"generat\u0069on":1,` + pinDigest + `}`,
		`{"id":"x","inventoryUID":"epoch","generation":-1,` + pinDigest + `}`,
		`{"id":"x","inventoryUID":"epoch","generation":1.0,` + pinDigest + `}`,
		`{"id":"x","inventoryUID":"epoch","generation":1e0,` + pinDigest + `}`,
		`{"id":"x","inventoryUID":"epoch","generation":"1",` + pinDigest + `}`,
		`{"id":"x","inventoryUID":"epoch","generation":true,` + pinDigest + `}`,
		`{"id":"x","inventoryUID":"epoch","generation":null,` + pinDigest + `}`,
		`{"id":"x","inventoryUID":"epoch","generation":9223372036854775808,` + pinDigest + `}`,
	} {
		if _, err := ParsePin(raw, "x"); reason(err) != "InvalidRuntimeGeneration" {
			t.Fatalf("accepted ambiguous or non-integer pin %s: %v", raw, err)
		}
	}
	for _, item := range []struct {
		raw        string
		generation int64
	}{
		{`{"id":"x","inventoryUID":"epoch","generation":9007199254740993,` + pinDigest + `}`, 9007199254740993},
		{`{"id":"x","inventoryUID":"epoch","generation":9223372036854775807,` + pinDigest + `}`, 9223372036854775807},
	} {
		pin, err := ParsePin(item.raw, "x")
		if err != nil {
			t.Fatal(err)
		}
		if pin.Generation != item.generation {
			t.Fatal("strict parser rounded an exact int64 generation", pin)
		}
	}
}

func TestProtectedNodeRecordsRejectDuplicateMembers(t *testing.T) {
	for _, raw := range []string{
		`{"id":"x","profileUID":"old","profileUID":"new"}`,
		`{"state":"ready","state":"failed"}`,
		`{"homes":{"1000":"/home/app","1000":"/app"}}`,
	} {
		var record map[string]any
		if err := strictJSON([]byte(raw), &record); err == nil {
			t.Fatal("accepted ambiguous protected node JSON", raw)
		}
	}
}

func TestRootIdentityAndSymlinks(t *testing.T) {
	root := testDirectory(t)
	for _, p := range []string{"usr/bin", "etc", "home/app", "app"} {
		if err := os.MkdirAll(filepath.Join(root, p), 0755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink("usr/bin", filepath.Join(root, "bin")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "etc/passwd"), []byte("app:x:1000:1000:app:/home/app:/bin/sh\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "etc/group"), []byte("app:x:1000:\n"), 0644); err != nil {
		t.Fatal(err)
	}
	m := testMetadata()
	m.Platform.OS = "linux"
	m.Platform.Architecture = "amd64"
	if err := ValidateRoot(root, &m); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "app/bad"), []byte("x"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := ValidateRoot(root, &m); err != nil {
		t.Fatal("runtime app content should be isolated by assembly, not rewritten during validation", err)
	}
	if err := os.Remove(filepath.Join(root, "app/bad")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/app", filepath.Join(root, "evil")); err != nil {
		t.Fatal(err)
	}
	m.Env = []string{"PATH=/evil"}
	if err := ValidateRoot(root, &m); err == nil {
		t.Fatal("accepted PATH symlink into app")
	}
}
func testStore(t *testing.T) *Store {
	s := NewStore(testDirectory(t))
	s.ownerUID = uint32(os.Getuid())
	s.testRootOnly = true
	if err := s.Initialize(); err != nil {
		t.Fatal(err)
	}
	return s
}
func testAuthorization() Authorization {
	m := testMetadata()
	return Authorization{ID: m.ID, InventoryUID: m.InventoryUID, Generation: 1, Digest: m.SourceDigest, ProfileUID: "profile-one", ProfileGeneration: 1, ExpiresAt: time.Now().Add(time.Minute), Install: "OnDemand", State: "available"}
}
func TestOnDemandAndAuthorization(t *testing.T) {
	s := testStore(t)
	a := testAuthorization()
	ctx := context.Background()
	if err := s.WriteAuthorization(ctx, a); err != nil {
		t.Fatal(err)
	}
	_, _, err := s.Resolve(ctx, a.ID, "k8s.io", "task-one", nil, time.Millisecond)
	if reason(err) != "RuntimeImageInstalling" {
		t.Fatal(err)
	}
	markers, err := s.Requests()
	if err != nil || len(markers) != 1 || markers[0] != (Request{ID: a.ID}) {
		t.Fatal(markers, err)
	}
	marker := filepath.Join(s.Root, ".requests", a.ID)
	first, err := os.Stat(marker)
	if err != nil || first.Size() != 0 || first.Mode().Perm() != 0600 {
		t.Fatalf("request is not an empty private regular marker: info=%v error=%v", first, err)
	}
	_, _, err = s.Resolve(ctx, a.ID, "k8s.io", "task-concurrent", nil, time.Millisecond)
	if reason(err) != "RuntimeImageInstalling" {
		t.Fatal(err)
	}
	again, err := os.Stat(marker)
	if err != nil || !os.SameFile(first, again) {
		t.Fatal("repeated first use replaced the idempotent marker", err)
	}
	if err := s.RemoveRequest(a.ID); err != nil {
		t.Fatal(err)
	}
	a.State = "failed"
	if err := s.WriteAuthorization(ctx, a); err != nil {
		t.Fatal(err)
	}
	_, _, err = s.Resolve(ctx, a.ID, "k8s.io", "task-two", nil, time.Millisecond)
	if reason(err) != "RuntimeImageInstallFailed" {
		t.Fatal(err)
	}
	if markers, err := s.Requests(); err != nil || len(markers) != 0 {
		t.Fatal("failed Create issued another install request", markers, err)
	}
	a.State = "available"
	a.Revoked = true
	if err := s.WriteAuthorization(ctx, a); err != nil {
		t.Fatal(err)
	}
	_, _, err = s.Resolve(ctx, a.ID, "k8s.io", "task-two", nil, time.Millisecond)
	if reason(err) != "RuntimeImageRevoked" {
		t.Fatal(err)
	}
	a.Revoked = false
	a.ExpiresAt = time.Now().Add(-time.Second)
	if err := s.WriteAuthorization(ctx, a); err != nil {
		t.Fatal(err)
	}
	_, _, err = s.Resolve(ctx, a.ID, "k8s.io", "task-two", nil, time.Millisecond)
	if reason(err) != "RuntimeImageAuthorizationExpired" {
		t.Fatal(err)
	}
}
func TestUntrustedInventoryAndMissingExecState(t *testing.T) {
	s := testStore(t)
	if reason(func() error { _, e := s.LoadInitial("unknown"); return e }()) != "ExecStateUnavailable" {
		t.Fatal("missing state did not fail closed")
	}
	if err := os.Chmod(s.Root, 0777); err != nil {
		t.Fatal(err)
	}
	if err := s.Check(); err == nil {
		t.Fatal("accepted writable inventory")
	}
}
func pinFor(a Authorization, generation int64) *Pin {
	digest, _ := a.Authorizes(generation)
	return &Pin{ID: a.ID, InventoryUID: a.InventoryUID, Generation: generation, Digest: digest}
}

func TestUninstalledPinReportsInstallingAndRequestsExactGeneration(t *testing.T) {
	s := testStore(t)
	a := testAuthorization()
	ctx := context.Background()
	if err := s.WriteAuthorization(ctx, a); err != nil {
		t.Fatal(err)
	}
	_, _, err := s.Resolve(ctx, a.ID, "k8s.io", "cold-pin", pinFor(a, a.Generation), 100*time.Millisecond)
	if reason(err) != "RuntimeImageInstalling" {
		t.Fatalf("cold pinned generation did not report installing: %v", err)
	}
	requests, err := s.Requests()
	if err != nil || len(requests) != 1 || requests[0] != (Request{ID: a.ID, Generation: a.Generation}) {
		t.Fatalf("cold pin did not request its exact generation: %v, %v", requests, err)
	}
	if _, err := os.Stat(filepath.Join(s.Root, ".tasks", "cold-pin", "lease.json")); !os.IsNotExist(err) {
		t.Fatalf("cold waiting Create published a task lease: %v", err)
	}
	if err := s.RemoveGenerationRequest(a.ID, a.Generation); err != nil {
		t.Fatal(err)
	}
	if requests, err := s.Requests(); err != nil || len(requests) != 0 {
		t.Fatal(requests, err)
	}
}

func TestEagerRollbackPastRevokedTargetRequestsPinnedGeneration(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	a := testAuthorization()
	older := AuthorizedGeneration{Generation: 1, Digest: a.Digest}
	a.Generation, a.Digest = 3, "sha256:"+strings.Repeat("c", 64)
	a.Generations = []AuthorizedGeneration{older, {Generation: 2, Digest: "sha256:" + strings.Repeat("b", 64)}}
	a.RevokedGenerations = []int64{3}
	a.Install = "Eager"
	if err := s.WriteAuthorization(ctx, a); err != nil {
		t.Fatal(err)
	}
	for _, gen := range []int64{2, 1} {
		_, _, err := s.Resolve(ctx, a.ID, "k8s.io", "rollback-"+strconv.FormatInt(gen, 10), pinFor(a, gen), 100*time.Millisecond)
		if reason(err) != "RuntimeImageInstalling" {
			t.Fatalf("rollback to generation %d past a revoked Eager target: %v", gen, err)
		}
	}
	requests, err := s.Requests()
	if err != nil || len(requests) != 2 {
		t.Fatalf("rollback pins were not requested: %v, %v", requests, err)
	}
	_, _, err = s.Resolve(ctx, a.ID, "k8s.io", "revoked", &Pin{ID: a.ID, InventoryUID: a.InventoryUID, Generation: 3, Digest: a.Digest}, time.Millisecond)
	if reason(err) != "RuntimeImageRevoked" {
		t.Fatalf("revoked target pin started: %v", err)
	}
}

func TestPinnedResolutionWaitsOrDeniesWithoutRequestingInstall(t *testing.T) {
	newer := "sha256:" + strings.Repeat("c", 64)
	for _, tc := range []struct {
		name    string
		install string
		pin     AuthorizedGeneration
		want    string
	}{
		{name: "newer than local authority", install: "OnDemand", pin: AuthorizedGeneration{Generation: 3, Digest: newer}, want: "RuntimeImageUpdating"},
		{name: "pruned from history", install: "OnDemand", pin: AuthorizedGeneration{Generation: 1, Digest: testAuthorization().Digest}, want: "RuntimeGenerationUnavailable"},
		{name: "missing Eager target", install: "Eager", pin: AuthorizedGeneration{Generation: 2, Digest: newer}, want: "RuntimeImageUpdating"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := testStore(t)
			a := testAuthorization()
			a.Install = tc.install
			a.Generation, a.Digest = 2, newer
			if err := s.WriteAuthorization(context.Background(), a); err != nil {
				t.Fatal(err)
			}
			pin := &Pin{ID: a.ID, InventoryUID: a.InventoryUID, Generation: tc.pin.Generation, Digest: tc.pin.Digest}
			if _, _, err := s.Resolve(context.Background(), a.ID, "k8s.io", "pinned", pin, 100*time.Millisecond); reason(err) != tc.want {
				t.Fatalf("pin to generation %d = %v, want %s", tc.pin.Generation, err, tc.want)
			}
			if requests, err := s.Requests(); err != nil || len(requests) != 0 {
				t.Fatal("pin requested an install the provisioner must not perform", requests, err)
			}
			if _, err := os.Stat(filepath.Join(s.Root, ".tasks", "pinned", "lease.json")); !os.IsNotExist(err) {
				t.Fatal("unresolved pin published a task lease", err)
			}
		})
	}
}

func TestRequestMarkersAreCanonicalPerGeneration(t *testing.T) {
	for _, name := range []string{"python-3.12@0", "python-3.12@01", "python-3.12@-1", "python-3.12@+1", "python-3.12@x", "python-3.12@", "python-3.12@1@2", "@1"} {
		t.Run(name, func(t *testing.T) {
			s := testStore(t)
			if err := os.WriteFile(filepath.Join(s.Root, ".requests", name), nil, 0600); err != nil {
				t.Fatal(err)
			}
			if requests, err := s.Requests(); err == nil {
				t.Fatal("accepted noncanonical install marker", requests)
			}
		})
	}
	s := testStore(t)
	for _, name := range []string{"python-3.12", "python-3.12@1", "python-3.12@12", "node-22@1"} {
		if err := os.WriteFile(filepath.Join(s.Root, ".requests", name), nil, 0600); err != nil {
			t.Fatal(err)
		}
	}
	requests, err := s.Requests()
	want := []Request{{ID: "node-22", Generation: 1}, {ID: "python-3.12"}, {ID: "python-3.12", Generation: 1}, {ID: "python-3.12", Generation: 12}}
	if err != nil || !reflect.DeepEqual(requests, want) {
		t.Fatalf("requests = %v, %v, want %v", requests, err, want)
	}
	if err := s.RemoveRequest("python-3.12"); err != nil {
		t.Fatal(err)
	}
	if requests, err := s.Requests(); err != nil || !reflect.DeepEqual(requests, want[:1]) {
		t.Fatal("removing an ID's requests did not remove exactly its target and pinned markers", requests, err)
	}
}

func TestRevokedPinIsRevokedEvenWhileInstallFailed(t *testing.T) {
	historical := AuthorizedGeneration{Generation: 1, Digest: testAuthorization().Digest}
	target := AuthorizedGeneration{Generation: 2, Digest: "sha256:" + strings.Repeat("c", 64)}
	for _, tc := range []struct {
		name        string
		generations []AuthorizedGeneration
		revoked     []int64
		pin         AuthorizedGeneration
		epoch       string
		want        string
	}{
		{name: "revoked Eager target without retained generation", revoked: []int64{2}, pin: target, want: "RuntimeImageRevoked"},
		{name: "revoked historical generation", generations: []AuthorizedGeneration{historical}, revoked: []int64{1}, pin: historical, want: "RuntimeImageRevoked"},
		{name: "foreign epoch", revoked: []int64{2}, pin: target, epoch: "old-epoch", want: "RuntimeImageEpochMismatch"},
		{name: "unrevoked failed target", generations: []AuthorizedGeneration{historical}, revoked: []int64{1}, pin: target, want: "RuntimeImageInstallFailed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := testStore(t)
			a := testAuthorization()
			a.Install = "Eager"
			a.Generation, a.Digest = target.Generation, target.Digest
			a.Generations, a.RevokedGenerations = tc.generations, tc.revoked
			a.State = "failed"
			if err := s.WriteAuthorization(context.Background(), a); err != nil {
				t.Fatal(err)
			}
			pin := &Pin{ID: a.ID, InventoryUID: a.InventoryUID, Generation: tc.pin.Generation, Digest: tc.pin.Digest}
			if tc.epoch != "" {
				pin.InventoryUID = tc.epoch
			}
			if _, _, err := s.Resolve(context.Background(), a.ID, "k8s.io", "pinned", pin, time.Millisecond); reason(err) != tc.want {
				t.Fatalf("pin to generation %d = %v, want %s", tc.pin.Generation, err, tc.want)
			}
			if requests, err := s.Requests(); err != nil || len(requests) != 0 {
				t.Fatal("failed or revoked pin requested an install", requests, err)
			}
		})
	}
}

func TestEpochMismatchBeforeInstall(t *testing.T) {
	s := testStore(t)
	a := testAuthorization()
	if err := s.WriteAuthorization(context.Background(), a); err != nil {
		t.Fatal(err)
	}
	pin := pinFor(a, 1)
	pin.InventoryUID = "old-epoch"
	_, _, err := s.Resolve(context.Background(), a.ID, "k8s.io", "task-one", pin, time.Millisecond)
	if reason(err) != "RuntimeImageEpochMismatch" {
		t.Fatal(err)
	}
	requests, err := s.Requests()
	if err != nil || len(requests) != 0 {
		t.Fatal(requests, err)
	}
}
func fixtureGeneration(t *testing.T, s *Store, gen int64) Metadata {
	t.Helper()
	m := testMetadata()
	m.Generation = gen
	m.Platform.OS = "linux"
	m.Platform.Architecture = "amd64"
	m.ValidatedAt = time.Now().Add(-time.Hour)
	base := filepath.Join(s.Root, m.ID, m.InventoryUID, strconv.FormatInt(gen, 10))
	if err := os.MkdirAll(filepath.Join(base, "rootfs"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := atomicJSON(filepath.Join(base, "metadata.json"), m); err != nil {
		t.Fatal(err)
	}
	if err := atomicFile(filepath.Join(base, "rootfs", ".brewlet-source"), []byte(m.SourceDigest+"\n")); err != nil {
		t.Fatal(err)
	}
	return m
}
func TestPinnedResolutionIsExactAndDurableExec(t *testing.T) {
	ctx := context.Background()
	s := testStore(t)
	a := testAuthorization()
	a.Generation = 2
	a.Generations = []AuthorizedGeneration{{Generation: 1, Digest: a.Digest}}
	if err := s.WriteAuthorization(ctx, a); err != nil {
		t.Fatal(err)
	}
	m := fixtureGeneration(t, s, 1)
	if err := os.Symlink(filepath.Join(m.InventoryUID, "1"), filepath.Join(s.Root, m.ID, "current")); err != nil {
		t.Fatal(err)
	}
	_, _, err := s.Resolve(ctx, m.ID, "k8s.io", "task-one", pinFor(a, 2), time.Millisecond)
	if reason(err) != "RuntimeImageInstalling" {
		t.Fatal("pinned generation was substituted by an older install", err)
	}
	markers, err := s.Requests()
	if err != nil || len(markers) != 1 || markers[0] != (Request{ID: m.ID, Generation: 2}) {
		t.Fatal("missing pinned generation must request exactly that generation", markers, err)
	}
	lease, _, err := s.Resolve(ctx, m.ID, "k8s.io", "task-one", pinFor(a, 1), time.Second)
	if err != nil || lease.Metadata.Generation != 1 {
		t.Fatal(lease, err)
	}
	p := testProcess()
	if err := MergeProcess(&p, m); err != nil {
		t.Fatal(err)
	}
	if err := s.SaveInitial(InitialState{Lease: lease, Process: p}); err != nil {
		t.Fatal(err)
	}
	restarted := NewStore(s.Root)
	restarted.ownerUID = s.ownerUID
	restarted.testRootOnly = true
	state, err := restarted.LoadInitial("task-one")
	if err != nil {
		t.Fatal(err)
	}
	if state.Lease.Metadata.Generation != 1 || !reflect.DeepEqual(state.Process.Env, p.Env) {
		t.Fatal("restart lost execution authority")
	}
	_ = fixtureGeneration(t, s, 2)
	if err := os.Symlink(filepath.Join(m.InventoryUID, "2"), filepath.Join(s.Root, m.ID, "next")); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(filepath.Join(s.Root, m.ID, "next"), filepath.Join(s.Root, m.ID, "current")); err != nil {
		t.Fatal(err)
	}
	state, err = restarted.LoadInitial("task-one")
	if err != nil || state.Lease.Metadata.Generation != 1 {
		t.Fatal("rotation changed running generation", err)
	}
	newLease, _, err := s.Resolve(ctx, m.ID, "k8s.io", "task-two", pinFor(a, 2), time.Second)
	if err != nil || newLease.Metadata.Generation != 2 {
		t.Fatal(newLease, err)
	}
	rollback, _, err := s.Resolve(ctx, m.ID, "k8s.io", "task-three", pinFor(a, 1), time.Second)
	if err != nil || rollback.Metadata.Generation != 1 {
		t.Fatal("rollback pin was substituted by current", rollback, err)
	}
	unknown := pinFor(a, 1)
	unknown.Digest = "sha256:" + strings.Repeat("f", 64)
	if _, _, err := s.Resolve(ctx, m.ID, "k8s.io", "task-four", unknown, time.Second); reason(err) != "InvalidRuntimeGeneration" {
		t.Fatal("pin contradicting the approved digest was accepted", err)
	}
}

type fixedEvidence struct {
	gone bool
	err  error
}

func (e fixedEvidence) Gone(context.Context, Lease) (bool, error)        { return e.gone, e.err }
func (e fixedEvidence) MountsGone(context.Context, string) (bool, error) { return e.gone, e.err }
func TestRecoveryAndCollectionFailClosed(t *testing.T) {
	ctx := context.Background()
	s := testStore(t)
	a := testAuthorization()
	if err := s.WriteAuthorization(ctx, a); err != nil {
		t.Fatal(err)
	}
	m := fixtureGeneration(t, s, 1)
	if err := os.Symlink(filepath.Join(m.InventoryUID, "1"), filepath.Join(s.Root, m.ID, "current")); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.Resolve(ctx, m.ID, "k8s.io", "task-one", nil, time.Second); err != nil {
		t.Fatal(err)
	}
	if err := s.Release(ctx, "task-one", fixedEvidence{gone: false}); err == nil {
		t.Fatal("released live lease")
	}
	if err := s.Recover(ctx, fixedEvidence{err: errors.New("uncertain mounts")}); err == nil {
		t.Fatal("accepted uncertain recovery")
	}
	if err := s.Recover(ctx, fixedEvidence{gone: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(s.Root, ".tasks/task-one")); !os.IsNotExist(err) {
		t.Fatal("dead lease retained", err)
	}
	if err := s.Collect(ctx, m.ID, time.Millisecond, nil, nil); err == nil {
		t.Fatal("collected without evidence")
	}
}

type replacedRecoveryLeaseEvidence struct {
	store       *Store
	replacement Lease
	checked     []string
}

func (e *replacedRecoveryLeaseEvidence) Gone(_ context.Context, lease Lease) (bool, error) {
	e.checked = append(e.checked, lease.Metadata.ID)
	if len(e.checked) == 1 {
		err := atomicJSON(filepath.Join(e.store.Root, ".tasks", lease.TaskID, "lease.json"), e.replacement)
		return true, err
	}
	return true, nil
}

func TestRuntimeRecoveryDoesNotReleaseReplacedLease(t *testing.T) {
	ctx := context.Background()
	s := testStore(t)
	a := testAuthorization()
	if err := s.WriteAuthorization(ctx, a); err != nil {
		t.Fatal(err)
	}
	m := fixtureGeneration(t, s, 1)
	if err := os.Symlink(filepath.Join(m.InventoryUID, "1"), filepath.Join(s.Root, m.ID, "current")); err != nil {
		t.Fatal(err)
	}
	lease, _, err := s.Resolve(ctx, m.ID, "k8s.io", "task-one", nil, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	replacement := lease
	replacement.Metadata.ID = "other"
	replacement.Metadata.InventoryUID = "other-epoch"
	if err := os.Mkdir(filepath.Join(s.Root, "other"), 0700); err != nil {
		t.Fatal(err)
	}
	evidence := &replacedRecoveryLeaseEvidence{store: s, replacement: replacement}
	if err := s.RecoverRuntime(ctx, m.ID, evidence); err == nil {
		t.Fatal("replaced lease did not stop scoped recovery")
	}
	leases, err := s.Leases()
	if err != nil || len(leases) != 1 || leases[0].Metadata.ID != "other" {
		t.Fatalf("replacement lease was not retained: %+v, %v", leases, err)
	}
	if !reflect.DeepEqual(evidence.checked, []string{m.ID}) {
		t.Fatalf("scoped recovery inspected a replacement runtime: %v", evidence.checked)
	}
}

func TestIDLockBoundsWait(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	a := testAuthorization()
	if err := s.WriteAuthorization(ctx, a); err != nil {
		t.Fatal(err)
	}
	lock, err := s.lock(ctx, a.ID)
	if err != nil {
		t.Fatal(err)
	}
	defer unlock(lock)
	start := time.Now()
	_, _, err = s.Resolve(ctx, a.ID, "k8s.io", "task-one", nil, 10*time.Millisecond)
	if reason(err) != "RuntimeImageInstalling" || time.Since(start) > time.Second {
		t.Fatal("lock wait not bounded", err)
	}
}

func TestColdResolveReturnsInstallingBeforeUpstreamRequestDeadline(t *testing.T) {
	s := testStore(t)
	if err := s.WriteAuthorization(context.Background(), testAuthorization()); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	_, _, err := s.Resolve(ctx, testAuthorization().ID, "k8s.io", "cold-request", nil, 0)
	if reason(err) != "RuntimeImageInstalling" || ctx.Err() != nil {
		t.Fatal("cold install consumed the upstream runtime request deadline", err, ctx.Err())
	}
}

func TestMissingAndUninstalledEagerRuntimeHaveExactReasonWithoutRequest(t *testing.T) {
	for _, offered := range []bool{false, true} {
		t.Run(strconv.FormatBool(offered), func(t *testing.T) {
			s := testStore(t)
			a := testAuthorization()
			if offered {
				a.Install = "Eager"
				if err := s.WriteAuthorization(context.Background(), a); err != nil {
					t.Fatal(err)
				}
			}
			if _, _, err := s.Resolve(context.Background(), a.ID, "k8s.io", "not-installed", nil,
				time.Millisecond); reason(err) != "RuntimeImageNotInstalled" {
				t.Fatal("missing/Eager runtime did not retain the specified failure reason", err)
			}
			if requests, err := s.Requests(); err != nil || len(requests) != 0 {
				t.Fatal("missing/Eager runtime issued an OnDemand request", requests, err)
			}
		})
	}
}

func TestIdleTTLRequiresNoLeasesAndCompleteEvidence(t *testing.T) {
	ctx := context.Background()
	s := testStore(t)
	a := testAuthorization()
	if err := s.WriteAuthorization(ctx, a); err != nil {
		t.Fatal(err)
	}
	m := fixtureGeneration(t, s, 1)
	if err := os.Symlink(filepath.Join(m.InventoryUID, "1"), filepath.Join(s.Root, m.ID, "current")); err != nil {
		t.Fatal(err)
	}
	fence := func(context.Context) error { return nil }
	if _, _, err := s.Resolve(ctx, m.ID, "k8s.io", "task-one", nil, time.Second); err != nil {
		t.Fatal(err)
	}
	if reclaimed, err := s.IdleUninstall(ctx, m.ID, time.Millisecond, fixedEvidence{gone: true}, fence); err != nil || reclaimed {
		t.Fatal("reclaimed leased runtime", err)
	}
	if err := s.Release(ctx, "task-one", fixedEvidence{gone: true}); err != nil {
		t.Fatal(err)
	}
	if err := atomicJSON(filepath.Join(s.Root, m.ID, "usage.json"), usage{IdleSince: time.Now().Add(-time.Hour)}); err != nil {
		t.Fatal(err)
	}
	if reclaimed, err := s.IdleUninstall(ctx, m.ID, time.Millisecond, fixedEvidence{err: errors.New("unknown mounts")}, fence); err == nil || reclaimed {
		t.Fatal("reclaimed without evidence", err)
	}
	if reclaimed, err := s.IdleUninstall(ctx, m.ID, time.Millisecond, fixedEvidence{gone: true}, func(context.Context) error { return errors.New("lost fence") }); err == nil || reclaimed {
		t.Fatal("reclaimed without authority", err)
	}
	reclaimed, err := s.IdleUninstall(ctx, m.ID, time.Millisecond, fixedEvidence{gone: true}, fence)
	if err != nil || !reclaimed {
		t.Fatal(reclaimed, err)
	}
	if _, err := os.Lstat(filepath.Join(s.Root, m.ID, "current")); !os.IsNotExist(err) {
		t.Fatal("idle current retained", err)
	}
	auth, err := s.auth(m.ID, time.Now())
	if err != nil || auth.State != "available" {
		t.Fatal(auth, err)
	}
}
