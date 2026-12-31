package worker

import (
	"context"
	"os"
	"os/exec"
	"sync"
	"time"
)

func freeMemoryGiB() (int, error) {
	content, err := os.ReadFile("/proc/meminfo")
	if err != nil {
		return 0, err
	}
	free, err := parseMeminfo(string(content))
	if err != nil {
		return 0, err
	}
	membership, _ := os.ReadFile("/proc/self/cgroup")
	return availableGiB(free, string(membership), "/sys/fs/cgroup"), nil
}

func supply(_ context.Context, known bool) Supply {
	return linuxSupply("/sys/class/power_supply", known)
}

// The cards don't change while the program runs, and status asks often.
var gpuMemoryBytes = sync.OnceValue(func() int64 {
	best := readAMDVram("/sys/class/drm")
	if path, err := exec.LookPath("nvidia-smi"); err == nil {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		if out, err := exec.CommandContext(ctx, path, "--query-gpu=memory.total", "--format=csv,noheader,nounits").Output(); err == nil {
			if nv := parseNvidiaSmi(string(out)); nv > best {
				best = nv
			}
		}
	}
	return best
})

// stdin closes even if the worker dies. A desktop without logind needs no helper.
func keepAwake(ctx context.Context) {
	cmd := exec.CommandContext(ctx, "systemd-inhibit", "--what=idle:sleep", "--why=Local model is working", "cat")
	pipe, err := cmd.StdinPipe()
	if err != nil {
		return
	}
	// EOF lets the helper exit and release the inhibitor normally.
	cmd.Cancel = pipe.Close
	cmd.WaitDelay = 2 * time.Second
	if cmd.Start() != nil {
		pipe.Close()
		return
	}
	go func() { defer pipe.Close(); cmd.Wait() }()
}
