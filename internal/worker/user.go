//go:build !windows

package worker

import (
	"bytes"
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"takt.now/takt/internal/gitship"
)

// A job runs as a normal user, never as root: the user the devcontainer or
// image names, with its uid moved to the worker's so the checkout and caches
// stay writable, or else the worker's own uid. Bubblewrap and Chromium's
// sandbox need unprivileged user namespaces, which Docker's default seccomp
// profile keeps for CAP_SYS_ADMIN and its masked /proc paths stop them
// mounting /proc. A non-root job gets both, never --privileged.

//go:embed seccomp-userns.json
var seccompUserns []byte

// jobHome is HOME for a job whose user has none of its own in the image.
const jobHome = "/home/takt"

// jobUser is how a job's container runs: the image (maybe one with the
// user's uid moved), docker create options, and the user's HOME.
type jobUser struct {
	Image string
	Args  []string
	Home  string
	Root  bool
	UID   int
	GID   int
}

// hostIDs is the uid and gid a job's files belong to.
func hostIDs() (int, int) {
	uid, gid := os.Getuid(), os.Getgid()
	if runtime.GOOS != "linux" || uid <= 0 {
		return 1000, 1000 // Docker Desktop maps bind mounts itself; a worker run as root still runs jobs as a user
	}
	return uid, gid
}

// isRootUser says whether a container user spec (name, uid, or user:group) is root.
func isRootUser(u string) bool {
	name, _, _ := strings.Cut(u, ":")
	return name == "root" || name == "0"
}

// resolveJobUser picks the container user. want is the devcontainer's
// remoteUser or containerUser; an explicit root there is honoured.
func resolveJobUser(ctx context.Context, image, want string, out io.Writer) jobUser {
	if want != "" && isRootUser(want) {
		return jobUser{Image: image, Root: true}
	}
	uid, gid := hostIDs()
	if want == "" {
		want, _ = docker(ctx, "image", "inspect", "--format", "{{.Config.User}}", image)
		want = strings.TrimSpace(want)
	}
	asHost := func() jobUser {
		img, err := namedUserImage(ctx, image, uid, gid, out)
		if err != nil {
			fmt.Fprintf(out, "takt: could not name uid %d in %s (%v); tools that look up the user may fail\n", uid, image, err)
			img = image
		}
		return jobUser{Image: img, Home: jobHome, UID: uid, GID: gid, Args: append([]string{
			"--user", fmt.Sprintf("%d:%d", uid, gid),
			// exec: build scripts load libraries they download into the cache
			// (ONNX Runtime's libwebgpu_dawn.so); Docker's tmpfs is noexec.
			"--tmpfs", jobHome + ":exec,mode=1777",
		}, sandboxArgs()...)}
	}
	if want == "" || isRootUser(want) {
		return asHost()
	}
	name, _, _ := strings.Cut(want, ":")
	if _, err := strconv.Atoi(name); err == nil {
		return asHost() // a bare uid has no home or name to move
	}
	cuid, _, home, err := imageUser(ctx, image, name)
	if err != nil {
		fmt.Fprintf(out, "takt: user %s not found in %s (%v); running as uid %d\n", name, image, err, uid)
		return asHost()
	}
	img := image
	if cuid != uid {
		img, err = remapUser(ctx, image, name, home, uid, gid, out)
		if err != nil {
			fmt.Fprintf(out, "takt: could not give %s uid %d (%v); running as uid %d\n", name, uid, err, uid)
			return asHost()
		}
	}
	return jobUser{Image: img, Home: home, UID: uid, GID: gid,
		Args: append([]string{"--user", fmt.Sprintf("%s:%d", name, gid)}, sandboxArgs()...)}
}

// imageUser looks a user up in an image's /etc/passwd.
func imageUser(ctx context.Context, image, name string) (uid, gid int, home string, err error) {
	out, err := docker(ctx, "run", "--rm", "--user", "0", "--entrypoint", "sh", image, "-c",
		`awk -F: -v u="$1" '$1 == u { print $3, $4, $6; found = 1 } END { exit !found }' /etc/passwd`, "sh", name)
	if err != nil {
		return 0, 0, "", err
	}
	f := strings.Fields(out)
	if len(f) != 3 {
		return 0, 0, "", fmt.Errorf("unexpected passwd entry %q", out)
	}
	uid, _ = strconv.Atoi(f[0])
	gid, _ = strconv.Atoi(f[1])
	return uid, gid, f[2], nil
}

// remapUser builds (once) an image whose user has the worker's uid and gid,
// as the devcontainer CLI's updateRemoteUserUID does, editing passwd and group
// directly so it needs no usermod in the image.
func remapUser(ctx context.Context, image, name, home string, uid, gid int, out io.Writer) (string, error) {
	dockerfile := fmt.Sprintf(`FROM %s
USER root
RUN set -e; g="$(awk -F: -v u=%[2]s '$1 == u { print $4 }' /etc/passwd)"; \
    sed -i -E "s/^(%[2]s:[^:]*):[0-9]+:[0-9]+:/\1:%[3]d:%[4]d:/" /etc/passwd; \
    sed -i -E "s/^([^:]*:[^:]*):$g:/\1:%[4]d:/" /etc/group; \
    if [ -d %[5]q ]; then chown -R %[3]d:%[4]d %[5]q; fi
USER %[2]s
`, image, name, uid, gid, home)
	return userImage(ctx, image, dockerfile, fmt.Sprintf("giving %s in %s uid %d", name, image, uid), out)
}

// namedUserImage builds (once) an image where uid and gid have passwd and
// group entries, as a job's user needs: libpq, ssh, git and whoami look the
// user up and fail without one (Postgres clients refuse to connect). It also
// gives the job user the image's gem directory, so a `bundle install` in
// prepare can add gems the image's Gemfile didn't have.
func namedUserImage(ctx context.Context, image string, uid, gid int, out io.Writer) (string, error) {
	dockerfile := fmt.Sprintf(`FROM %s
USER root
RUN grep -q '^[^:]*:[^:]*:%[2]d:' /etc/passwd || echo 'takt:x:%[2]d:%[3]d:Takt job:%[4]s:/bin/sh' >> /etc/passwd; \
    grep -q '^[^:]*:[^:]*:%[3]d:' /etc/group || echo 'takt:x:%[3]d:' >> /etc/group; \
    for d in "$GEM_HOME" "$BUNDLE_PATH"; do if [ -n "$d" ] && [ -d "$d" ]; then chown -R %[2]d:%[3]d "$d"; fi; done
`, image, uid, gid, jobHome)
	return userImage(ctx, image, dockerfile, fmt.Sprintf("naming uid %d in %s", uid, image), out)
}

// userImage builds a small image on top of image from dockerfile, once: its
// tag is keyed by the base image's ID and the dockerfile.
func userImage(ctx context.Context, image, dockerfile, what string, out io.Writer) (string, error) {
	sum := sha256.Sum256([]byte(imageID(ctx, image) + "\n" + dockerfile))
	tag := "takt-user:" + hex.EncodeToString(sum[:])[:16]
	if _, err := docker(ctx, "image", "inspect", "--format", "{{.Id}}", tag); err == nil {
		return tag, nil
	}
	fmt.Fprintf(out, "takt: %s (once per image)\n", what)
	// takt.base lets the disk policy drop this image once its base is gone.
	base, _ := docker(ctx, "image", "inspect", "--format", "{{.Id}}", image)
	cmd := exec.CommandContext(ctx, dockerBin(), "build", "-q", "-t", tag, "--label", "takt.user-of="+lowerName(image), "--label", "takt.base="+strings.TrimSpace(base), "-")
	cmd.Env = dockerEnv()
	cmd.Stdin = strings.NewReader(dockerfile)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("%s", strings.TrimSpace(stderr.String()))
	}
	return tag, nil
}

// sandboxArgs lets a non-root job create user namespaces and mount /proc in
// them. Root keeps Docker's defaults: unmasked /proc is only safe for a user
// without capabilities in the host's namespaces.
func sandboxArgs() []string {
	path := filepath.Join(gitship.WorkerCacheDir(), "seccomp-userns.json")
	if have, err := os.ReadFile(path); err != nil || !bytes.Equal(have, seccompUserns) {
		_ = os.MkdirAll(filepath.Dir(path), 0o755)
		tmp := path + ".tmp"
		if os.WriteFile(tmp, seccompUserns, 0o644) != nil || os.Rename(tmp, path) != nil {
			return nil
		}
	}
	args := []string{"--security-opt", "seccomp=" + path, "--security-opt", "systempaths=unconfined"}
	if dockerUsesAppArmor() {
		// docker-default forbids the mounts a sandbox makes in its own
		// namespaces ("Failed to make / slave"). The job is still a user
		// without capabilities on the host, as on hosts without AppArmor.
		args = append(args, "--security-opt", "apparmor=unconfined")
	}
	return args
}

var (
	appArmorOnce sync.Once
	appArmorOn   bool
)

func dockerUsesAppArmor() bool {
	appArmorOnce.Do(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		out, err := docker(ctx, "info", "--format", "{{json .SecurityOptions}}")
		appArmorOn = err == nil && strings.Contains(out, "apparmor")
	})
	return appArmorOn
}

// ownCaches hands cache mounts that a root job (or a fresh Docker volume)
// left owned by root to the job's user, once per mount: a marker file says
// it was done. Bind mounts that already carry it skip the helper container.
func ownCaches(ctx context.Context, image string, mounts []string, uid, gid int, out io.Writer) {
	marker := fmt.Sprintf(".takt-owner-%d", uid)
	var need []string
	var dsts []string
	for _, m := range mounts {
		opts := map[string]string{}
		for _, kv := range strings.Split(m, ",") {
			k, v, _ := strings.Cut(kv, "=")
			opts[k] = v
		}
		dst := opts["dst"]
		if dst == "" || opts["type"] == "tmpfs" {
			continue
		}
		if opts["type"] == "bind" {
			if _, err := os.Stat(filepath.Join(opts["src"], marker)); err == nil {
				continue
			}
		}
		need = append(need, m)
		dsts = append(dsts, dst)
	}
	if len(need) == 0 {
		return
	}
	args := []string{"run", "--rm", "--user", "0", "--entrypoint", "sh"}
	for _, m := range need {
		args = append(args, "--mount", m)
	}
	script := fmt.Sprintf(`for d; do [ -e "$d/%[1]s" ] && continue; chown -R %[2]d:%[3]d "$d" && touch "$d/%[1]s" && chown %[2]d:%[3]d "$d/%[1]s"; done`, marker, uid, gid)
	args = append(args, image, "-c", script, "sh")
	args = append(args, dsts...)
	if _, err := docker(ctx, args...); err != nil {
		fmt.Fprintf(out, "takt: could not hand caches to uid %d: %v\n", uid, err)
	}
}
