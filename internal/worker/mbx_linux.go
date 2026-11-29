package worker

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"takt.now/takt/internal/gitship"
)

// Rust builds go through Mr. Boxington (mbx) when the worker has it: one
// shared cache with its own size budget, instead of a full target directory
// per project, image, branch and worktree. A container job gets the host's
// mbx binary as its `cargo` (mbx acts as Cargo when called by that name),
// the machine's mbx cache at the same path, and its config, so containers
// and the host share one cache and one budget.

const mbxShimDst = "/opt/takt-mbx"

// findMbx returns the real mbx binary, never mise's shim (which is mise).
func findMbx() string {
	home, _ := os.UserHomeDir()
	for _, p := range []string{
		filepath.Join(home, ".local/share/mise/installs/mr-boxington/latest/mbx"),
		filepath.Join(home, ".local/share/mise/installs/mr-boxington/latest/.mise-bins/mbx"),
	} {
		if real, err := filepath.EvalSymlinks(p); err == nil {
			return real
		}
	}
	if p, err := exec.LookPath("mbx"); err == nil && !strings.Contains(p, "/mise/shims/") {
		if real, err := filepath.EvalSymlinks(p); err == nil {
			return real
		}
	}
	return ""
}

type mbxSetup struct {
	Shim     string // directory holding mbx and a `cargo` link to it
	CacheDir string
	Config   string // mbx's config directory, "" when it has none
}

// mbxOnWorker prepares the shim directory for this machine's mbx.
func mbxOnWorker(ctx context.Context) (mbxSetup, bool) {
	bin := findMbx()
	if bin == "" {
		return mbxSetup{}, false
	}
	out, err := exec.CommandContext(ctx, bin, "settings", "get", "cache_dir").Output()
	if err != nil {
		return mbxSetup{}, false
	}
	cache := strings.Trim(strings.TrimSpace(string(out)), `"`)
	if !filepath.IsAbs(cache) || os.MkdirAll(cache, 0o755) != nil {
		return mbxSetup{}, false
	}
	info, err := os.Stat(bin)
	if err != nil {
		return mbxSetup{}, false
	}
	shim := filepath.Join(gitship.WorkerCacheDir(), "mbx-shim", fmt.Sprintf("%x-%x", info.Size(), info.ModTime().Unix()))
	if _, err := os.Stat(filepath.Join(shim, "cargo")); err != nil {
		tmp := shim + ".tmp"
		_ = os.RemoveAll(tmp)
		if os.MkdirAll(tmp, 0o755) != nil || copyFile(bin, filepath.Join(tmp, "mbx")) != nil ||
			os.Symlink("mbx", filepath.Join(tmp, "cargo")) != nil || os.Rename(tmp, shim) != nil {
			_ = os.RemoveAll(tmp)
			return mbxSetup{}, false
		}
	}
	s := mbxSetup{Shim: shim, CacheDir: cache}
	if dir, err := os.UserConfigDir(); err == nil {
		if _, err := os.Stat(filepath.Join(dir, "mbx")); err == nil {
			s.Config = filepath.Join(dir, "mbx")
		}
	}
	return s, true
}

func copyFile(src, dst string) error {
	data, err := os.ReadFile(src)
	if err != nil {
		return err
	}
	return os.WriteFile(dst, data, 0o755)
}

// mbxRunsIn says whether the host's mbx runs in an image (it needs glibc of
// a matching architecture), remembered per image.
func mbxRunsIn(ctx context.Context, image string, s mbxSetup) bool {
	id := imageID(ctx, image)
	mark := filepath.Join(gitship.WorkerCacheDir(), "mbx-shim", "images", filepath.Base(s.Shim)+"-"+id)
	if v, err := os.ReadFile(mark); err == nil {
		return string(v) == "ok"
	}
	_, err := docker(ctx, "run", "--rm", "--user", "0", "--entrypoint", mbxShimDst+"/mbx", "-v", s.Shim+":"+mbxShimDst+":ro", image, "--version")
	v := "ok"
	if err != nil {
		v = "no"
	}
	_ = os.MkdirAll(filepath.Dir(mark), 0o755)
	_ = os.WriteFile(mark, []byte(v), 0o644)
	return v == "ok"
}

// mbxContainer returns the mounts that run a container job's Cargo through
// mbx, setting PATH and mbx's settings in env, or nil when it can't.
func mbxContainer(ctx context.Context, image string, env map[string]string, out io.Writer) []string {
	s, ok := mbxOnWorker(ctx)
	if !ok || !mbxRunsIn(ctx, image, s) {
		return nil
	}
	path := env["PATH"]
	if path == "" {
		path = imageEnv(ctx, image, "PATH")
	}
	if path == "" {
		path = "/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"
	}
	env["PATH"] = mbxShimDst + ":" + path
	env["MBX_CACHE_DIR"] = s.CacheDir
	mounts := []string{
		"type=bind,src=" + s.Shim + ",dst=" + mbxShimDst + ",readonly",
		"type=bind,src=" + s.CacheDir + ",dst=" + s.CacheDir,
	}
	if s.Config != "" {
		mounts = append(mounts, "type=bind,src="+s.Config+",dst=/opt/takt-mbx-config/mbx,readonly")
		env["XDG_CONFIG_HOME"] = "/opt/takt-mbx-config"
	}
	fmt.Fprintf(out, "takt: Cargo runs through mbx (cache %s)\n", s.CacheDir)
	return mounts
}

// mbxHostPath is PATH for a host job with the machine's mbx as its Cargo,
// or "" when the machine has none.
func mbxHostPath(ctx context.Context, path string) string {
	s, ok := mbxOnWorker(ctx)
	if !ok {
		return ""
	}
	return s.Shim + ":" + path
}
