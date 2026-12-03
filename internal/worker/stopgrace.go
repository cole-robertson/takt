package worker

import "time"

// StopGrace is how long a job Takt stops (takt cancel, a timeout, a
// machine stopped) has between TERM and KILL: time for a trap to remove
// what the job made, a test runner to shut its browsers, a container's
// init to pass the signal on. A cancelled job used to be killed outright,
// and left a file its TERM trap would have removed.
var StopGrace = 10 * time.Second
