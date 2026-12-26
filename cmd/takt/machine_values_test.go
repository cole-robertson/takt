package main

import (
	"flag"
	"io"
	"strings"
	"testing"
	"time"

	"takt.now/takt/internal/model"
)

// takt machine set takes values beside its switches: a time, a number of
// cores and a size, each also "default" for Takt's own.
func TestMachineSetValues(t *testing.T) {
	parse := func(args ...string) (machineValues, error) {
		t.Helper()
		fs := flag.NewFlagSet("machine set", flag.ContinueOnError)
		fs.SetOutput(io.Discard)
		o := defineMachineSetFlags(fs)
		if err := fs.Parse(args); err != nil {
			t.Fatalf("%v: %v", args, err)
		}
		return parseMachineValues(*o.autoAfter, *o.maxAwake, *o.keepCores, *o.keepMem)
	}
	v, err := parse("--auto-sleep-after", "5m", "--max-awake", "5h30m", "--interactive-cores", "4", "--interactive-mem", "8G")
	if err != nil || v.after == nil || *v.after != 5*time.Minute || v.maxAwake == nil || *v.maxAwake != 5*time.Hour+30*time.Minute || v.cores == nil || *v.cores != 4 || v.memMB == nil || *v.memMB != 8192 {
		t.Fatalf("5m, 5h30m, 4 cores, 8G: %+v %v", v, err)
	}
	v, err = parse("--max-awake", "off")
	if err != nil || v.maxAwake == nil || *v.maxAwake != 0 || !v.any() {
		t.Fatalf("--max-awake off: %+v %v", v, err)
	}
	v, err = parse("--auto-sleep-after", "1h30m", "--interactive-mem", "512M")
	if err != nil || *v.after != 90*time.Minute || v.cores != nil || *v.memMB != 512 || !v.any() {
		t.Fatalf("1h30m and 512M: %+v %v", v, err)
	}
	// default is Takt's own again: 0 on the wire.
	v, err = parse("--auto-sleep-after", "default", "--interactive-cores", "default", "--interactive-mem", "default")
	if err != nil || v.after == nil || *v.after != 0 || v.cores == nil || *v.cores != 0 || v.memMB == nil || *v.memMB != 0 {
		t.Fatalf("default: %+v %v", v, err)
	}
	if v, err = parse("--jobs", "off"); err != nil || v.any() {
		t.Fatalf("no values: %+v %v", v, err)
	}
	for _, bad := range []struct{ flag, value, says string }{
		{"--auto-sleep-after", "5", "from 1m to 24h"}, // no unit
		{"--auto-sleep-after", "30s", "from 1m to 24h"},
		{"--auto-sleep-after", "25h", "from 1m to 24h"},
		{"--auto-sleep-after", "on", "from 1m to 24h"},
		{"--max-awake", "5m", "from 10m to 168h"},
		{"--max-awake", "200h", "from 10m to 168h"},
		{"--max-awake", "on", "from 10m to 168h"},
		{"--interactive-cores", "0", "a number of cores"},
		{"--interactive-cores", "two", "a number of cores"},
		{"--interactive-mem", "lots", "a size such as 8G"},
		{"--interactive-mem", "0", "a size such as 8G"},
	} {
		if _, err := parse(bad.flag, bad.value); err == nil || !strings.Contains(err.Error(), bad.says) {
			t.Errorf("%s %s: %v, want an error that says %q", bad.flag, bad.value, err, bad.says)
		}
	}
}

func TestKeepWords(t *testing.T) {
	on := true
	for want, m := range map[string]model.Machine{
		"2 cores and 4 GB":   {Cores: 12, MemTotalMB: 32768, Interactive: &on},
		"1 core and 4 GB":    {Cores: 4, MemTotalMB: 16384},
		"4 cores and 8 GB":   {Cores: 12, MemTotalMB: 32768, InteractiveKeepCores: 4, InteractiveKeepMemMB: 8192},
		"1 core and 1.5 GB":  {Cores: 12, MemTotalMB: 32768, InteractiveKeepCores: 1, InteractiveKeepMemMB: 1536},
		"11 cores and 31 GB": {Cores: 12, MemTotalMB: 32768, InteractiveKeepCores: 64, InteractiveKeepMemMB: 65536},
	} {
		if got := keepWords(m); got != want {
			t.Errorf("keepWords = %q, want %q", got, want)
		}
	}
	for want, d := range map[string]time.Duration{"10 minutes": 10 * time.Minute, "1 minute": time.Minute, "1 hour": time.Hour, "90 minutes": 90 * time.Minute, "24 hours": 24 * time.Hour} {
		if got := model.IdleWords(d); got != want {
			t.Errorf("IdleWords(%s) = %q, want %q", d, got, want)
		}
	}
}

// takt machine set takes --trusted on|off, and its help says where it is
// changed and what off leaves a machine's commands able to do.
func TestMachineSetSubmitFlag(t *testing.T) {
	fs := flag.NewFlagSet("machine set", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	o := defineMachineSetFlags(fs)
	if err := fs.Parse([]string{"--trusted", "off"}); err != nil || *o.submit != "off" {
		t.Fatalf("--trusted off: %q %v", *o.submit, err)
	}
	// Its name before the rename still works.
	if err := fs.Parse([]string{"--submit", "on"}); err != nil || *o.submit != "on" {
		t.Fatalf("--submit on: %q %v", *o.submit, err)
	}
	usage := fs.Lookup("trusted").Usage
	for _, want := range []string{"On by default", "--here", "can't make itself trusted"} {
		if !strings.Contains(usage, want) {
			t.Errorf("--trusted's help lacks %q: %s", want, usage)
		}
	}
}
