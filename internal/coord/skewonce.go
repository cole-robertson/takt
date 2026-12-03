package coord

import (
	"fmt"
	"os"
	"sync"
)

// SaySkew prints a line saying the coordinator runs another takt than this
// one. It is called once per process for each line; a program that knows
// its session (the CLI under an agent) wraps it to say each line once per
// session.
var SaySkew = func(line string) { fmt.Fprintln(os.Stderr, line) }

var skewSaid sync.Map

// SayVersionOnce says line through SaySkew the first time this process
// asks to: every reply during a deploy names the other version, and a
// takt run makes several calls.
func SayVersionOnce(line string) {
	if _, said := skewSaid.LoadOrStore(line, true); !said {
		SaySkew(line)
	}
}
