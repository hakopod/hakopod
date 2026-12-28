package cluster

import (
	"bytes"
	"context"
	"crypto/rand"
	"io"
	"net"
	"os/exec"
	"slices"
	"testing"
	"time"
)

// gVisor cannot be trusted with a source address the client picks itself; see
// redisStreamScript. The command must leave that choice to the kernel.
func TestRedisStreamCommandLeavesTheSourceAddressToTheKernel(t *testing.T) {
	const host = "database.hdb-1.svc"
	if got := redisStreamCommand(host); !slices.Equal(got, []string{"bash", "-c", redisStreamScript, "redis-stream", host, "6379"}) {
		t.Fatal(got)
	}
	if bytes.Contains([]byte(redisStreamScript), []byte("nc ")) {
		t.Fatal("nc binds its source address")
	}
}

func TestRedisStreamScriptRelaysBinaryDataAndEndsWithEitherSide(t *testing.T) {
	if exec.Command("bash", "-c", "true & wait -n").Run() != nil {
		t.Skip("this bash has no wait -n")
	}
	payload := make([]byte, 3<<20)
	if _, err := rand.Read(payload); err != nil {
		t.Fatal(err)
	}
	for _, closer := range []string{"server", "client"} {
		t.Run(closer, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			listener, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			defer listener.Close()
			served := make(chan error, 1)
			go func() {
				conn, err := listener.Accept()
				if err != nil {
					served <- err
					return
				}
				defer conn.Close()
				got := make([]byte, len(payload))
				if _, err = io.ReadFull(conn, got); err == nil && !bytes.Equal(got, payload) {
					err = io.ErrUnexpectedEOF
				}
				if err == nil {
					_, err = conn.Write(payload)
				}
				if err == nil && closer == "client" {
					_, _ = conn.Read(got[:1])
				}
				served <- err
			}()
			_, port, _ := net.SplitHostPort(listener.Addr().String())
			command := exec.CommandContext(ctx, "bash", "-c", redisStreamScript, "redis-stream", "127.0.0.1", port)
			in, _ := command.StdinPipe()
			out, _ := command.StdoutPipe()
			if err = command.Start(); err != nil {
				t.Fatal(err)
			}
			if _, err = in.Write(payload); err != nil {
				t.Fatal(err)
			}
			got := make([]byte, len(payload))
			if _, err = io.ReadFull(out, got); err != nil || !bytes.Equal(got, payload) {
				t.Fatal("relayed data differs", err)
			}
			if closer == "client" {
				in.Close()
			}
			if extra, err := io.ReadAll(out); err != nil || len(extra) != 0 {
				t.Fatal("stream did not end", len(extra), err)
			}
			if err = command.Wait(); err != nil {
				t.Fatal(err)
			}
			if err = <-served; err != nil {
				t.Fatal(err)
			}
		})
	}
}
