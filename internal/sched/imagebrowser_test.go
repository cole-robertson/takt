package sched

import (
	"testing"
	"time"

	"takt.now/takt/internal/model"
)

// A container job's browser runs in its image, so a machine without one on
// its own PATH (a Mac with Chrome only in /Applications) still runs it. A
// job on the host still needs the host's.
func TestAContainerJobsBrowserComesFromItsImage(t *testing.T) {
	now := time.Now()
	mac := model.Machine{Name: "mac", OS: "darwin", Arch: "arm64", Online: true, Cores: 10, MemTotalMB: 16384, MemAvailMB: 14000,
		Features: []string{"darwin", "arm64", "linux-vm", "docker"},
		Docker:   &model.DockerEngine{Platform: "linux/arm64", CPUs: 8, MemMB: 12288, Compose: true}}
	needs := model.Needs{Cores: 4, MemMB: 6144, Features: []string{"browser"}}
	shard := model.Job{SnapshotRef: "abc", Container: &model.Container{}, Needs: needs}
	if r := Refuse(mac, Usage{}, shard, needs, now); r != (Refusal{}) {
		t.Fatalf("a container job asking for a browser was refused: %+v", r)
	}
	if !FeaturesFit(mac, shard, needs) || !RunsKind(mac, shard, needs) {
		t.Fatal("the fleet view says the Mac can't run the container job")
	}

	linux := model.Machine{Name: "box", OS: "linux", Arch: "amd64", Online: true, Cores: 8, MemTotalMB: 16384, MemAvailMB: 14000,
		Features: []string{"linux", "amd64"}}
	here := model.Job{Here: true, Needs: needs}
	if r := Refuse(linux, Usage{}, here, needs, now); r.State != "missing feature browser" {
		t.Fatalf("a host job without a host browser: %+v", r)
	}
	linux.Features = append(linux.Features, "browser")
	if r := Refuse(linux, Usage{}, here, needs, now); r != (Refusal{}) {
		t.Fatalf("a host job with a host browser: %+v", r)
	}
}
