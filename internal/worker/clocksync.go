package worker

import (
	"context"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"
)

// A Linux VM's clock falls behind its host's after the host sleeps: WSL 2
// and Tart guests both resume where they stopped. A job in a VM whose
// clock is minutes off fails in odd places (apt refuses its repositories'
// signatures as "not live until ...", TLS certificates aren't valid yet,
// make rebuilds everything), so before each job the runner reads the VM's
// clock against the host's and sets it when it is off by more than
// ClockSkewLimit. A job never starts in a VM whose clock it couldn't set.
//
// The host's clock is the reference: Windows and macOS keep it with NTP,
// without an administrator. The coordinator's time, from the job's request,
// is checked too: a host whose own clock is off says so in the log, since
// a VM set from it would be off as well.

// ClockSkewLimit is how far a Linux VM's clock may be from its host's.
var ClockSkewLimit = 5 * time.Second

// hostCoordinatorSkewLimit is how far a host's clock may be from the
// coordinator's, as the job's request says, before the log says so: wide,
// since the request's time also carries its trip and its wait to start.
const hostCoordinatorSkewLimit = time.Minute

// guestRun runs a shell script as root in a Linux VM and returns what it
// printed.
type guestRun func(ctx context.Context, script string) (string, error)

// guestClockScript prints the guest's time as seconds since the epoch,
// with nanoseconds where its date has them (BusyBox's may not).
const guestClockScript = "date -u +%s.%N\n"

// parseGuestTime reads what guestClockScript printed.
func parseGuestTime(out string) (time.Time, bool) {
	s := strings.TrimSpace(out)
	if i := strings.LastIndex(s, "\n"); i >= 0 {
		s = strings.TrimSpace(s[i+1:])
	}
	sec, frac, _ := strings.Cut(s, ".")
	n, err := strconv.ParseInt(sec, 10, 64)
	if err != nil || n <= 0 {
		return time.Time{}, false
	}
	ns := int64(500 * time.Millisecond) // whole seconds only: the middle of the second
	if frac != "" && strings.Trim(frac, "0123456789") == "" {
		frac = (frac + "000000000")[:9]
		ns, _ = strconv.ParseInt(frac, 10, 64)
	}
	return time.Unix(n, ns), true
}

// setClockScript sets the guest's clock to t (whole seconds, which BusyBox
// and GNU date both take as @seconds).
func setClockScript(t time.Time) string {
	return fmt.Sprintf("date -u -s @%d >/dev/null\n", t.Add(500*time.Millisecond).Unix())
}

// guestSkew is how far the guest's clock is ahead of now (negative:
// behind), against the middle of the call that read it.
func guestSkew(ctx context.Context, run guestRun, now func() time.Time) (time.Duration, error) {
	before := now()
	out, err := run(ctx, guestClockScript)
	after := now()
	if err != nil {
		return 0, err
	}
	g, ok := parseGuestTime(out)
	if !ok {
		return 0, fmt.Errorf("date printed %q", strings.TrimSpace(lastLines(out, 1)))
	}
	return g.Sub(before.Add(after.Sub(before) / 2)), nil
}

// syncGuestClock makes the guest's clock its host's when it is off by more
// than ClockSkewLimit, and says so in out. An error means the guest's
// clock is still off (or couldn't be read): the job must not start.
func syncGuestClock(ctx context.Context, run guestRun, now func() time.Time, out io.Writer) error {
	skew, err := guestSkew(ctx, run, now)
	if err != nil {
		return fmt.Errorf("reading the Linux VM's clock: %w", err)
	}
	if absDuration(skew) <= ClockSkewLimit {
		return nil
	}
	if _, err := run(ctx, setClockScript(now())); err != nil {
		return fmt.Errorf("the Linux VM's clock is %s and setting it failed: %w", describeSkew(skew), err)
	}
	after, err := guestSkew(ctx, run, now)
	if err != nil {
		return fmt.Errorf("reading the Linux VM's clock after setting it: %w", err)
	}
	if absDuration(after) > ClockSkewLimit {
		return fmt.Errorf("the Linux VM's clock is still %s after setting it (it was %s)", describeSkew(after), describeSkew(skew))
	}
	fmt.Fprintf(out, "takt: synced the Linux VM's clock (was %s)\n", describeSkew(skew))
	return nil
}

// noteHostSkew says in out when this machine's own clock is far from the
// coordinator's, as the job's request stamped it (zero: an older
// coordinator, nothing to say).
func noteHostSkew(sentAt, now time.Time, out io.Writer) {
	if sentAt.IsZero() {
		return
	}
	if d := now.Sub(sentAt); absDuration(d) > hostCoordinatorSkewLimit {
		rel := describeSkew(d) + " of"
		if d < 0 {
			rel = describeSkew(d)
		}
		fmt.Fprintf(out, "takt: this machine's clock is %s the coordinator's; its Linux VM follows it, so check the machine's time settings\n", rel)
	}
}

// describeSkew words a guest's offset: "3m12s behind", "40s ahead".
func describeSkew(d time.Duration) string {
	word := "ahead"
	if d < 0 {
		word = "behind"
	}
	return absDuration(d).Round(time.Second).String() + " " + word
}

func absDuration(d time.Duration) time.Duration {
	if d < 0 {
		return -d
	}
	return d
}
