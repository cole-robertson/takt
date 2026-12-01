package sched

import (
	"testing"
	"time"

	"takt.now/takt/internal/model"
)

// A job with secrets runs only on a machine that holds a box of them; one
// without (SealedFor nil) runs anywhere.
func TestAMachineWithoutABoxOfTheJobsSecretsRefusesIt(t *testing.T) {
	now := time.Now()
	m := model.Machine{Name: "newbox", Online: true}
	j := model.Job{ID: "j", SecretNames: []string{"API_KEY"}, SealedFor: []string{"gpubox"}}
	if r := Refuse(m, Usage{}, j, model.Needs{Cores: 1, MemMB: 256}, now); r.State != UnsealedFor("newbox") || r.Busy {
		t.Fatalf("refusal %+v", r)
	}
	if MachineFitsStatic(m, j, model.Needs{Cores: 1, MemMB: 256}, now) {
		t.Fatal("it fits a machine without its secrets")
	}
	j.SealedFor = []string{"gpubox", "newbox"}
	if r := refuseStatic(m, j, model.Needs{}, now); r.State == UnsealedFor("newbox") {
		t.Fatal("refused where its secrets were sealed")
	}
	j.SealedFor = nil
	if r := refuseStatic(m, j, model.Needs{}, now); r.State == UnsealedFor("newbox") {
		t.Fatal("a job placed anywhere was refused for its secrets")
	}
}
