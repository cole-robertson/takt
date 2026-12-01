package sched

import (
	"testing"

	"takt.now/takt/internal/model"
)

// Each VM job is tagged with the kind of VM it runs in on its machine;
// everything else runs on the machine itself.
func TestVMKind(t *testing.T) {
	linux := model.Machine{Name: "workstation", OS: "linux", Docker: &model.DockerEngine{}}
	mac := model.Machine{Name: "mac", OS: "darwin", Docker: &model.DockerEngine{}}
	native := model.Machine{Name: "zenbook-windows", OS: "windows"}
	win := model.Job{SnapshotRef: "abc", Needs: model.Needs{Features: []string{"windows"}}}
	macJob := model.Job{SnapshotRef: "abc", Needs: model.Needs{Features: []string{"darwin"}}}
	container := model.Job{SnapshotRef: "abc", Container: &model.Container{}}
	here := model.Job{Here: true}
	for _, c := range []struct {
		m    model.Machine
		j    model.Job
		want string
	}{
		{linux, win, VMWindows},
		{native, win, ""},
		{mac, macJob, VMMacOS},
		{mac, container, VMLinux},
		{linux, container, ""},
		{mac, here, ""},
		{linux, here, ""},
	} {
		if got := VMKind(c.m, c.j); got != c.want {
			t.Errorf("%s, %+v: %q, want %q", c.m.Name, c.j, got, c.want)
		}
	}
}
