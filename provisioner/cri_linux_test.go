//go:build linux

package provisioner

import (
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/microsoft/brewlet/pkg/node"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	runtimeapi "k8s.io/cri-api/pkg/apis/runtime/v1"
)

const validCRIConfig = `{"containerd":{"runtimes":{"brewlet":{"runtimeType":"io.containerd.brewlet.v2","PodAnnotations":["runtime-image.brewlet.sh/*","runtime-generation.brewlet.sh/*"]}}}}`

type fakeCRIRuntime struct {
	runtimeapi.UnimplementedRuntimeServiceServer
	mu              sync.Mutex
	requests        []bool
	info            map[string]string
	failAt          map[int]codes.Code
	notReadyThrough int
	block           bool
	blockAt         int
	blocked         chan struct{}
	stop            func()
}

func (f *fakeCRIRuntime) Status(ctx context.Context, request *runtimeapi.StatusRequest) (*runtimeapi.StatusResponse, error) {
	f.mu.Lock()
	f.requests = append(f.requests, request.Verbose)
	fail := f.failAt[len(f.requests)]
	ready := len(f.requests) > f.notReadyThrough
	block := f.block || len(f.requests) == f.blockAt
	blocked := f.blocked
	info := f.info
	f.mu.Unlock()
	if block {
		if blocked != nil {
			close(blocked)
		}
		<-ctx.Done()
		return nil, ctx.Err()
	}
	if fail != codes.OK {
		return nil, status.Error(fail, "injected CRI failure")
	}
	if !request.Verbose {
		info = nil
	}
	return &runtimeapi.StatusResponse{
		Info: info,
		Status: &runtimeapi.RuntimeStatus{Conditions: []*runtimeapi.RuntimeCondition{
			{Type: runtimeapi.NetworkReady, Status: false},
			{Type: runtimeapi.RuntimeReady, Status: ready},
		}},
	}, nil
}

func startFakeCRI(t *testing.T, root string) *fakeCRIRuntime {
	t.Helper()
	fake, server, err := newFakeCRIServer(root)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(server.Stop)
	return fake
}

func newFakeCRIServer(root string) (*fakeCRIRuntime, *grpc.Server, error) {
	dir := filepath.Join(root, "run/containerd")
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, nil, err
	}
	listener, err := net.Listen("unix", filepath.Join(dir, "containerd.sock"))
	if err != nil {
		return nil, nil, err
	}
	server := grpc.NewServer()
	fake := &fakeCRIRuntime{info: map[string]string{"config": validCRIConfig}, failAt: make(map[int]codes.Code), stop: server.Stop}
	runtimeapi.RegisterRuntimeServiceServer(server, fake)
	go func() { _ = server.Serve(listener) }()
	return fake, server, nil
}

func shortCRIRoot(t *testing.T) string {
	t.Helper()
	root, err := os.MkdirTemp("", "brewlet-cri-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(root) })
	return root
}

func TestHostCRIStatusUsesUnixSocketAndHonorsFailures(t *testing.T) {
	root := shortCRIRoot(t)
	fake := startFakeCRI(t, root)
	response, err := hostCRIStatus(context.Background(), root, node.StandardLayout, true, false)
	if err != nil || response.Info["config"] != validCRIConfig {
		t.Fatalf("verbose CRI status: %v, %v", response, err)
	}
	fake.mu.Lock()
	fake.failAt[2] = codes.Unavailable
	fake.mu.Unlock()
	if _, err := hostCRIStatus(context.Background(), root, node.StandardLayout, false, false); status.Code(err) != codes.Unavailable || !strings.Contains(err.Error(), "injected CRI failure") {
		t.Fatalf("CRI RPC failure not surfaced: %v", err)
	}
	fake.mu.Lock()
	fake.block = true
	fake.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	if _, err := hostCRIStatus(ctx, root, node.StandardLayout, true, false); status.Code(err) != codes.DeadlineExceeded {
		t.Fatalf("CRI deadline not honored: %v", err)
	}
	cancelled, cancelNow := context.WithCancel(context.Background())
	cancelNow()
	missing := shortCRIRoot(t)
	if _, err := hostCRIStatus(cancelled, missing, node.StandardLayout, false, true); status.Code(err) != codes.Canceled {
		t.Fatalf("CRI cancellation not honored: %v", err)
	}
	failFast, cancelFailFast := context.WithTimeout(context.Background(), time.Second)
	defer cancelFailFast()
	if _, err := hostCRIStatus(failFast, missing, node.StandardLayout, false, false); status.Code(err) != codes.Unavailable || !strings.Contains(err.Error(), "containerd.sock") {
		t.Fatalf("missing socket not reported: %v", err)
	}
}

func TestHostCRIStatusWaitsForPluginAfterRestart(t *testing.T) {
	root := shortCRIRoot(t)
	fake := startFakeCRI(t, root)
	fake.mu.Lock()
	fake.failAt[1] = codes.Unavailable
	fake.failAt[2] = codes.Unavailable
	fake.notReadyThrough = 3
	fake.mu.Unlock()

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	response, err := hostCRIStatus(ctx, root, node.StandardLayout, true, true)
	if err != nil || response.Info["config"] != validCRIConfig {
		t.Fatalf("verbose status after plugin startup: %v, %v", response, err)
	}
	fake.mu.Lock()
	defer fake.mu.Unlock()
	if len(fake.requests) != 4 {
		t.Fatalf("expected two unavailable replies, one unready and one ready, got %v", fake.requests)
	}
}

func TestHostCRIStatusBoundsPluginWait(t *testing.T) {
	root := shortCRIRoot(t)
	fake := startFakeCRI(t, root)
	fake.mu.Lock()
	fake.notReadyThrough = 100
	fake.mu.Unlock()

	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer cancel()
	_, err := hostCRIStatus(ctx, root, node.StandardLayout, false, true)
	if status.Code(err) != codes.DeadlineExceeded || !strings.Contains(err.Error(), "after containerd restart") {
		t.Fatalf("expected a bounded post-restart CRI error: %v", err)
	}
}

func TestHostCRIStatusPreservesLastStatusWhenRPCIsInterrupted(t *testing.T) {
	for _, initial := range []string{"unavailable", "unready"} {
		for _, terminal := range []string{"deadline", "canceled"} {
			t.Run(initial+"/"+terminal, func(t *testing.T) {
				root := shortCRIRoot(t)
				fake := startFakeCRI(t, root)
				blocked := make(chan struct{})
				fake.mu.Lock()
				fake.blockAt = 2
				fake.blocked = blocked
				wantStatus := "injected CRI failure"
				if initial == "unavailable" {
					fake.failAt[1] = codes.Unavailable
				} else {
					fake.notReadyThrough = 1
					wantStatus = "RuntimeReady=false"
				}
				fake.mu.Unlock()

				timeout := 2 * time.Second
				if terminal == "deadline" {
					timeout = time.Second
				}
				ctx, cancel := context.WithTimeout(context.Background(), timeout)
				defer cancel()
				done := make(chan error, 1)
				go func() {
					_, err := hostCRIStatus(ctx, root, node.StandardLayout, false, true)
					done <- err
				}()
				select {
				case <-blocked:
				case err := <-done:
					t.Fatalf("CRI returned before the second RPC blocked: %v", err)
				case <-ctx.Done():
					t.Fatal("second CRI RPC did not start")
				}
				wantCode := codes.DeadlineExceeded
				if terminal == "canceled" {
					wantCode = codes.Canceled
					cancel()
				}
				err := <-done
				if status.Code(err) != wantCode || !strings.Contains(err.Error(), "last status:") || !strings.Contains(err.Error(), wantStatus) {
					t.Fatalf("expected %v with last status %q, got %v", wantCode, wantStatus, err)
				}
			})
		}
	}
}

func TestHostCRIStatusPreservesLastStatusWhenRPCStopsBeforeContext(t *testing.T) {
	for _, code := range []codes.Code{codes.DeadlineExceeded, codes.Canceled} {
		t.Run(code.String(), func(t *testing.T) {
			root := shortCRIRoot(t)
			fake := startFakeCRI(t, root)
			fake.mu.Lock()
			fake.notReadyThrough = 1
			fake.failAt[2] = code
			fake.mu.Unlock()

			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			_, err := hostCRIStatus(ctx, root, node.StandardLayout, false, true)
			if ctx.Err() != nil || status.Code(err) != code || !strings.Contains(err.Error(), "last status:") || !strings.Contains(err.Error(), "RuntimeReady=false") {
				t.Fatalf("expected %v with last status while context is active, got %v (context: %v)", code, err, ctx.Err())
			}
		})
	}
}

func TestHostCRIStatusWaitsForLateSocketAcrossReconnects(t *testing.T) {
	root := shortCRIRoot(t)
	socket := filepath.Join(root, "run/containerd/containerd.sock")
	type startup struct {
		fake   *fakeCRIRuntime
		server *grpc.Server
		err    error
	}
	started := make(chan startup, 1)
	go func() {
		time.Sleep(1300 * time.Millisecond)
		fake, server, err := newFakeCRIServer(root)
		started <- startup{fake: fake, server: server, err: err}
	}()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	response, err := hostCRIStatus(ctx, root, node.StandardLayout, false, true)
	server := <-started
	if server.err != nil {
		t.Fatal(server.err)
	}
	t.Cleanup(server.server.Stop)
	if err != nil || response == nil {
		t.Fatalf("CRI did not connect after delayed socket startup: %v", err)
	}
	if _, err := os.Stat(socket); err != nil {
		t.Fatalf("delayed test socket was not created: %v", err)
	}
}

func activationWithCRI(t *testing.T) (HostActivation, []byte, *fakeCRIRuntime) {
	t.Helper()
	a, original, _ := activationFixture(t)
	a.runCRI = nil
	a.validateBaseline = nil
	a.runHost = func(_ context.Context, args ...string) error {
		if args[0] == "crictl" {
			return errors.New("crictl unavailable on host PATH")
		}
		return nil
	}
	bin := filepath.Join("testdata", "cri-bin")
	if _, err := os.Stat(filepath.Join(bin, "nsenter")); err != nil {
		bin = filepath.Join("/src/provisioner", bin)
	}
	bin, err := filepath.Abs(bin)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	t.Setenv("BREWLET_TEST_CONFIG", a.config())
	return a, original, startFakeCRI(t, a.HostRoot)
}

func TestActivationAndRestorationWithoutHostCrictl(t *testing.T) {
	a, original, fake := activationWithCRI(t)
	ctx := context.Background()
	fence := func(context.Context) error { return nil }
	if err := a.Ensure(ctx, "validated", fence); err != nil {
		t.Fatal(err)
	}
	if err := a.Restore(ctx, fence); err != nil {
		t.Fatal(err)
	}
	config, err := os.ReadFile(a.config())
	if err != nil || string(config) != string(original) {
		t.Fatalf("original config not restored: %v", err)
	}
	fake.mu.Lock()
	defer fake.mu.Unlock()
	if len(fake.requests) != 3 || fake.requests[0] || !fake.requests[1] || !fake.requests[2] {
		t.Fatalf("unexpected preflight, baseline, and restoration requests: %v", fake.requests)
	}
}

func TestActivationAndRestorationWaitForDelayedCRI(t *testing.T) {
	a, original, fake := activationWithCRI(t)
	restarted := make(chan struct{}, 4)
	a.runHost = func(_ context.Context, args ...string) error {
		if strings.Join(args, " ") == "systemctl restart containerd" {
			fake.stop()
			select {
			case restarted <- struct{}{}:
			default:
				return errors.New("unexpected repeated restart")
			}
		}
		return nil
	}
	fence := func(context.Context) error { return nil }
	run := func(operation func(context.Context) error) {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		done := make(chan error, 1)
		go func() { done <- operation(ctx) }()
		select {
		case <-restarted:
		case err := <-done:
			t.Fatalf("operation returned before restarting containerd: %v", err)
		case <-ctx.Done():
			t.Fatal("operation did not restart containerd")
		}
		select {
		case err := <-done:
			t.Fatalf("operation returned before CRI was listening: %v", err)
		case <-time.After(150 * time.Millisecond):
		}
		next := startFakeCRI(t, a.HostRoot)
		if err := <-done; err != nil {
			t.Fatal(err)
		}
		if len(restarted) != 0 {
			t.Fatal("delayed CRI caused an extra restart")
		}
		fake = next
	}
	run(func(ctx context.Context) error { return a.Ensure(ctx, "validated", fence) })
	run(func(ctx context.Context) error { return a.Restore(ctx, fence) })
	config, err := os.ReadFile(a.config())
	if err != nil || string(config) != string(original) {
		t.Fatalf("original config not restored: %v", err)
	}
}

func TestActivationCRIFailuresPreserveTransaction(t *testing.T) {
	t.Run("preflight", func(t *testing.T) {
		a, original, fake := activationWithCRI(t)
		fake.mu.Lock()
		fake.failAt[1] = codes.Unavailable
		fake.mu.Unlock()
		err := a.Ensure(context.Background(), "validated", func(context.Context) error { return nil })
		if err == nil || !strings.Contains(err.Error(), "injected CRI failure") {
			t.Fatalf("preflight failure ignored: %v", err)
		}
		config, readErr := os.ReadFile(a.config())
		if readErr != nil || string(config) != string(original) {
			t.Fatalf("preflight changed host config: %v", readErr)
		}
		if _, err := os.Lstat(a.journal()); !os.IsNotExist(err) {
			t.Fatalf("preflight created journal: %v", err)
		}
	})
	t.Run("invalid live config rolls back", func(t *testing.T) {
		a, original, fake := activationWithCRI(t)
		fake.mu.Lock()
		fake.info = map[string]string{"config": `{}`}
		fake.mu.Unlock()
		err := a.Ensure(context.Background(), "validated", func(context.Context) error { return nil })
		if err == nil || !strings.Contains(err.Error(), "rolled back") {
			t.Fatalf("invalid live config accepted: %v", err)
		}
		config, readErr := os.ReadFile(a.config())
		if readErr != nil || string(config) != string(original) {
			t.Fatalf("rollback failed to restore config: %v", readErr)
		}
	})
	t.Run("restore retries failed CRI check", func(t *testing.T) {
		a, original, fake := activationWithCRI(t)
		ctx := context.Background()
		fence := func(context.Context) error { return nil }
		if err := a.Ensure(ctx, "validated", fence); err != nil {
			t.Fatal(err)
		}
		fake.mu.Lock()
		fake.failAt[3] = codes.PermissionDenied
		fake.mu.Unlock()
		if err := a.Restore(ctx, fence); err == nil || !strings.Contains(err.Error(), "injected CRI failure") {
			t.Fatalf("restore ignored failed CRI check: %v", err)
		}
		if _, err := os.Stat(a.journal()); err != nil {
			t.Fatalf("restore discarded retry journal: %v", err)
		}
		if err := a.Restore(ctx, fence); err != nil {
			t.Fatalf("restore retry: %v", err)
		}
		config, err := os.ReadFile(a.config())
		if err != nil || string(config) != string(original) {
			t.Fatalf("retry failed to restore config: %v", err)
		}
	})
	t.Run("restore retains journal when CRI never listens", func(t *testing.T) {
		a, _, fake := activationWithCRI(t)
		fence := func(context.Context) error { return nil }
		if err := a.Ensure(context.Background(), "validated", fence); err != nil {
			t.Fatal(err)
		}
		fake.stop()
		ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
		defer cancel()
		err := a.Restore(ctx, fence)
		if status.Code(err) != codes.DeadlineExceeded || !strings.Contains(err.Error(), "after containerd restart") {
			t.Fatalf("expected a bounded post-restart CRI error: %v", err)
		}
		record, err := a.load()
		if err != nil || record.Phase != "Committed" {
			t.Fatalf("restore did not retain the retryable journal: %v, %v", record, err)
		}
	})
}
