package cluster

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/hakopod/hakopod/internal/models"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/util/httpstream"
	"k8s.io/apimachinery/pkg/util/httpstream/spdy"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/portforward"
	spdytransport "k8s.io/client-go/transport/spdy"
)

const modelDialTimeout = 15 * time.Second

// ModelDial connects to one port in a service's single running pod through the
// Kubernetes API. The pod need not be ready: an engine is not while it loads.
// The context limits connecting only; the connection lasts until it is closed.
//
// It opens the port-forward streams itself instead of using client-go's
// forwarder, whose loopback listener any local process could use to reach an
// engine, which has no authentication.
func (c *Client) ModelDial(applicationID, service string, port int) models.Dial {
	return func(ctx context.Context) (net.Conn, error) {
		if port < 1 || port > 65535 {
			return nil, errors.New("a port between 1 and 65535 is required")
		}
		ctx, cancel := context.WithTimeout(ctx, modelDialTimeout)
		defer cancel()
		pods, err := c.modelPods(ctx, applicationID, service)
		if err != nil {
			return nil, fmt.Errorf("find the %s pod: %w", service, err)
		}
		pod, err := runningModelPod(pods, service)
		if err != nil {
			return nil, err
		}
		conn, err := c.dialPod(ctx, pod, port)
		if err != nil {
			return nil, fmt.Errorf("connect to the %s pod through the Kubernetes API: %w", service, err)
		}
		return conn, nil
	}
}

func runningModelPod(pods []corev1.Pod, service string) (*corev1.Pod, error) {
	var found *corev1.Pod
	for i := range pods {
		pod := &pods[i]
		running := false
		for _, status := range pod.Status.ContainerStatuses {
			running = running || status.Name == "app" && status.State.Running != nil
		}
		if !running || pod.DeletionTimestamp != nil || pod.Status.Phase != corev1.PodRunning {
			continue
		}
		if found != nil {
			return nil, fmt.Errorf("the %s service has more than one running pod; wait for its deployment to finish", service)
		}
		found = pod
	}
	if found == nil {
		return nil, fmt.Errorf("the %s service has no running pod yet; check its deployment and logs", service)
	}
	// runsc keeps listeners in its own network stack, out of reach of the
	// kubelet's port forwarding.
	if class := found.Spec.RuntimeClassName; class != nil && *class == "runsc" {
		return nil, fmt.Errorf("the %s service runs in the gVisor sandbox, which Kubernetes port forwarding cannot reach; run it without a sandbox runtime", service)
	}
	return found, nil
}

func (c *Client) dialPod(ctx context.Context, pod *corev1.Pod, port int) (_ net.Conn, err error) {
	client := c.restClient()
	if c.execConfig == nil || client == nil {
		return nil, errors.New("the Kubernetes connection is unavailable")
	}
	tlsConfig, err := rest.TLSConfigFor(c.execConfig)
	if err != nil {
		return nil, err
	}
	if tlsConfig == nil {
		tlsConfig = &tls.Config{MinVersion: tls.VersionTLS12} // nil would skip verification below
	}
	// The upgrade code waits for responses without watching the context, so
	// closing the socket is what makes a silent API server respect it.
	var socket net.Conn
	settled := func() bool { return true }
	defer func() {
		if err != nil && socket != nil {
			settled()
			_ = socket.Close()
		}
	}()
	upgrade, err := spdy.NewRoundTripperWithConfig(spdy.RoundTripperConfig{PingPeriod: 5 * time.Second, UpgradeTransport: &http.Transport{TLSClientConfig: tlsConfig, DialContext: func(ctx context.Context, network, address string) (net.Conn, error) {
		conn, err := (&net.Dialer{}).DialContext(ctx, network, address)
		if err == nil {
			socket = conn
			settled = context.AfterFunc(ctx, func() { _ = conn.Close() })
		}
		return conn, err
	}}})
	if err != nil {
		return nil, err
	}
	transport, err := rest.HTTPWrappersForConfig(c.execConfig, upgrade)
	if err != nil {
		return nil, err
	}
	target := client.Post().Resource("pods").Namespace(pod.Namespace).Name(pod.Name).SubResource("portforward").URL()
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, target.String(), nil)
	if err != nil {
		return nil, err
	}
	forward, _, err := spdytransport.Negotiate(upgrade, &http.Client{Transport: transport}, request, portforward.PortForwardProtocolV1Name)
	if err != nil {
		return nil, contextError(ctx, err)
	}
	headers := http.Header{}
	headers.Set(corev1.PortHeader, strconv.Itoa(port))
	headers.Set(corev1.PortForwardRequestIDHeader, "0")
	headers.Set(corev1.StreamType, corev1.StreamTypeError)
	failure, err := forward.CreateStream(headers)
	if err == nil {
		_ = failure.Close() // nothing is written to it
		headers.Set(corev1.StreamType, corev1.StreamTypeData)
		var data httpstream.Stream
		if data, err = forward.CreateStream(headers); err == nil {
			if !settled() {
				err = context.Cause(ctx)
			} else {
				return newPodConn(forward, socket, data, failure), nil
			}
		}
	}
	_ = forward.Close()
	return nil, contextError(ctx, err)
}

// contextError reports why the caller gave up rather than the closed socket.
func contextError(ctx context.Context, err error) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return err
}

// podConn is the caller's end of a pipe, which gives the forwarded stream
// working deadlines. Closing it closes the forward and ends both copies.
type podConn struct {
	net.Conn
	close func()

	mu     sync.Mutex
	reason error
}

func newPodConn(forward httpstream.Connection, socket net.Conn, data, failure httpstream.Stream) *podConn {
	local, remote := net.Pipe()
	conn := &podConn{Conn: local}
	conn.close = sync.OnceFunc(func() {
		_ = local.Close()
		_ = remote.Close()
		_ = forward.Close()
		_ = socket.Close()
	})
	reported := make(chan struct{})
	go func() {
		defer close(reported)
		message, _ := io.ReadAll(io.LimitReader(failure, 1024))
		if text := strings.TrimSpace(string(message)); text != "" {
			conn.mu.Lock()
			conn.reason = errors.New("the pod did not accept the connection: " + text)
			conn.mu.Unlock()
		}
	}()
	go func() {
		_, _ = io.Copy(data, remote)
		_ = data.Close()
	}()
	go func() {
		_, _ = io.Copy(remote, data)
		// The kubelet reports a refused connection just before it ends the data.
		select {
		case <-reported:
		case <-time.After(time.Second):
		}
		_ = remote.Close()
		_ = forward.Close()
		_ = socket.Close()
	}()
	return conn
}

func (c *podConn) Read(p []byte) (int, error) {
	n, err := c.Conn.Read(p)
	if err == io.EOF {
		c.mu.Lock()
		defer c.mu.Unlock()
		if c.reason != nil {
			err = c.reason
		}
	}
	return n, err
}

func (c *podConn) Close() error { c.close(); return nil }
