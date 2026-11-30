package store

import (
	"fmt"
	"path/filepath"
	"testing"
	"time"
)

func TestWarmImagesAreTheMachinesHoldingTheNewestBuild(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "takt.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	t0 := time.Now()
	repo := "takt/chatwithwork"
	_ = s.RecordImageUse(repo, "old-amd64", "gpubox", true, t0)
	_ = s.RecordImageUse(repo, "old-amd64", "laptop", false, t0.Add(time.Second))
	_ = s.RecordImageUse(repo, "new-amd64", "local", true, t0.Add(2*time.Second))
	_ = s.RecordImageUse(repo, "new-arm64", "build-mac", true, t0.Add(3*time.Second))
	_ = s.RecordImageUse(repo, "new-amd64", "gpubox", false, t0.Add(4*time.Second))
	warm, err := s.WarmImages()
	if err != nil {
		t.Fatal(err)
	}
	if got := fmt.Sprint(warm[repo]); got != "map[build-mac:true gpubox:true local:true]" {
		t.Fatalf("warm = %s", got)
	}
	_ = s.ForgetImageTag(repo, "new-amd64")
	_ = s.ForgetImageTag(repo, "new-arm64")
	warm, _ = s.WarmImages()
	if got := fmt.Sprint(warm[repo]); got != "map[gpubox:true laptop:true]" {
		t.Fatalf("after GC, warm = %s", got)
	}
}
