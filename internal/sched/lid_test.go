package sched

import (
	"strings"
	"testing"
	"time"

	"takt.now/takt/internal/model"
	"takt.now/takt/internal/power"
)

// A machine whose lid was closed takes no job, says so, and is never one
// Takt wakes for work, even with auto-sleep on and wake failures counted.
func TestALidClosedMachineRefusesJobsAndIsNeverWokenForWork(t *testing.T) {
	now := time.Now()
	m := model.Machine{Name: "laptop", Online: true, Cores: 8, MemTotalMB: 16000, MemAvailMB: 15000, Features: []string{"windows"},
		AutoSleep: true, Power: &power.Info{Wakeable: true, CanSuspend: true, MAC: "30:c5:99:a8:ed:44", Broadcast: "192.168.1.255"},
		AsleepSince: now.Add(-time.Minute), LidClosed: true, WakeFailures: model.MaxWakeTries}
	j := model.Job{ID: "j", Needs: model.Needs{Cores: 1, MemMB: 256, Features: []string{"windows"}}}
	r := Refuse(m, Usage{}, j, j.Needs, now)
	if !strings.HasPrefix(r.State, "asleep since ") || !strings.Contains(r.State, "(lid closed)") || !r.Busy {
		t.Fatalf("refusal %+v", r)
	}
	if MachineFitsStatic(m, j, j.Needs, now) {
		t.Fatal("a job fits a machine whose lid is closed")
	}
	if WakeableForWork(m) {
		t.Fatal("Takt would wake a machine whose lid is closed")
	}
	m.LidClosed, m.AsleepSince, m.WakeFailures = false, time.Time{}, 0
	if r := Refuse(m, Usage{}, j, j.Needs, now); strings.Contains(r.State, "lid") || strings.Contains(r.State, "asleep") {
		t.Fatalf("with its lid open: %+v", r)
	}
}
