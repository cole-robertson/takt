package coord

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"testing"
	"time"

	"takt.now/takt/internal/model"
)

// TestDashboardJobOutsideAProject: the installer's first job runs from the
// person's home folder, in no project. Its row in the event log read
// "takt: first job  newuser · newuser": the person, then the home folder's
// name where the project goes. It names only who asked; a job in a project
// still names both.
//
// With TAKT_DASHBOARD_SHOTS set it also saves screenshots.
func TestDashboardJobOutsideAProject(t *testing.T) {
	chromeBin := chromium(t)
	c, ts := oneMachineFleet(t)
	now := time.Now()
	_ = c.store.SaveJob(model.Job{
		ID: "20261204-150000-first", Kind: "takt: first job", Command: "echo hello", RequestedBy: "newuser",
		WorkDir: "/home/newuser", Here: true, Priority: model.PriorityCheck, State: model.StateDone, Machine: "build-box",
		Needs: model.Needs{Cores: 1, MemMB: 512}, CreatedAt: now.Add(-2 * time.Minute), StartedAt: now.Add(-2 * time.Minute), EndedAt: now.Add(-2 * time.Minute),
	})
	_ = c.store.SaveJob(model.Job{
		ID: "20261204-150100-tests", Project: "webapp", Kind: "webapp: tests", Command: "bin/rails test", RequestedBy: "Claude Code (w1:pBV)",
		WorkDir: "/home/newuser/Code/webapp", Priority: model.PriorityCheck, State: model.StateDone, Machine: "build-box",
		Needs: model.Needs{Cores: 2, MemMB: 2048}, CreatedAt: now.Add(-time.Minute), StartedAt: now.Add(-time.Minute), EndedAt: now.Add(-30 * time.Second),
	})

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	out, err := exec.CommandContext(ctx, chromeBin, "--headless=new", "--disable-gpu", "--window-size=1280,900",
		"--virtual-time-budget=3000", "--dump-dom", ts.URL+"/?nosse=1").Output()
	cancel()
	if err != nil {
		t.Fatalf("chromium: %v", err)
	}
	who := map[string]string{}
	re := regexp.MustCompile(`<span class="jrow-name">([^<]*)</span>\s*(?:<span class="jrow-who">([^<]*)</span>)?`)
	for _, m := range re.FindAllStringSubmatch(string(out), -1) {
		who[m[1]] = m[2]
	}
	if got, ok := who["takt: first job"]; !ok || got != "newuser" {
		t.Errorf("the first job's row says %q (shown %v), want only who asked", got, ok)
	}
	if got := who["webapp: tests"]; got != "Claude · webapp" {
		t.Errorf("a job in a project: %q", got)
	}

	if dir := os.Getenv("TAKT_DASHBOARD_SHOTS"); dir != "" {
		for _, shot := range []struct {
			name, theme string
			w, h        int
		}{{"desktop-light", "light", 1280, 900}, {"desktop-dark", "dark", 1280, 900}, {"phone-light", "light", 390, 1400}, {"phone-dark", "dark", 390, 1400}} {
			path := filepath.Join(dir, "first-job-"+shot.name+".png")
			ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
			err := exec.CommandContext(ctx, chromeBin, "--headless=new", "--disable-gpu", "--hide-scrollbars",
				fmt.Sprintf("--window-size=%d,%d", shot.w, shot.h), "--virtual-time-budget=1500",
				"--screenshot="+path, fmt.Sprintf("%s/?theme=%s&nosse=1", ts.URL, shot.theme)).Run()
			cancel()
			if err != nil {
				t.Fatalf("screenshot %s: %v", shot.name, err)
			}
		}
	}
}
