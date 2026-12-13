package app

import (
	"bytes"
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
	rows, err := parseCompressed("VM: summary\nPID    CMPRS COMMAND\n14 2G Electron Helper\n9 900M node\n77 0B idle\n")
	if err != nil || len(rows) != 2 || rows[0] != (compressedProcess{PID: 14, Compressed: "2G", Command: "Electron Helper"}) || rows[1].PID != 9 {
		t.Fatalf("%v %v", rows, err)
	}
	if _, err := parseCompressed("PID MEM COMMAND"); err == nil {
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
