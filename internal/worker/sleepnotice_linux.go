//go:build linux

package worker

import (
	"context"
	"fmt"
	"os"
	"os/exec"
)

// A Linux worker hears from logind that the machine is about to sleep (its
// PrepareForSleep signal, sent for a closed lid, a suspend from a menu or
// systemctl suspend) and holds a delay inhibitor, so logind waits the
// moment the report takes (at most InhibitDelayMaxSec, 5 seconds by
// default) before it suspends. Hearing the signal takes `busctl wait`
// (systemd 257 or later); without it, the coordinator notices the link
// drop instead.

// sleepNotices sends true each time the machine is about to sleep and
// false each time it woke; nil when this system can't say.
func sleepNotices(ctx context.Context) <-chan bool {
	if _, err := exec.LookPath("systemd-inhibit"); err != nil {
		return nil
	}
	if _, err := exec.LookPath("busctl"); err != nil {
		return nil
	}
	ch := make(chan bool)
	go func() {
		defer close(ch)
		for ctx.Err() == nil {
			// One signal per run: busctl prints it only as it exits.
			out, err := exec.CommandContext(ctx, "busctl", "wait", "org.freedesktop.login1", "/org/freedesktop/login1",
				"org.freedesktop.login1.Manager", "PrepareForSleep").Output()
			if err != nil {
				if ctx.Err() == nil {
					fmt.Fprintf(os.Stderr, "takt worker: can't hear when this machine goes to sleep (busctl wait: %v; it needs systemd 257 or later); the coordinator notices once its link drops\n", err)
				}
				return
			}
			asleep, ok := parsePrepareForSleep(string(out))
			if !ok {
				continue
			}
			select {
			case ch <- asleep:
			case <-ctx.Done():
				return
			}
		}
	}()
	return ch
}

// holdSleep takes a delay inhibitor and returns what releases it. It lasts
// as long as systemd-inhibit's command, cat, reads the pipe the worker
// holds: closing it, or the worker exiting, lets the machine sleep.
func holdSleep() func() {
	cmd := exec.Command("systemd-inhibit", "--what=sleep", "--mode=delay", "--who=Takt",
		"--why=Takt moves this machine's jobs to another machine first", "cat")
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return func() {}
	}
	if err := cmd.Start(); err != nil {
		fmt.Fprintf(os.Stderr, "takt worker: can't hold off sleep to tell the coordinator first: %v\n", err)
		return func() {}
	}
	return func() {
		_ = stdin.Close()
		_ = cmd.Wait()
	}
}
