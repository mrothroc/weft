package procidentity

import (
	"strings"
	"testing"
)

func TestLinuxProcMountinfoVisibility(t *testing.T) {
	line := func(mountOptions, superOptions string) string {
		return "29 23 0:26 / /proc " + mountOptions + " - proc proc " + superOptions + "\n"
	}
	plain := line("rw,nosuid,nodev,noexec,relatime", "rw")
	root := "23 1 0:1 / / rw,relatime - overlay overlay rw\n"
	otherProc := "30 23 0:27 / /other/proc rw - proc proc rw,hidepid=2\n"
	cases := []struct {
		name      string
		mountinfo string
		complete  bool
	}{
		{"absent hidepid", plain, true},
		{"numeric off", line("rw", "rw,hidepid=0"), true},
		{"named off", line("rw", "rw,hidepid=off"), true},
		{"mount option numeric off", line("rw,hidepid=0", "rw"), true},
		{"mount option named off", line("rw,hidepid=off", "rw"), true},
		{"other options", line("rw", "rw,gid=42,subset=pid,hidepid=0"), true},
		{"optional mount fields", "29 23 0:26 / /proc rw shared:2 master:1 - proc proc rw\n", true},
		{"select exact proc mount", root + otherProc + plain, true},
		{"hidepid one", line("rw", "rw,hidepid=1"), false},
		{"hidepid two", line("rw", "rw,hidepid=2"), false},
		{"hidepid invisible", line("rw", "rw,hidepid=invisible"), false},
		{"hidepid noaccess", line("rw", "rw,hidepid=noaccess"), false},
		{"hidepid ptraceable", line("rw", "rw,hidepid=ptraceable"), false},
		{"mount option restricted", line("rw,hidepid=2", "rw"), false},
		{"gid does not override restriction", line("rw", "rw,hidepid=2,gid=42"), false},
		{"unknown hidepid number", line("rw", "rw,hidepid=99"), false},
		{"unknown hidepid name", line("rw", "rw,hidepid=unknown"), false},
		{"empty hidepid", line("rw", "rw,hidepid="), false},
		{"bare hidepid", line("rw", "rw,hidepid"), false},
		{"unparsable hidepid", line("rw", "rw,hidepid=0=off"), false},
		{"duplicate hidepid", line("rw", "rw,hidepid=0,hidepid=0"), false},
		{"conflicting hidepid fields", line("rw,hidepid=0", "rw,hidepid=2"), false},
		{"duplicate proc mounts", plain + plain, false},
		{"missing proc mount", root + otherProc, false},
		{"wrong filesystem", "29 23 0:26 / /proc rw - tmpfs tmpfs rw\n", false},
		{"partial proc root", "29 23 0:26 /42 /proc rw - proc proc rw\n", false},
		{"escaped other mountpoint", "29 23 0:26 / /proc\\040other rw - proc proc rw\n", false},
		{"empty input", "", false},
		{"missing separator", "29 23 0:26 / /proc rw proc proc rw\n", false},
		{"missing super options", "29 23 0:26 / /proc rw - proc proc\n", false},
		{"invalid mount id", "invalid 23 0:26 / /proc rw - proc proc rw\n", false},
		{"invalid device", "29 23 invalid / /proc rw - proc proc rw\n", false},
		{"malformed unrelated line", "malformed\n" + plain, false},
		{"truncated proc line", "29 23 0:26 / /proc", false},
		{"unparsable mount option", line("rw", "rw,,hidepid=0"), false},
		{"extra trailing fields", strings.TrimSpace(plain) + " unexpected\n", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := procViewComplete([]byte(tc.mountinfo)); got != tc.complete {
				t.Fatalf("proc visibility complete=%v, want %v for %q", got, tc.complete, tc.mountinfo)
			}
		})
	}
}
