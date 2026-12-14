package networkgit

import (
	"context"
	"errors"
	"os/exec"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestStepContextDistinguishesOwnDeadlineFromCallerCancellation(t *testing.T) {
	t.Parallel()
	step, cancel := StepContext(t.Context(), time.Millisecond)
	defer cancel()
	<-step.Done()
	if !TimedOut(t.Context(), step) {
		t.Fatal("expired step not reported as timed out")
	}
	if errors.Is(ErrTimeout, context.DeadlineExceeded) {
		t.Fatal("ErrTimeout must not read as caller interruption")
	}

	parent, cancelParent := context.WithCancel(t.Context())
	step, cancel = StepContext(parent, time.Hour)
	defer cancel()
	cancelParent()
	<-step.Done()
	if TimedOut(parent, step) {
		t.Fatal("caller cancellation reported as a timeout")
	}

	step, cancel = StepContext(t.Context(), 0)
	defer cancel()
	deadline, ok := step.Deadline()
	if !ok || time.Until(deadline) < DefaultStepTimeout-time.Minute {
		t.Fatalf("default deadline = %v, %t", deadline, ok)
	}
}

func TestConfigureProcessBoundsPipeDrain(t *testing.T) {
	t.Parallel()
	command := exec.Command("git", "version")
	ConfigureProcess(command)
	if command.WaitDelay != ProcessWaitDelay {
		t.Fatalf("WaitDelay = %v", command.WaitDelay)
	}
	ConfigureProcess(nil)
}

func TestHardeningConfigNeverPromptsAndDetectsStalls(t *testing.T) {
	t.Parallel()
	config := HardeningConfig()
	var ssh string
	for index := 0; index+1 < len(config); index += 2 {
		if config[index] != "-c" {
			t.Fatalf("option %d is %q, want -c", index, config[index])
		}
		if value, ok := strings.CutPrefix(config[index+1], "core.sshCommand="); ok {
			ssh = value
		}
	}
	for _, option := range []string{"BatchMode=yes", "ConnectTimeout=", "ServerAliveInterval=", "ServerAliveCountMax="} {
		if !strings.Contains(ssh, option) {
			t.Fatalf("ssh command %q lacks %s", ssh, option)
		}
	}
	for _, want := range []string{"http.lowSpeedLimit=1024", "http.lowSpeedTime=60", "credential.helper=", "core.askPass=", "protocol.ext.allow=never"} {
		if !slices.Contains(config, want) {
			t.Fatalf("hardening config lacks %q: %v", want, config)
		}
	}
}
