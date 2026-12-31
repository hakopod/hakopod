package cluster

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/hakopod/hakopod/internal/models"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/tools/remotecommand"
)

// ModelExec runs commands in a service's single running pod, as BackupExec does
// for databases. What the command prints as an error becomes part of the error.
func (c *Client) ModelExec(applicationID, service string) models.Exec {
	return func(ctx context.Context, command []string, stdin io.Reader, stdout io.Writer) error {
		pods, err := c.modelPods(ctx, applicationID, service)
		if err != nil {
			return fmt.Errorf("find the %s pod: %w", service, err)
		}
		pod, err := runningModelPod(pods, service)
		if err != nil {
			return err
		}
		client := c.restClient()
		if c.execConfig == nil || client == nil {
			return errors.New("the Kubernetes connection is unavailable")
		}
		target := client.Post().Resource("pods").Namespace(pod.Namespace).Name(pod.Name).SubResource("exec").VersionedParams(&corev1.PodExecOptions{
			Container: "app", Command: command, Stdin: stdin != nil, Stdout: stdout != nil, Stderr: true,
		}, scheme.ParameterCodec).URL()
		exec, err := remotecommand.NewSPDYExecutor(c.execConfig, http.MethodPost, target)
		if err != nil {
			return err
		}
		reason := &firstBytes{left: 1024}
		err = exec.StreamWithContext(ctx, remotecommand.StreamOptions{Stdin: stdin, Stdout: stdout, Stderr: reason})
		if text := strings.TrimSpace(reason.text.String()); err != nil && text != "" {
			return fmt.Errorf("%w: %s", err, text)
		}
		return err
	}
}

type firstBytes struct {
	text strings.Builder
	left int
}

func (b *firstBytes) Write(p []byte) (int, error) {
	keep := min(len(p), b.left)
	b.text.Write(p[:keep])
	b.left -= keep
	return len(p), nil
}
