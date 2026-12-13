package app

import (
	"context"
	"encoding/binary"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/spf13/cobra"
	"golang.org/x/sys/unix"
)

type compressedProcess struct {
	PID        int
	Compressed string
	Command    string
}

type swapReport struct {
	UsedBytes, TotalBytes, AvailableBytes uint64
	ReclaimThresholdBytes                 *uint64
	Pressure                              string
	SampleMillis                          int64
	SwapInPages, SwapOutPages             uint64
	Processes                             []compressedProcess
}

func swapCounters(ctx context.Context) (uint64, uint64, error) {
	data, err := exec.CommandContext(ctx, "/usr/bin/vm_stat").Output()
	if err != nil {
		return 0, 0, fmt.Errorf("vm_stat: %w", err)
	}
	return parseCounters(string(data))
}

func parseCounters(data string) (uint64, uint64, error) {
	var in, out uint64
	var haveIn, haveOut bool
	for _, line := range strings.Split(data, "\n") {
		key, value, _ := strings.Cut(line, ":")
		if key != "Swapins" && key != "Swapouts" {
			continue
		}
		n, err := strconv.ParseUint(strings.TrimSuffix(strings.TrimSpace(value), "."), 10, 64)
		if err != nil {
			return 0, 0, err
		}
		if key == "Swapins" {
			in, haveIn = n, true
		} else {
			out, haveOut = n, true
		}
	}
	if !haveIn || !haveOut {
		return 0, 0, fmt.Errorf("missing vm_stat swap counters")
	}
	return in, out, nil
}

func parseCompressed(data string) ([]compressedProcess, error) {
	rows := []compressedProcess{}
	header := false
	for _, line := range strings.Split(data, "\n") {
		fields := strings.Fields(line)
		if !header {
			header = strings.Join(fields, " ") == "PID CMPRS COMMAND"
			continue
		}
		if len(fields) < 3 {
			continue
		}
		pid, err := strconv.Atoi(fields[0])
		if err != nil || pid < 0 || fields[1] == "0B" || fields[1] == "0" {
			continue
		}
		name := strings.Map(func(r rune) rune {
			if unicode.IsControl(r) {
				return '?'
			}
			return r
		}, strings.Join(fields[2:], " "))
		rows = append(rows, compressedProcess{pid, fields[1], name})
	}
	if !header {
		return nil, fmt.Errorf("missing top CMPRS table")
	}
	return rows, nil
}

func runSwap(cmd *cobra.Command) error {
	ctx, cancel := context.WithTimeout(cmd.Context(), 15*time.Second)
	defer cancel()
	in, out, err := swapCounters(ctx)
	if err != nil {
		return err
	}
	start := time.Now()
	args := []string{"-l", "1", "-o", "cmprs", "-stats", "pid,cmprs,command"}
	if !boolFlag(cmd, "verbose") {
		args = append(args, "-n", "10")
	}
	top := exec.CommandContext(ctx, "/usr/bin/top", args...)
	top.Env = append(os.Environ(), "LC_ALL=C")
	data, err := top.Output()
	if err != nil {
		return fmt.Errorf("top: %w", err)
	}
	endIn, endOut, err := swapCounters(ctx)
	if err != nil {
		return err
	}
	if endIn < in || endOut < out {
		return fmt.Errorf("swap counters reset during sample")
	}
	r := swapReport{SampleMillis: time.Since(start).Milliseconds(), SwapInPages: endIn - in, SwapOutPages: endOut - out, Pressure: "unknown"}
	r.Processes, err = parseCompressed(string(data))
	if err != nil {
		return err
	}
	// Darwin xsw_usage begins with three uint64 byte counts: total, available, used.
	usage, err := unix.SysctlRaw("vm.swapusage")
	if err != nil {
		return fmt.Errorf("vm.swapusage: %w", err)
	}
	if len(usage) < 24 {
		return fmt.Errorf("short vm.swapusage response")
	}
	r.TotalBytes = binary.NativeEndian.Uint64(usage)
	r.AvailableBytes = binary.NativeEndian.Uint64(usage[8:])
	if threshold, err := unix.SysctlUint64("vm.compressor.swapper.reclaim_threshold_bytes"); err == nil {
		r.ReclaimThresholdBytes = &threshold
	}
	r.UsedBytes = binary.NativeEndian.Uint64(usage[16:])
	if level, err := unix.SysctlUint32("kern.memorystatus_vm_pressure_level"); err == nil {
		switch level {
		case 1:
			r.Pressure = "normal"
		case 2:
			r.Pressure = "warning"
		case 4:
			r.Pressure = "critical"
		}
	}
	w := cmd.OutOrStdout()
	if boolFlag(cmd, "json") {
		return writeJSON(w, r)
	}
	const mib = 1 << 20
	fmt.Fprintf(w, "Swap used %.1f / %.1f MiB    Memory pressure %s\n", float64(r.UsedBytes)/mib, float64(r.TotalBytes)/mib, r.Pressure)
	if r.ReclaimThresholdBytes != nil {
		fmt.Fprintf(w, "Free swap %.1f MiB    Swap file reclaim threshold %.1f MiB\n", float64(r.AvailableBytes)/mib, float64(*r.ReclaimThresholdBytes)/mib)
	}
	fmt.Fprintf(w, "Over %d ms    %d pages swapped in    %d pages swapped out\n\n", r.SampleMillis, r.SwapInPages, r.SwapOutPages)
	fmt.Fprintln(w, "Compressed memory includes pages in RAM. Disk swap by PID is unknown.")
	fmt.Fprintf(w, "%7s  %8s  %s\n", "PID", "CMPRS", "COMMAND")
	for _, p := range r.Processes {
		fmt.Fprintf(w, "%7d  %8s  %s\n", p.PID, p.Compressed, p.Command)
	}
	return nil
}
