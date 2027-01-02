//go:build linux

package provisioner

import (
	"context"
	"fmt"
	"net"
	"path/filepath"
	"time"

	"github.com/microsoft/brewlet/pkg/node"
	"google.golang.org/grpc"
	"google.golang.org/grpc/backoff"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
	runtimeapi "k8s.io/cri-api/pkg/apis/runtime/v1"
)

func hostCRIStatus(ctx context.Context, hostRoot string, layout node.HostLayout, verbose, waitForReady bool) (*runtimeapi.StatusResponse, error) {
	socket := filepath.Join(hostRoot, layout.Socket())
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
	client := runtimeapi.NewRuntimeServiceClient(conn)
	request := &runtimeapi.StatusRequest{Verbose: verbose}
	var lastStatus error
	for {
		response, err := client.Status(callCtx, request, grpc.WaitForReady(waitForReady))
		if waitForReady && err == nil {
			err = checkRuntimeReady(response)
		}
		if err == nil {
			return response, nil
		}
		if !waitForReady {
			if layout.RestartsKubelet() && status.Code(err) == codes.Unavailable {
				err = fmt.Errorf("%w: %w", errHostRestarting, err)
			}
			return nil, fmt.Errorf("host CRI status at %s: %w", socket, err)
		}
		// WaitForReady covers the connection, but containerd can serve RPCs
		// before its CRI plugin has finished initializing.
		if status.Code(err) != codes.Unavailable {
			if lastStatus != nil &&
				(status.Code(err) == codes.Canceled || status.Code(err) == codes.DeadlineExceeded) {
				return nil, fmt.Errorf("host CRI status at %s after containerd restart: %w (last status: %v)", socket, err, lastStatus)
			}
			return nil, fmt.Errorf("host CRI status at %s after containerd restart: %w", socket, err)
		}
		lastStatus = err
		select {
		case <-callCtx.Done():
			return nil, fmt.Errorf("host CRI status at %s after containerd restart: %w (last status: %v)", socket, status.FromContextError(callCtx.Err()).Err(), lastStatus)
		case <-time.After(250 * time.Millisecond):
		}
	}
}

func checkRuntimeReady(response *runtimeapi.StatusResponse) error {
	for _, condition := range response.GetStatus().GetConditions() {
		if condition.GetType() == runtimeapi.RuntimeReady && !condition.GetStatus() {
			return status.Errorf(codes.Unavailable, "RuntimeReady=false: %s", condition.GetReason())
		}
	}
	return nil
}
