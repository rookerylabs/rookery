package hostinfo

import "testing"

func TestParseNetDev(t *testing.T) {
	sample := "Inter-|   Receive                                                |  Transmit\n face |bytes    packets errs drop fifo frame compressed multicast|bytes    packets errs drop fifo colls carrier compressed\n    eth0: 1000 0 0 0 0 0 0 0 2000 0 0 0 0 0 0 0\n      lo: 9999 0 0 0 0 0 0 0 8888 0 0 0 0 0 0 0\n    wlan0: 3000 0 0 0 0 0 0 0 4000 0 0 0 0 0 0 0\n"
	rx, tx, ok := parseNetDev(sample)
	if !ok || rx != 4000 || tx != 6000 {
		t.Fatalf("parseNetDev = %d, %d, %v; want 4000, 6000, true", rx, tx, ok)
	}
	// Loopback only should be !ok (zero interfaces).
	loOnly := "Inter-|   Receive |  Transmit\n face |bytes |bytes\n      lo: 100 0 0 0 0 0 0 0 200 0 0 0 0 0 0 0\n"
	if _, _, ok := parseNetDev(loOnly); ok {
		t.Errorf("parseNetDev lo-only: want !ok")
	}
	// Malformed non-numeric field.
	bad := "Inter-|   Receive |  Transmit\n face |bytes |bytes\n    eth0: abc 0 0 0 0 0 0 0 2000 0 0 0 0 0 0 0\n"
	if _, _, ok := parseNetDev(bad); ok {
		t.Errorf("parseNetDev malformed: want !ok")
	}
	// Non-numeric in later field.
	bad2 := "Inter-|   Receive |  Transmit\n face |bytes |bytes\n    eth0: 1000 0 0 0 0 0 0 0 2000 0 0 0 0 x 0 0\n"
	if _, _, ok := parseNetDev(bad2); ok {
		t.Errorf("parseNetDev malformed later field: want !ok")
	}
	// Missing colon.
	bad3 := "Inter-|   Receive |  Transmit\n face |bytes |bytes\n    eth0 1000 0 0 0 0 0 0 0 2000 0 0 0 0 0 0 0\n"
	if _, _, ok := parseNetDev(bad3); ok {
		t.Errorf("parseNetDev missing colon: want !ok")
	}
}

func TestFsBytes(t *testing.T) {
	total, avail := fsBytes(1000, 400, 4096)
	if total != 4096000 || avail != 1638400 {
		t.Fatalf("fsBytes = %d, %d; want 4096000, 1638400", total, avail)
	}
	total, avail = fsBytes(0, 0, 4096)
	if total != 0 || avail != 0 {
		t.Fatalf("fsBytes zero = %d, %d; want 0, 0", total, avail)
	}
}

func TestParseCPUStat(t *testing.T) {
	idle, total, ok := parseCPUStat("cpu  100 0 50 800 50 0 0 0 0 0")
	if !ok || idle != 850 || total != 1000 {
		t.Errorf("parseCPUStat = %d, %d, %v; want 850, 1000, true", idle, total, ok)
	}
	for _, bad := range []string{"", "cpu0 1 2 3 4 5", "cpu one two three four"} {
		if _, _, ok := parseCPUStat(bad); ok {
			t.Errorf("parseCPUStat(%q): want !ok", bad)
		}
	}
}
