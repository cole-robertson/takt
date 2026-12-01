package container

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"sort"

	"takt.now/takt/internal/model"
)

// ImageHash names the image built from c in repoRoot: 16 hex digits of a
// hash of the Dockerfile, its lockfiles and COPY sources, target and build
// args. A worker tags the image it builds with it and pushes it to the
// coordinator's registry as <repo>:<hash>-<arch>. The client works it out
// when it submits a job too, so the registry keeps that tag while the job
// waits or runs. It is "" when c isn't built from a Dockerfile.
func ImageHash(repoRoot string, c *model.Container) string {
	if c == nil || c.Dockerfile == "" {
		return ""
	}
	h := sha256.New()
	fmt.Fprintf(h, "dockerfile=%s\ncontext=%s\ntarget=%s\n", c.Dockerfile, c.Context, c.Target)
	keys := make([]string, 0, len(c.BuildArgs))
	for k := range c.BuildArgs {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		fmt.Fprintf(h, "arg %s=%s\n", k, c.BuildArgs[k])
	}
	for _, rel := range HashInputs(repoRoot, c) {
		data, _ := os.ReadFile(filepath.Join(repoRoot, rel))
		fmt.Fprintf(h, "file %s %d\n", rel, len(data))
		h.Write(data)
	}
	return hex.EncodeToString(h.Sum(nil))[:16]
}
