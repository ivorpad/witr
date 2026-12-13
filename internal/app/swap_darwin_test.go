package app

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/spf13/cobra"
	"golang.org/x/sys/unix"
)

func TestSwapCounters(t *testing.T) {
	in, out, err := parseCounters("Pageins: 99.\nSwapins:  0.\nSwapouts: 5000000000.\n")
	if err != nil || in != 0 || out != 5000000000 {
		t.Fatalf("got %d %d %v", in, out, err)
	}
	for _, bad := range []string{"Swapins: 3.", "Swapouts: 0.", "Swapins: 2.\nSwapouts: ???"} {
		if _, _, err := parseCounters(bad); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
}

func TestCompressedTable(t *testing.T) {
	rows, err := parseCompressed("VM: summary\nPID    CMPRS COMMAND\n14 2G Electron Helper\n9 900M node\n77 0B idle\n", false)
	if err != nil || len(rows) != 2 || rows[0] != (compressedProcess{PID: 14, Compressed: "2G", Command: "Electron Helper"}) || rows[1].PID != 9 {
		t.Fatalf("%v %v", rows, err)
	}
	if _, err := parseCompressed("PID MEM COMMAND", false); err == nil {
		t.Error("accepted a different metric")
	}
}

func TestSwapChanges(t *testing.T) {
	starts := map[int]unix.Timeval{42: {Sec: 2}}
	first := swapSample{report: swapReport{SampledAt: time.Now(), UsedBytes: 100, TotalBytes: 120, Processes: []compressedProcess{{PID: 42, Compressed: "1G"}}}}
	first.changes(&swapSample{}, starts)
	if first.report.UsedDeltaBytes != nil || first.report.Processes[0].CompressedDeltaBytes != nil {
		t.Fatal("unexpected baseline delta")
	}
	next := swapSample{report: swapReport{UsedBytes: 70, TotalBytes: 110, Processes: []compressedProcess{{PID: 42, Compressed: "999M"}}}}
	next.changes(&first, starts)
	if *next.report.UsedDeltaBytes != -30 || *next.report.AllocatedDeltaBytes != -10 || *next.report.Processes[0].CompressedDeltaBytes != -25<<20 {
		t.Fatal("wrong byte deltas")
	}
	starts[42] = unix.Timeval{Sec: 3}
	reused := swapSample{report: swapReport{Processes: []compressedProcess{{PID: 42, Compressed: "5K"}}}}
	reused.changes(&first, starts)
	if reused.report.Processes[0].CompressedDeltaBytes != nil {
		t.Fatal("compared reused PID")
	}
}

func TestWatchStream(t *testing.T) {
	var out bytes.Buffer
	cmd := &cobra.Command{}
	cmd.Flags().Bool("json", true, "")
	cmd.SetOut(&out)
	zero := int64(0)
	r := swapReport{Processes: []compressedProcess{{PID: 12, LifetimeSwapInBytes: &zero}, {PID: 14}}}
	for i := 0; i < 2; i++ {
		if err := renderSwap(cmd, r, true); err != nil {
			t.Fatal(err)
		}
	}
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != 2 {
		t.Fatal(out.String())
	}
	for _, line := range lines {
		var got swapReport
		if err := json.Unmarshal([]byte(line), &got); err != nil || len(got.Processes) != 2 || got.Processes[0].LifetimeSwapInBytes == nil || got.Processes[1].LifetimeSwapInBytes != nil {
			t.Fatal(line)
		}
	}
}

func TestDiskResidentPages(t *testing.T) {
	for _, raw := range [][]byte{binary.NativeEndian.AppendUint32(nil, 7), binary.NativeEndian.AppendUint64(nil, 7)} {
		pages, logical := diskPages(raw, 16384)
		if pages == nil || *pages != 7 || logical == nil || *logical != 114688 {
			t.Fatal("wrong logical page size")
		}
	}
	for _, raw := range [][]byte{nil, {1, 2, 3}, binary.NativeEndian.AppendUint64(nil, ^uint64(0))} {
		if n, b := diskPages(raw, 16384); n != nil || b != nil {
			t.Fatal("invalid reading exposed")
		}
	}
	if n, b := diskPages(make([]byte, 4), 4096); n == nil || *n != 0 || *b != 0 {
		t.Fatal("lost valid zero")
	}
}

func TestSwapInDelta(t *testing.T) {
	var prev swapSample
	step := func(start, value int64) *int64 {
		row := compressedProcess{PID: 7, Command: "test", Compressed: "0B"}
		if value >= 0 {
			row.LifetimeSwapInBytes = &value
		}
		next := swapSample{report: swapReport{Processes: []compressedProcess{row}}}
		next.changes(&prev, map[int]unix.Timeval{7: {Sec: start}})
		prev = next
		return next.report.Processes[0].SwapInDeltaBytes
	}
	if step(1, 100) != nil {
		t.Fatal("unexpected baseline")
	}
	if d := step(1, 124); d == nil || *d != 24 {
		t.Fatal("missed activity")
	}
	if d := step(1, 124); d == nil || *d != 0 {
		t.Fatal("lost zero")
	}
	if step(1, 2) != nil || step(2, 200) != nil || step(2, -1) != nil || step(2, 250) != nil {
		t.Fatal("compared reset, reused PID or unavailable reading")
	}
}

func TestWatchPrioritizesSwapIns(t *testing.T) {
	rows := make([]compressedProcess, 11)
	for i := range rows {
		rows[i] = compressedProcess{PID: i + 1, Compressed: "1M"}
	}
	active := int64(16384)
	rows = append(rows, compressedProcess{PID: 12, Compressed: "0B", SwapInDeltaBytes: &active}, compressedProcess{PID: 13, Compressed: "0B"})
	for _, verbose := range []bool{false, true} {
		got := watchRows(append([]compressedProcess{}, rows...), verbose)
		want := 10
		if verbose {
			want = 12
		}
		if len(got) != want || got[0].PID != 12 || got[1].PID != 1 {
			t.Fatal(got)
		}
	}
}
