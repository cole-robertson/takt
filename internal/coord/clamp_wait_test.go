package coord

import (
	"strings"
	"testing"
	"time"

	"takt.now/takt/internal/model"
	"takt.now/takt/internal/sched"
)

func TestWaitReasonSaysWhenARequestIsClamped(t *testing.T) {
	now := time.Now()
	mini := model.MachineStatus{Machine: model.Machine{Name: "build-mac", OS: "darwin", Cores: 10, MemTotalMB: 16384, MemAvailMB: 6389, Online: true, Features: []string{"darwin", "macos-vm"}}}
	// Busy with another Takt job, so it waits, but status says it will run clamped.
	usage := map[string]sched.Usage{"build-mac": {Cores: 10, Jobs: 1}}
	j := model.Job{ID: "j", Kind: "k", Needs: model.Needs{Cores: 8, MemMB: 10240, Features: []string{"darwin"}}, CreatedAt: now.Add(-time.Hour)}
	got := explainWaitReason(j, []model.MachineStatus{mini}, usage, "", nil, false, now)
	if !strings.Contains(got, "10240MB asked is more than any eligible machine can give") || !strings.Contains(got, "0 of 10 cores free") {
		t.Fatalf("wait reason = %q", got)
	}
}
