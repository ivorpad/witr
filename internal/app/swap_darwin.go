package app

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/spf13/cobra"
	"golang.org/x/sys/unix"
)

type compressedProcess struct {
	PID                  int
	Compressed           string
	Command              string
	SwapInDeltaBytes     *int64 `json:",omitempty"`
	LifetimeSwapInBytes  *int64 `json:",omitempty"`
	CompressedDeltaBytes *int64 `json:",omitempty"`
}

type swapReport struct {
	SampledAt                             time.Time
	UsedDeltaBytes                        *int64 `json:",omitempty"`
	AllocatedDeltaBytes                   *int64 `json:",omitempty"`
	UsedBytes, TotalBytes, AvailableBytes uint64
	DiskResidentPages                     *uint64 `json:",omitempty"`
	DiskLogicalBytes                      *uint64 `json:",omitempty"`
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

func parseCompressed(data string, includeZero bool) ([]compressedProcess, error) {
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
		if err != nil || pid < 0 || (!includeZero && (fields[1] == "0B" || fields[1] == "0")) {
			continue
		}
		name := strings.Map(func(r rune) rune {
			if unicode.IsControl(r) {
				return '?'
			}
			return r
		}, strings.Join(fields[2:], " "))
		rows = append(rows, compressedProcess{PID: pid, Compressed: fields[1], Command: name})
	}
	if !header {
		return nil, fmt.Errorf("missing top CMPRS table")
	}
	return rows, nil
}

// top rounds CMPRS, so these deltas have the precision of the displayed units.
func compressedBytes(value string) (int64, bool) {
	if len(value) < 2 {
		return 0, false
	}
	unit := strings.IndexByte("BKMGT", value[len(value)-1])
	if unit < 0 {
		return 0, false
	}
	n, err := strconv.ParseUint(value[:len(value)-1], 10, 63-10*unit)
	return int64(n) << (10 * unit), err == nil
}

type processKey struct {
	pid     int
	start   unix.Timeval
	command string
}

type swapSample struct {
	report  swapReport
	in, out uint64
	sizes   map[processKey]int64
	swapIns map[processKey]int64
}

func (sample *swapSample) changes(prev *swapSample, starts map[int]unix.Timeval) {
	r := &sample.report
	if !prev.report.SampledAt.IsZero() {
		used := int64(r.UsedBytes) - int64(prev.report.UsedBytes)
		allocated := int64(r.TotalBytes) - int64(prev.report.TotalBytes)
		r.UsedDeltaBytes = &used
		r.AllocatedDeltaBytes = &allocated
	}
	sample.swapIns = make(map[processKey]int64, len(r.Processes))
	sample.sizes = make(map[processKey]int64, len(r.Processes))
	for i, p := range r.Processes {
		start, ok := starts[p.PID]
		if !ok || start.Sec == 0 {
			continue
		}
		key := processKey{p.PID, start, p.Command}
		if current := p.LifetimeSwapInBytes; current != nil {
			sample.swapIns[key] = *current
			if old, ok := prev.swapIns[key]; ok && *current >= old {
				delta := *current - old
				r.Processes[i].SwapInDeltaBytes = &delta
			}
		}
		size, ok := compressedBytes(p.Compressed)
		if !ok {
			continue
		}
		sample.sizes[key] = size
		if old, ok := prev.sizes[key]; ok {
			delta := size - old
			r.Processes[i].CompressedDeltaBytes = &delta
		}
	}
}

func runSwap(cmd *cobra.Command) error {
	watch := boolFlag(cmd, "watch")
	ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt)
	defer stop()
	var prev swapSample
	for {
		started := time.Now()
		sample, err := sampleSwap(ctx, &prev, watch, boolFlag(cmd, "verbose"))
		if ctx.Err() != nil {
			return nil
		}
		if err != nil {
			return err
		}
		if err := renderSwap(cmd, sample.report, watch); err != nil || !watch {
			return err
		}
		prev = sample
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(5*time.Second - time.Since(started)):
		}
	}
}

func sampleSwap(parent context.Context, prev *swapSample, watch, verbose bool) (swapSample, error) {
	ctx, cancel := context.WithTimeout(parent, 15*time.Second)
	defer cancel()
	var sample swapSample
	in, out, start := prev.in, prev.out, prev.report.SampledAt
	if start.IsZero() {
		var err error
		in, out, err = swapCounters(ctx)
		if err != nil {
			return sample, err
		}
		start = time.Now()
	}
	args := []string{"-l", "1", "-o", "cmprs", "-stats", "pid,cmprs,command"}
	if !watch && !verbose {
		args = append(args, "-n", "10")
	}
	top := exec.CommandContext(ctx, "/usr/bin/top", args...)
	top.Env = append(os.Environ(), "LC_ALL=C")
	data, err := top.Output()
	if err != nil {
		return sample, fmt.Errorf("top: %w", err)
	}
	endIn, endOut, err := swapCounters(ctx)
	if err != nil {
		return sample, err
	}
	if endIn < in || endOut < out {
		return sample, fmt.Errorf("swap counters reset during sample")
	}
	sample.in, sample.out = endIn, endOut
	now := time.Now()
	r := swapReport{SampledAt: now, SampleMillis: now.Sub(start).Milliseconds(), SwapInPages: endIn - in, SwapOutPages: endOut - out, Pressure: "unknown"}
	r.Processes, err = parseCompressed(string(data), watch && hasSwapLedger)
	if err != nil {
		return sample, err
	}
	// Darwin xsw_usage begins with three uint64 byte counts: total, available, used.
	usage, err := unix.SysctlRaw("vm.swapusage")
	if err != nil {
		return sample, fmt.Errorf("vm.swapusage: %w", err)
	}
	if len(usage) < 24 {
		return sample, fmt.Errorf("short vm.swapusage response")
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
	if raw, err := unix.SysctlRaw("vm.compressor.pages_swapped"); err == nil {
		r.DiskResidentPages, r.DiskLogicalBytes = diskPages(raw, uint64(os.Getpagesize()))
	}
	if hasSwapLedger {
		for i, p := range r.Processes {
			r.Processes[i].LifetimeSwapInBytes = swapInBytes(p.PID)
		}
	}
	sample.report = r
	if watch {
		procs, err := unix.SysctlKinfoProcSlice("kern.proc.all")
		if err != nil {
			return sample, fmt.Errorf("read process start times: %w", err)
		}
		starts := make(map[int]unix.Timeval, len(procs))
		for _, p := range procs {
			starts[int(p.Proc.P_pid)] = p.Proc.P_starttime
		}
		sample.changes(prev, starts)
		sample.report.Processes = watchRows(r.Processes, verbose)
	}
	return sample, nil
}

func diskPages(raw []byte, pageSize uint64) (*uint64, *uint64) {
	var pages uint64
	switch len(raw) {
	case 4:
		pages = uint64(binary.NativeEndian.Uint32(raw))
	case 8:
		pages = binary.NativeEndian.Uint64(raw)
	default:
		return nil, nil
	}
	if pageSize == 0 || pages > ^uint64(0)/pageSize {
		return nil, nil
	}
	logical := pages * pageSize
	return &pages, &logical
}

// Keep baselines outside the visible top ten, including tasks that have
// just brought their last compressed page back into memory.
func watchRows(rows []compressedProcess, verbose bool) []compressedProcess {
	activity := func(p compressedProcess) int64 {
		if p.SwapInDeltaBytes == nil {
			return 0
		}
		return *p.SwapInDeltaBytes
	}
	shown := rows[:0]
	for _, p := range rows {
		if p.Compressed != "0B" && p.Compressed != "0" || activity(p) > 0 {
			shown = append(shown, p)
		}
	}
	sort.SliceStable(shown, func(i, j int) bool { return activity(shown[i]) > activity(shown[j]) })
	if !verbose && len(shown) > 10 {
		return shown[:10]
	}
	return shown
}

func mibColumn(n *int64) string {
	if n == nil {
		return "            -"
	}
	return fmt.Sprintf("  %11.2f", float64(*n)/(1<<20))
}

func renderSwap(cmd *cobra.Command, r swapReport, watch bool) error {
	dest := cmd.OutOrStdout()
	if boolFlag(cmd, "json") {
		if watch {
			return json.NewEncoder(dest).Encode(r)
		}
		return writeJSON(dest, r)
	}
	w := new(bytes.Buffer)
	const mib = 1 << 20
	if watch {
		if isTerminal(dest) && os.Getenv("TERM") != "dumb" {
			w.WriteString("\x1b[H\x1b[2J")
		}
		fmt.Fprintf(w, "%s    ", r.SampledAt.Format("15:04:05"))
		if r.UsedDeltaBytes != nil {
			fmt.Fprintf(w, "Change in MiB    used %+.2f    allocated %+.2f", float64(*r.UsedDeltaBytes)/mib, float64(*r.AllocatedDeltaBytes)/mib)
		} else {
			w.WriteString("First sample")
		}
		fmt.Fprintln(w)
	}
	fmt.Fprintf(w, "Disk swap used %.1f / %.1f MiB    Memory pressure %s\n", float64(r.UsedBytes)/mib, float64(r.TotalBytes)/mib, r.Pressure)
	if r.DiskResidentPages != nil && r.DiskLogicalBytes != nil {
		fmt.Fprintf(w, "On disk %d pages    %.1f MiB before compression\n", *r.DiskResidentPages, float64(*r.DiskLogicalBytes)/mib)
	}
	if r.ReclaimThresholdBytes != nil {
		fmt.Fprintf(w, "Free swap %.1f MiB    Swap file reclaim threshold %.1f MiB\n", float64(r.AvailableBytes)/mib, float64(*r.ReclaimThresholdBytes)/mib)
	}
	fmt.Fprintf(w, "Over %d ms    %d pages swapped in    %d pages swapped out\n\n", r.SampleMillis, r.SwapInPages, r.SwapOutPages)
	fmt.Fprintln(w, "Compressed memory includes pages in RAM. Disk swap by PID is unknown.")
	heading := ""
	if watch {
		heading += "  CMPRS Δ MiB"
	}
	if hasSwapLedger {
		fmt.Fprintln(w, "IN is cumulative swap-in history. A dash means unavailable.")
		heading += "       IN MiB"
		if watch {
			heading += "     IN Δ MiB"
		}
	}
	fmt.Fprintf(w, "%7s  %8s%s  %s\n", "PID", "CMPRS", heading, "COMMAND")
	for _, p := range r.Processes {
		cols := ""
		if watch {
			cols += mibColumn(p.CompressedDeltaBytes)
		}
		if hasSwapLedger {
			cols += mibColumn(p.LifetimeSwapInBytes)
			if watch {
				cols += mibColumn(p.SwapInDeltaBytes)
			}
		}
		fmt.Fprintf(w, "%7d  %8s%s  %s\n", p.PID, p.Compressed, cols, p.Command)
	}
	_, err := w.WriteTo(dest)
	return err
}
