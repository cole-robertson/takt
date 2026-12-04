package worker

import (
	"errors"
	"strings"
	"testing"
	"time"

	"takt.now/takt/internal/model"
)

// A Windows machine offers linux only once its distro has been set up, and
// its last setup worked; a failure is a blocking note with its reason, and
// the worker tries again after a while, or at once when asked to check
// again. A first container job was lost to a broken distro while doctor
// said "Everything is in order." and capabilities offered linux.
func TestPlanLinuxVMSetup(t *testing.T) {
	now := time.Date(2026, 12, 4, 21, 0, 0, 0, time.UTC)

	never := planLinuxVMSetup(linuxVMSetup{}, false, false, now)
	if never.Ready || !never.Start || never.Note == nil || !never.Note.Blocking || never.Note.Fix != "" ||
		never.Note.What != "Linux VM" || !strings.HasPrefix(never.Note.Detail, "setting up WSL 2 distro takt-linux") {
		t.Errorf("never set up: %+v %+v", never, never.Note)
	}
	if running := planLinuxVMSetup(linuxVMSetup{}, true, true, now); running.Ready || running.Start || running.Note == nil {
		t.Errorf("running: %+v", running)
	}

	failed := linuxVMSetup{Done: true, Error: "installing takt 0.1.0 in the distro: no space", At: now.Add(-time.Minute), Version: model.BuildVersion}
	older := failed
	older.Version = "0.0.9"
	if p := planLinuxVMSetup(older, false, false, now); !p.Start {
		t.Errorf("failed with another build: %+v", p)
	}
	p := planLinuxVMSetup(failed, false, false, now)
	if p.Ready || p.Start || p.Note == nil || !p.Note.Blocking ||
		p.Note.Detail != model.SetupFailed+"installing takt 0.1.0 in the distro: no space; Takt tries again in 9 min, or when takt doctor runs" {
		t.Errorf("failed: %+v %+v", p, p.Note)
	}
	if p := planLinuxVMSetup(failed, false, true, now); !p.Start || !strings.HasSuffix(p.Note.Detail, "; Takt tries again now") {
		t.Errorf("failed, asked to check again: %+v", p)
	}
	if p := planLinuxVMSetup(failed, false, false, now.Add(linuxVMSetupRetry)); !p.Start {
		t.Errorf("failed long ago: %+v", p)
	}
	if p := planLinuxVMSetup(failed, true, false, now); p.Start || p.Ready || !strings.Contains(p.Note.Detail, "again, after: installing takt") {
		t.Errorf("trying again: %+v", p)
	}

	if ok := planLinuxVMSetup(linuxVMSetup{Done: true, At: now}, false, true, now); !ok.Ready || ok.Start || ok.Note != nil {
		t.Errorf("set up: %+v", ok)
	}
}

// What the worker remembers: a failure keeps that a setup once worked, and
// a setup that works clears the failure.
func TestRecordLinuxVMSetup(t *testing.T) {
	t.Setenv("TAKT_CACHE_DIR", t.TempDir())
	now := time.Now()
	if st := loadLinuxVMSetup(); st.Done || st.Error != "" {
		t.Fatalf("fresh: %+v", st)
	}
	recordLinuxVMSetup(nil, now)
	recordLinuxVMSetup(errors.New("Docker didn't start in the distro within 2 minutes: x\n"), now)
	if st := loadLinuxVMSetup(); !st.Done || st.Error != "Docker didn't start in the distro within 2 minutes: x" {
		t.Fatalf("failed: %+v", st)
	}
	recordLinuxVMSetup(nil, now)
	if st := loadLinuxVMSetup(); !st.Done || st.Error != "" {
		t.Fatalf("worked: %+v", st)
	}
}
