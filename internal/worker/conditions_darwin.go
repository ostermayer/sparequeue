package worker

import (
	"context"
	"os"
	"os/exec"
	"strconv"
	"time"
)

func freeMemoryGiB() (int, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	content, err := exec.CommandContext(ctx, "/usr/bin/vm_stat").Output()
	if err != nil {
		return 0, err
	}
	return parseVMStat(string(content))
}

// Apple silicon shares unified memory, so main memory is the GPU budget.
func gpuMemoryBytes() int64 { return 0 }

// keepAwake stops the sleep of an idle Mac while the worker runs. It ends with this process.
func keepAwake(ctx context.Context) {
	command := exec.CommandContext(ctx, "/usr/bin/caffeinate", "-i", "-w", strconv.Itoa(os.Getpid()))
	if command.Start() == nil {
		go command.Wait()
	}
}
func supply(ctx context.Context, known bool) Supply {
	query, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	data, err := exec.CommandContext(query, "/usr/bin/pmset", "-g", "batt").Output()
	if err != nil {
		data = nil
	}
	if len(data) == 0 && !known {
		ctx, stop := context.WithTimeout(ctx, time.Second)
		defer stop()
		info, _ := exec.CommandContext(ctx, "/usr/sbin/ioreg", "-rc", "AppleSmartBattery").Output()
		known = len(info) > 0
	}
	return macSupply(string(data), known)
}
