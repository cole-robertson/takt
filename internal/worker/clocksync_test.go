package worker

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"testing"
	"time"
)

// fakeGuest is a Linux VM whose clock is off its host's by offset, and
// whose `date -s` may not take.
type fakeGuest struct {
	offset   time.Duration
	setFails bool
	stuck    bool // date -s exits 0 but the clock doesn't move (no CAP_SYS_TIME)
	busybox  bool // its date prints no nanoseconds
	scripts  []string
}

func (g *fakeGuest) run(_ context.Context, script string) (string, error) {
	g.scripts = append(g.scripts, script)
	switch {
	case script == guestClockScript:
		t := time.Now().Add(g.offset)
		if g.busybox {
			return fmt.Sprintf("%d.\n", t.Unix()), nil // as Alpine's prints it
		}
		return fmt.Sprintf("%d.%09d\n", t.Unix(), t.Nanosecond()), nil
	case strings.HasPrefix(script, "date -u -s @"):
		if g.setFails {
			return "date: can't set date: Operation not permitted\n", errors.New("exit 1")
		}
		if !g.stuck {
			n, _ := strconv.ParseInt(strings.Fields(strings.TrimPrefix(script, "date -u -s @"))[0], 10, 64)
			g.offset = time.Unix(n, 0).Sub(time.Now())
		}
		return "", nil
	}
	return "", fmt.Errorf("unexpected script %q", script)
}

// A guest behind its host after the host slept is set to the host's time
// before the job starts, and the log says by how much; one within the
// limit is left alone.
func TestSyncGuestClock(t *testing.T) {
	for _, busybox := range []bool{false, true} {
		g := &fakeGuest{offset: -(3*time.Minute + 12*time.Second), busybox: busybox}
		var out bytes.Buffer
		if err := syncGuestClock(context.Background(), g.run, time.Now, &out); err != nil {
			t.Fatal(err)
		}
		if out.String() != "takt: synced the Linux VM's clock (was 3m12s behind)\n" {
			t.Errorf("busybox=%v: log %q", busybox, out.String())
		}
		if absDuration(g.offset) > 2*time.Second {
			t.Errorf("busybox=%v: still %s off", busybox, g.offset)
		}
	}

	ahead := &fakeGuest{offset: 40 * time.Second}
	var out bytes.Buffer
	if err := syncGuestClock(context.Background(), ahead.run, time.Now, &out); err != nil || out.String() != "takt: synced the Linux VM's clock (was 40s ahead)\n" {
		t.Errorf("ahead: %v %q", err, out.String())
	}

	close := &fakeGuest{offset: 2 * time.Second}
	out.Reset()
	if err := syncGuestClock(context.Background(), close.run, time.Now, &out); err != nil || out.Len() != 0 || len(close.scripts) != 1 {
		t.Errorf("within the limit: %v %q %q", err, out.String(), close.scripts)
	}
}

// A job never starts in a VM whose clock stays off or can't be read.
func TestSyncGuestClockRefusesASkewedVM(t *testing.T) {
	for name, g := range map[string]*fakeGuest{
		"set fails": {offset: -10 * time.Minute, setFails: true},
		"stuck":     {offset: -10 * time.Minute, stuck: true},
	} {
		var out bytes.Buffer
		err := syncGuestClock(context.Background(), g.run, time.Now, &out)
		if err == nil || !strings.Contains(err.Error(), "10m0s behind") || out.Len() != 0 {
			t.Errorf("%s: %v %q", name, err, out.String())
		}
	}
	broken := func(context.Context, string) (string, error) { return "sh: date: not found\n", nil }
	if err := syncGuestClock(context.Background(), broken, time.Now, &bytes.Buffer{}); err == nil || !strings.HasPrefix(err.Error(), "reading the Linux VM's clock") {
		t.Errorf("unreadable: %v", err)
	}
}

func TestParseGuestTimeAndSetScript(t *testing.T) {
	for in, want := range map[string]time.Time{
		"1764600000.123456789\n": time.Unix(1764600000, 123456789),
		"1764600000.5":           time.Unix(1764600000, 500000000),
		"1764600000.%N\n":        time.Unix(1764600000, 5e8),
		"1796136821.\n":          time.Unix(1796136821, 5e8), // Alpine 3.24's BusyBox: %N prints nothing, read as mid-second
		"warning: something\n1764600000.000000001": time.Unix(1764600000, 1),
	} {
		if got, ok := parseGuestTime(in); !ok || !got.Equal(want) {
			t.Errorf("%q: %v %v", in, got, ok)
		}
	}
	for _, bad := range []string{"", "Mon Dec  1 11:00:00 UTC 2026", "-5.0"} {
		if _, ok := parseGuestTime(bad); ok {
			t.Errorf("%q read as a time", bad)
		}
	}
	if s := setClockScript(time.Unix(1764600000, 600000000)); s != "date -u -s @1764600001 >/dev/null\n" {
		t.Errorf("set %q", s)
	}
}

// A host whose own clock is far from the coordinator's says so.
func TestNoteHostSkew(t *testing.T) {
	now := time.Now()
	for _, tc := range []struct {
		sent time.Time
		want string
	}{
		{time.Time{}, ""},
		{now.Add(-3 * time.Second), ""},
		{now.Add(5 * time.Minute), "takt: this machine's clock is 5m0s behind the coordinator's"},
		{now.Add(-2 * time.Minute), "takt: this machine's clock is 2m0s ahead of the coordinator's"},
	} {
		var out bytes.Buffer
		noteHostSkew(tc.sent, now, &out)
		if tc.want == "" && out.Len() != 0 || !strings.HasPrefix(out.String(), tc.want) {
			t.Errorf("%v: %q", now.Sub(tc.sent), out.String())
		}
	}
}
