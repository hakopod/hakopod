package cluster

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
)

// The gate runs with a stand-in for nc that answers from a list, one line per
// round: "dns" and "metrics" name the ports of the DNS service that answer, and
// "api" the Kubernetes API.
func TestActionsIsolationGate(t *testing.T) {
	for _, v := range []struct {
		name, rounds string
		wants        int // rounds until the pod may start
	}{
		{"isolated from the start", "dns\ndns", 2},
		{"rules come late", "dns metrics api\ndns metrics api\ndns metrics api\ndns\ndns", 5},
		{"a long DNS reload is not isolation", "dns metrics api\n" + strings.Repeat("dns api\n", 10) + "dns metrics api\ndns\ndns", 14},
		{"rules come during a DNS reload", "dns api\ndns\ndns", 3},
		{"one lost answer of the API is not isolation", "dns metrics api\ndns api\ndns\ndns api\ndns metrics api\ndns\ndns", 7},
		{"access to the API was granted", strings.Repeat("dns api\n", 30), 30},
		{"an unreachable DNS service is not isolation", "-\n-\n-\ndns metrics\ndns\ndns", 6},
		{"one lost answer is not isolation", "dns metrics\ndns\ndns metrics\ndns\ndns", 5},
	} {
		t.Run(v.name, func(t *testing.T) {
			dir := t.TempDir()
			for name, script := range map[string]string{
				// Each target counts its own calls, so both read the same round.
				"nc": `#!/bin/sh
case "$*" in "-z -w 1 10.43.0.10 53") who=dns;; "-z -w 1 10.43.0.10 9153") who=metrics;; "-z -w 1 10.43.0.1 443") who=api;; *) echo "$*" >> "$DIR/unexpected"; exit 1;; esac
echo x >> "$DIR/$who"
sed -n "$(wc -l < "$DIR/$who" | tr -d ' ')p" "$DIR/rounds" | grep -qw "$who"
`,
				"awk": "#!/bin/sh\necho 10.43.0.10\n", "timeout": "#!/bin/sh\nshift\nexec \"$@\"\n", "sleep": "#!/bin/sh\necho \"$1\" >> \"$DIR/pause\"\n",
			} {
				if err := os.WriteFile(filepath.Join(dir, name), []byte(script), 0o700); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.WriteFile(filepath.Join(dir, "rounds"), []byte(strings.TrimSpace(v.rounds)+"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			command := exec.CommandContext(ctx, "sh", "-ec", actionsIsolation+"echo started")
			command.Env = []string{"DIR=" + dir, "KUBERNETES_SERVICE_HOST=10.43.0.1", "PATH=" + dir + ":" + os.Getenv("PATH")}
			out, err := command.CombinedOutput()
			if err != nil || !strings.HasSuffix(string(out), "started\n") {
				t.Fatalf("%v %s", err, out)
			}
			if waited := strings.Contains(v.rounds, "metrics") || strings.Contains(v.rounds, "-"); strings.Count(string(out), "Waiting for cluster DNS and the network rules") != map[bool]int{true: 1}[waited] {
				t.Fatalf("%s", out)
			}
			// A pause lies between any two rounds, so one brief DNS reload cannot count twice.
			for who, wants := range map[string]int{"dns": v.wants, "metrics": v.wants, "api": v.wants, "pause": v.wants - 1} {
				if calls, _ := os.ReadFile(filepath.Join(dir, who)); strings.Count(string(calls), "\n") != wants {
					t.Fatalf("%s happened %d times, not %d", who, strings.Count(string(calls), "\n"), wants)
				}
			}
			if pauses, _ := os.ReadFile(filepath.Join(dir, "pause")); !strings.HasSuffix(string(pauses), "0.3\n") {
				t.Fatalf("the last two rounds were not apart: %q", pauses)
			}
			if odd, err := os.ReadFile(filepath.Join(dir, "unexpected")); err == nil {
				t.Fatalf("unexpected probe %s", odd)
			}
		})
	}
	if out, err := exec.Command("sh", "-ec", "awk() { :; }; "+actionsIsolation+"echo started").CombinedOutput(); err == nil {
		t.Fatalf("Docker started without a DNS service to check: %s", out)
	}
}

// Every runner pod waits for isolation before Docker, and so before its job.
func TestActionsPodsWaitForIsolation(t *testing.T) {
	target := runnerTarget(t)
	pods := map[string]*corev1.Pod{"github": actionsPod(target, "runner", "slot", target.Spec.Services["runner"])}
	var err error
	gitlab, service, registration, native := gitlabActionsDevelopmentFixture(t)
	if pods["gitlab"], err = gitlabActionsPod(gitlab, "runner", gitlabActionsFixtureSlot, service, registration, native); err != nil {
		t.Fatal(err)
	}
	bitbucket, service, manager, runtime := bitbucketActionsDevelopmentFixture(t)
	if pods["bitbucket"], err = BitbucketActionsPod(bitbucket, "runner", bitbucketActionsFixtureSlot, service, manager, runtime); err != nil {
		t.Fatal(err)
	}
	for name, pod := range pods {
		command := pod.Spec.InitContainers[1].Command
		if len(command) != 3 || !strings.HasPrefix(command[2], actionsIsolation) || !strings.Contains(command[2], "exec dockerd") {
			t.Fatal(name, command)
		}
	}
}
