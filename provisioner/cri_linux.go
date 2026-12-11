//go:build linux

package provisioner

import (
	"context"
	"fmt"
	"net"
	"path/filepath"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/backoff"
	"google.golang.org/grpc/credentials/insecure"
	runtimeapi "k8s.io/cri-api/pkg/apis/runtime/v1"
)

func hostCRIStatus(ctx context.Context, hostRoot string, verbose, waitForReady bool) (*runtimeapi.StatusResponse, error) {
	socket := filepath.Join(hostRoot, "run/containerd/containerd.sock")
	callCtx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	options := []grpc.DialOption{
		grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", socket)
		}),
	}
	if waitForReady {
		params := grpc.ConnectParams{Backoff: backoff.DefaultConfig}
		params.Backoff.BaseDelay = 100 * time.Millisecond
		params.Backoff.MaxDelay = 500 * time.Millisecond
		options = append(options, grpc.WithConnectParams(params))
	}
	conn, err := grpc.NewClient("passthrough:///containerd", options...)
	if err != nil {
		return nil, fmt.Errorf("host CRI at %s: %w", socket, err)
	}
	defer conn.Close()
	response, err := runtimeapi.NewRuntimeServiceClient(conn).Status(callCtx, &runtimeapi.StatusRequest{Verbose: verbose}, grpc.WaitForReady(waitForReady))
	if err != nil {
		if waitForReady {
			return nil, fmt.Errorf("host CRI status at %s after containerd restart: %w", socket, err)
		}
		return nil, fmt.Errorf("host CRI status at %s: %w", socket, err)
	}
	return response, nil
}
