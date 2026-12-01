package sysinstall

// ExitRemoved is the worker's exit status once it was removed from its
// coordinator: takt-worker.service doesn't start it again
// (RestartPreventExitStatus).
const ExitRemoved = exitRemoved
