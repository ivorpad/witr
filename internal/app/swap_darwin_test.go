package app

import "testing"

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
	if err != nil || len(rows) != 2 || rows[0] != (compressedProcess{14, "2G", "Electron Helper"}) || rows[1].PID != 9 {
		t.Fatalf("%v %v", rows, err)
	}
	if _, err := parseCompressed("PID MEM COMMAND"); err == nil {
		t.Error("accepted a different metric")
	}
}
