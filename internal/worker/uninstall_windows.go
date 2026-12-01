package worker

import "context"

// removeTaktDocker does nothing on Windows: Takt's containers live in its
// own WSL 2 distro, which the uninstaller unregisters whole.
func removeTaktDocker(context.Context) []string { return nil }
