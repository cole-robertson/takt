//go:build !windows

package worker

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"takt.now/takt/internal/gitship"
	"time"

	"takt.now/takt/internal/model"
	"takt.now/takt/internal/paths"
)

// The worker's side of the disk policy (disk.go): what it finds on this
// machine, and how it removes it.

// touchCache marks a cache directory as used now; writes deep inside it
// don't change its own time.
func touchCache(dir string) {
	now := time.Now()
	_ = os.Chtimes(dir, now, now)
}

// buildCacheDir is where a project's build and package caches live: in
// Takt's cache directory, which TAKT_CACHE_DIR can put on a bigger disk.
func buildCacheDir(project string) string {
	return filepath.Join(cacheRoot(), "cache", project)
}

// imageUseMarker is the file a job touches when it runs in an image (by
// its short ID), since Docker keeps no last use of images.
func imageUseMarker(root, id string) string {
	id = strings.TrimPrefix(id, "sha256:")
	if len(id) > 12 {
		id = id[:12]
	}
	return filepath.Join(root, "used", "images", id)
}

// markImageUsed records that a job runs in image now.
func markImageUsed(ctx context.Context, image string) {
	if id := imageID(ctx, image); id != "" && id != lowerName(image) {
		markUsed(imageUseMarker(cacheRoot(), id))
	}
}

// tartUseMarker is the file touched when a VM starts from a Tart image.
func tartUseMarker(root, ref string) string {
	return filepath.Join(root, "used", "tart", lowerName(ref))
}

// --- Disks ----------------------------------------------------------------

// statDisk is the free and total bytes of the disk path is on, and that
// disk's device number.
func statDisk(path string) (free, size uint64, dev string, ok bool) {
	var s syscall.Stat_t
	if syscall.Stat(path, &s) != nil {
		return 0, 0, "", false
	}
	free, size, ok = paths.DiskSpace(path)
	return free, size, strconv.FormatUint(uint64(s.Dev), 10), ok
}

// dirBytes is the disk space the files under dir take.
func dirBytes(dir string) uint64 {
	var total uint64
	_ = filepath.WalkDir(dir, func(_ string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if info, err := d.Info(); err == nil {
			if st, ok := info.Sys().(*syscall.Stat_t); ok {
				total += uint64(st.Blocks) * 512
			}
		}
		return nil
	})
	return total
}

// --- Docker ---------------------------------------------------------------

type dockerCLI struct{}

func parseTime(s string) time.Time {
	t, _ := time.Parse(time.RFC3339Nano, s)
	return t
}

// inspectAll runs `docker <kind> inspect` on every id and decodes each
// line; it fails when any of them can't be read.
func inspectAll(ctx context.Context, kind string, ids []string, each func([]byte) error) error {
	if len(ids) == 0 {
		return nil
	}
	out, err := docker(ctx, append([]string{kind, "inspect", "--format", "{{json .}}"}, ids...)...)
	if err != nil {
		return err
	}
	for _, line := range strings.Split(out, "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		if err := each([]byte(line)); err != nil {
			return err
		}
	}
	return nil
}

func uniqueFields(s string) []string {
	seen := map[string]bool{}
	var out []string
	for _, f := range strings.Fields(s) {
		if !seen[f] {
			seen[f] = true
			out = append(out, f)
		}
	}
	return out
}

func (dockerCLI) Images(ctx context.Context) ([]dImage, error) {
	ids, err := docker(ctx, "image", "ls", "-aq", "--no-trunc")
	if err != nil {
		return nil, err
	}
	var out []dImage
	err = inspectAll(ctx, "image", uniqueFields(ids), func(line []byte) error {
		var raw struct {
			ID       string   `json:"Id"`
			RepoTags []string `json:"RepoTags"`
			Created  string   `json:"Created"`
			Config   struct {
				Labels map[string]string `json:"Labels"`
			} `json:"Config"`
			Metadata struct {
				LastTagTime string `json:"LastTagTime"`
			} `json:"Metadata"`
		}
		if err := json.Unmarshal(line, &raw); err != nil {
			return err
		}
		out = append(out, dImage{ID: raw.ID, Tags: raw.RepoTags, Labels: raw.Config.Labels, Created: parseTime(raw.Created), LastTag: parseTime(raw.Metadata.LastTagTime)})
		return nil
	})
	return out, err
}

func (dockerCLI) Containers(ctx context.Context) ([]dContainer, error) {
	ids, err := docker(ctx, "ps", "-aq", "--no-trunc")
	if err != nil {
		return nil, err
	}
	var out []dContainer
	err = inspectAll(ctx, "container", uniqueFields(ids), func(line []byte) error {
		var raw struct {
			ID      string `json:"Id"`
			Created string `json:"Created"`
			Image   string `json:"Image"`
			State   struct {
				Status     string `json:"Status"`
				FinishedAt string `json:"FinishedAt"`
			} `json:"State"`
			Config struct {
				Labels map[string]string `json:"Labels"`
			} `json:"Config"`
			Mounts []struct {
				Type   string `json:"Type"`
				Name   string `json:"Name"`
				Source string `json:"Source"`
			} `json:"Mounts"`
		}
		if err := json.Unmarshal(line, &raw); err != nil {
			return err
		}
		c := dContainer{ID: raw.ID, State: raw.State.Status, Labels: raw.Config.Labels, ImageID: raw.Image,
			Created: parseTime(raw.Created), Finished: parseTime(raw.State.FinishedAt)}
		for _, m := range raw.Mounts {
			if m.Type == "volume" && m.Name != "" {
				c.Volumes = append(c.Volumes, m.Name)
			} else if m.Source != "" {
				c.Binds = append(c.Binds, filepath.Clean(m.Source))
			}
		}
		out = append(out, c)
		return nil
	})
	return out, err
}

func (dockerCLI) Volumes(ctx context.Context) ([]dVolume, error) {
	names, err := docker(ctx, "volume", "ls", "-q")
	if err != nil {
		return nil, err
	}
	var out []dVolume
	err = inspectAll(ctx, "volume", uniqueFields(names), func(line []byte) error {
		var raw struct {
			Name      string            `json:"Name"`
			Labels    map[string]string `json:"Labels"`
			CreatedAt string            `json:"CreatedAt"`
		}
		if err := json.Unmarshal(line, &raw); err != nil {
			return err
		}
		out = append(out, dVolume{Name: raw.Name, Labels: raw.Labels, Created: parseTime(raw.CreatedAt)})
		return nil
	})
	return out, err
}

func (dockerCLI) PruneBuildCache(ctx context.Context, olderThan time.Duration) error {
	_, err := docker(ctx, "builder", "prune", "-af", "--filter", fmt.Sprintf("until=%dh", int(olderThan.Hours())))
	return err
}

func (dockerCLI) RemoveImage(ctx context.Context, ref string) error {
	_, err := docker(ctx, "image", "rm", ref) // a name only drops that name
	return err
}

func (dockerCLI) RemoveContainer(ctx context.Context, id string) error {
	_, err := docker(ctx, "rm", "-v", id)
	return err
}

func (dockerCLI) RemoveVolume(ctx context.Context, name string) error {
	_, err := docker(ctx, "volume", "rm", name)
	return err
}

func (dockerCLI) TaktBytes(ctx context.Context) uint64 {
	out, err := docker(ctx, "system", "df", "-v", "--format", "{{json .}}")
	if err != nil {
		return 0
	}
	return taktDockerBytes(out)
}

// taktDockerBytes reads `docker system df -v`: what the policy could free
// in Docker. That is the space only Takt's images take (each project's
// newest stays, and layers shared with other images aren't freed), and
// Takt's volumes. The build cache is everyone's, so it doesn't count.
func taktDockerBytes(df string) uint64 {
	var raw struct {
		Images []struct {
			Repository, Tag, UniqueSize, CreatedAt string
		}
		Volumes []struct {
			Name, Labels, Size string
		}
	}
	if json.Unmarshal([]byte(df), &raw) != nil {
		return 0
	}
	b := func(s string) uint64 { return uint64(parseDockerSize(s)) << 20 }
	newest := map[string]int{} // a project's repo: its newest image
	at := func(s string) time.Time {
		t, _ := time.Parse("2006-01-02 15:04:05 -0700 MST", s)
		return t
	}
	for i, im := range raw.Images {
		if strings.HasPrefix(im.Repository, "takt/") {
			if j, ok := newest[im.Repository]; !ok || at(im.CreatedAt).After(at(raw.Images[j].CreatedAt)) {
				newest[im.Repository] = i
			}
		}
	}
	var total uint64
	for i, im := range raw.Images {
		if j, ok := newest[im.Repository]; ok && j == i {
			continue
		}
		if isTaktImageRef(im.Repository + ":" + im.Tag) {
			total += b(im.UniqueSize)
		}
	}
	for _, v := range raw.Volumes {
		if isTaktVolume(dVolume{Name: v.Name, Labels: parseLabelList(v.Labels)}) {
			total += b(v.Size)
		}
	}
	return total
}

func parseLabelList(s string) map[string]string {
	out := map[string]string{}
	for _, kv := range strings.Split(s, ",") {
		if k, v, ok := strings.Cut(kv, "="); ok {
			out[k] = v
		}
	}
	return out
}

// --- What is Takt's ---------------------------------------------------------

var (
	proxyRefRe  = regexp.MustCompile(`^(127\.0\.0\.1|localhost|\[::1\]):[0-9]+/takt/`)
	legacyVolRe = regexp.MustCompile(`^takt-.+-(cache|cargo-registry|cargo-git|cargo-target-[a-z0-9._-]+)$`)
)

// splitRef splits an image reference into its repository and tag.
func splitRef(ref string) (repo, tag string) {
	if i := strings.LastIndex(ref, ":"); i > strings.LastIndex(ref, "/") {
		return ref[:i], ref[i+1:]
	}
	return ref, ""
}

// isTaktImageRef says whether ref is a name Takt gave an image: a project's
// (takt/<project>:<hash>), a job user's (takt-user:<hash>), or the
// registry's name for one a pull or push left behind.
func isTaktImageRef(ref string) bool {
	repo, _ := splitRef(ref)
	return repo == "takt-user" || strings.HasPrefix(repo, "takt/") || proxyRefRe.MatchString(ref)
}

// isTaktContainer says whether c is a job's container or one of its sidecars.
func isTaktContainer(c dContainer) bool {
	if c.Labels["takt.job"] != "" {
		return true
	}
	_, ok := jobFromProject(c.Labels["com.docker.compose.project"])
	return ok
}

// isTaktVolume says whether v is one of Takt's volumes: a project cache, a
// cache volume from before caches moved to the cache dir, or a sidecar's.
func isTaktVolume(v dVolume) bool {
	if _, ok := isImageVolumeCache(v); ok {
		return true
	}
	if legacyVolRe.MatchString(v.Name) {
		return true
	}
	_, ok := jobFromProject(v.Labels["com.docker.compose.project"])
	return ok
}

// --- The steps --------------------------------------------------------------

func (e *tidyEnv) steps() []tidyStep {
	var steps []tidyStep
	if e.docker != nil && e.ownedVM {
		// In a VM Takt owns, the build cache is Takt's too, and the most
		// expendable: it goes first, by the rules, not as a last resort.
		steps = append(steps, tidyStep{"build cache", e.vmBuildCacheItems})
	}
	if e.docker != nil {
		steps = append(steps,
			tidyStep{"images", e.imageItems},
			tidyStep{"containers", e.containerItems},
			tidyStep{"volumes", e.orphanVolumeItems})
	}
	if e.docker != nil && e.ownedVM {
		steps = append(steps, tidyStep{"other images", e.vmOtherImageItems}, tidyStep{"other volumes", e.vmOtherVolumeItems})
	}
	steps = append(steps, tidyStep{"checkouts", e.checkoutItems}, tidyStep{"mirrors", e.mirrorItems},
		tidyStep{"cargo targets", e.cargoTrimItems}, tidyStep{"caches", e.cacheItems})
	if e.vmImages != nil {
		steps = append(steps, tidyStep{"VM images", func(ctx context.Context) []tidyItem { return e.vmImages(e, ctx) }})
	}
	if e.docker != nil && !e.ownedVM {
		steps = append(steps, tidyStep{"build cache", e.buildCacheItems}) // the last resort
	}
	return steps
}

// vmBuildCacheItems: in a VM Takt owns, build cache unused for
// buildCacheMaxAge goes on every pass, and under pressure what no build
// used for recentlyUsed goes too.
func (e *tidyEnv) vmBuildCacheItems(context.Context) []tidyItem {
	prune := func(age time.Duration) func(context.Context) error {
		return func(ctx context.Context) error { return e.docker.PruneBuildCache(ctx, age) }
	}
	return []tidyItem{
		{what: "build cache unused for 7 days", kind: tidyVMBuildCache, disk: e.dockerDisk, expired: true, remove: prune(buildCacheMaxAge)},
		{what: "build cache unused for 3 hours", kind: tidyVMBuildCache, disk: e.dockerDisk, used: e.now.Add(-recentlyUsed), remove: prune(recentlyUsed)},
	}
}

// vmOtherImageItems: in a VM Takt owns, the images no job made by name
// (the bases builds pulled) are Takt's too. Untagged ones no container uses
// go on every pass; tagged ones only under pressure, least recently
// pulled first (Docker keeps no last use, and a base's creation date is
// its publisher's, not when it came here).
func (e *tidyEnv) vmOtherImageItems(ctx context.Context) []tidyItem {
	imgs, err := e.docker.Images(ctx)
	if err != nil {
		return nil
	}
	ctrs, err := e.docker.Containers(ctx)
	if err != nil {
		return nil
	}
	used := map[string]bool{}
	for _, c := range ctrs {
		used[c.ImageID] = true
	}
	var out []tidyItem
	for _, im := range imgs {
		if used[im.ID] || im.Labels["takt.repo"] != "" || im.Labels["takt.user-of"] != "" || slices.ContainsFunc(im.Tags, isTaktImageRef) {
			continue
		}
		when := latest(im.LastTag, im.Created, lastUsed(imageUseMarker(e.root, im.ID)))
		if e.now.Sub(when) < recentlyUsed {
			continue
		}
		if len(im.Tags) == 0 {
			id := im.ID
			out = append(out, tidyItem{what: "untagged image " + shortID(id), kind: tidyImages, disk: e.dockerDisk, used: when, expired: true,
				remove: func(ctx context.Context) error { return e.docker.RemoveImage(ctx, id) }})
			continue
		}
		for _, ref := range im.Tags {
			ref := ref
			out = append(out, tidyItem{what: "image " + ref, kind: tidyImages, disk: e.dockerDisk, used: when,
				remove: func(ctx context.Context) error { return e.docker.RemoveImage(ctx, ref) }})
		}
	}
	return out
}

var anonymousVolumeRe = regexp.MustCompile(`^[0-9a-f]{64}$`)

// vmOtherVolumeItems: in a VM Takt owns, volumes no container mounts that
// aren't one of Takt's by name. An anonymous one (a container's VOLUME left
// behind) goes after orphanGrace; a named one after projectCacheMaxAge, or
// sooner under pressure.
func (e *tidyEnv) vmOtherVolumeItems(ctx context.Context) []tidyItem {
	vols, err := e.docker.Volumes(ctx)
	if err != nil {
		return nil
	}
	ctrs, err := e.docker.Containers(ctx)
	if err != nil {
		return nil
	}
	mounted := mountedVolumes(ctrs)
	var out []tidyItem
	for _, v := range vols {
		if mounted[v.Name] || isTaktVolume(v) {
			continue
		}
		age := e.now.Sub(v.Created)
		anon := anonymousVolumeRe.MatchString(v.Name)
		if (anon && age < orphanGrace) || (!anon && age < recentlyUsed) {
			continue
		}
		name := v.Name
		out = append(out, tidyItem{what: "volume " + name, kind: tidyOrphans, disk: e.dockerDisk, used: v.Created,
			expired: anon || age > projectCacheMaxAge,
			remove:  func(ctx context.Context) error { return e.docker.RemoveVolume(ctx, name) }})
	}
	return out
}

// buildCacheItems: Docker's build cache is shared with every build on the
// machine, not only Takt's, and BuildKit's docker driver keeps one cache
// per daemon (a builder of Takt's own would need the docker-container
// driver, whose --load copies every image into Docker once more). So it
// goes only as a last resort, on a nearly full disk after all of Takt's own
// steps, and only what a week hasn't used.
func (e *tidyEnv) buildCacheItems(context.Context) []tidyItem {
	return []tidyItem{{what: "Docker's shared build cache unused for 7 days", kind: tidyBuildCache, disk: e.dockerDisk, lastResort: true,
		remove: func(ctx context.Context) error { return e.docker.PruneBuildCache(ctx, buildCacheMaxAge) }}}
}

// imageItems: Takt's images that no running job uses and none used
// lately. Each project keeps its newest image; the others go after
// imageMaxAge unused, or sooner under pressure. A job user's image goes
// with its base, or after imageMaxAge unused. Names a registry pull or push
// left behind always go. Images that aren't Takt's are never touched.
func (e *tidyEnv) imageItems(ctx context.Context) []tidyItem {
	imgs, err := e.docker.Images(ctx)
	if err != nil {
		return nil
	}
	ctrs, err := e.docker.Containers(ctx)
	if err != nil {
		return nil // can't tell what jobs use
	}
	return planImages(imgs, ctrs, e.now, func(id string) time.Time { return lastUsed(imageUseMarker(e.root, id)) },
		func(ref, what string, used time.Time, expired bool) tidyItem {
			return tidyItem{what: what, kind: tidyImages, disk: e.dockerDisk, used: used, expired: expired,
				remove: func(ctx context.Context) error { return e.docker.RemoveImage(ctx, ref) }}
		})
}

func planImages(imgs []dImage, ctrs []dContainer, now time.Time, marker func(id string) time.Time, item func(ref, what string, used time.Time, expired bool) tidyItem) []tidyItem {
	inUse := map[string]bool{}
	for _, c := range ctrs {
		inUse[c.ImageID] = true
	}
	ids, names := map[string]bool{}, map[string]bool{}
	for _, im := range imgs {
		ids[im.ID] = true
		for _, t := range im.Tags {
			names[lowerName(t)] = true
		}
	}
	usedAt := func(im dImage) time.Time { return latest(im.Created, im.LastTag, marker(im.ID)) }
	protected := func(im dImage) bool { return inUse[im.ID] || now.Sub(usedAt(im)) < recentlyUsed }

	var out []tidyItem
	type tagged struct {
		ref string
		im  dImage
	}
	byRepo := map[string][]tagged{}
	var users []tagged
	for _, im := range imgs {
		for _, ref := range im.Tags {
			repo, _ := splitRef(ref)
			switch {
			case proxyRefRe.MatchString(ref):
				if !protected(im) {
					out = append(out, item(ref, ref, usedAt(im), true))
				}
			case repo == "takt-user":
				users = append(users, tagged{ref, im})
			case strings.HasPrefix(repo, "takt/"):
				byRepo[repo] = append(byRepo[repo], tagged{ref, im})
			}
		}
		// An untagged image of Takt's (a tag moved on) is garbage.
		if len(im.Tags) == 0 && (im.Labels["takt.repo"] != "" || im.Labels["takt.user-of"] != "") && !inUse[im.ID] && now.Sub(im.Created) > recentlyUsed {
			out = append(out, item(im.ID, "untagged Takt image "+shortID(im.ID), im.Created, true))
		}
	}
	// Bases that go on this pass take their job users' images with them.
	going := map[string]bool{}
	for _, ts := range byRepo {
		newest := 0
		for i, t := range ts {
			if usedAt(t.im).After(usedAt(ts[newest].im)) {
				newest = i
			}
		}
		for i, t := range ts {
			if i == newest || protected(t.im) {
				continue
			}
			expired := now.Sub(usedAt(t.im)) > imageMaxAge
			if expired {
				going[t.im.ID], going[lowerName(t.ref)] = true, true
			}
			out = append(out, item(t.ref, t.ref, usedAt(t.im), expired))
		}
	}
	for _, t := range users {
		if protected(t.im) {
			continue
		}
		out = append(out, item(t.ref, t.ref, usedAt(t.im), baseGone(t.im, ids, names, going) || now.Sub(usedAt(t.im)) > imageMaxAge))
	}
	return out
}

// baseGone says whether a job user's image outlived the image it was made
// from: by the base's ID it records, or, for one made before it did, by
// the base's name it was labelled with.
func baseGone(im dImage, ids, names, going map[string]bool) bool {
	if base := im.Labels["takt.base"]; base != "" {
		return !ids[base] || going[base]
	}
	of := im.Labels["takt.user-of"]
	if of == "" {
		return false
	}
	if going[of] {
		return true
	}
	if names[of] {
		return false
	}
	for n := range names {
		if strings.HasSuffix(of, "-"+n) { // docker.io/library/ruby:3 is listed as ruby:3
			return false
		}
	}
	return true
}

func shortID(id string) string {
	id = strings.TrimPrefix(id, "sha256:")
	if len(id) > 12 {
		return id[:12]
	}
	return id
}

// containerItems: a job's container, or a sidecar, left stopped (a worker
// that died mid-job) or created and never started.
func (e *tidyEnv) containerItems(ctx context.Context) []tidyItem {
	ctrs, err := e.docker.Containers(ctx)
	if err != nil {
		return nil
	}
	var out []tidyItem
	for _, c := range ctrs {
		if !isTaktContainer(c) || c.running() {
			continue
		}
		since := c.Finished
		if c.State == "created" || since.IsZero() {
			since = c.Created
		}
		if e.now.Sub(since) < orphanGrace {
			continue // its job is still reading it, or about to start it
		}
		id := c.ID
		out = append(out, tidyItem{what: "stopped job container " + shortID(id), kind: tidyOrphans, disk: e.dockerDisk, expired: true,
			remove: func(ctx context.Context) error { return e.docker.RemoveContainer(ctx, id) }})
	}
	return out
}

// orphanVolumeItems: Takt's volumes no container mounts that no job will
// mount again: caches from before caches moved to the cache dir, and
// sidecars' volumes. A project's image volumes are caches (cacheItems).
func (e *tidyEnv) orphanVolumeItems(ctx context.Context) []tidyItem {
	vols, err := e.docker.Volumes(ctx)
	if err != nil {
		return nil
	}
	ctrs, err := e.docker.Containers(ctx)
	if err != nil {
		return nil
	}
	mounted := mountedVolumes(ctrs)
	var out []tidyItem
	for _, v := range vols {
		if _, cache := isImageVolumeCache(v); cache || mounted[v.Name] || !isTaktVolume(v) {
			continue
		}
		if e.now.Sub(v.Created) < orphanGrace {
			continue // a sidecar's, made just before its container
		}
		name := v.Name
		out = append(out, tidyItem{what: "volume " + name, kind: tidyOrphans, disk: e.dockerDisk, expired: true,
			remove: func(ctx context.Context) error { return e.docker.RemoveVolume(ctx, name) }})
	}
	return out
}

// removeCache deletes a cache, through a root container when a job that ran
// as root left files the worker's user can't remove.
func removeCache(ctx context.Context, path string) error {
	return removeUnder(ctx, filepath.Dir(path), []string{filepath.Base(path)})
}

// removeUnder deletes paths (relative to dir) like removeCache, with one
// root container for many of them rather than one each.
func removeUnder(ctx context.Context, dir string, rels []string) error {
	var left []string
	for _, rel := range rels {
		if err := os.RemoveAll(filepath.Join(dir, rel)); err != nil {
			left = append(left, rel)
		}
	}
	var failed error
	for len(left) > 0 {
		n := min(len(left), 500)
		args := []string{"run", "--rm", "--user", "0", "--entrypoint", "rm", "-v", dir + ":/p", "busybox:stable", "-rf"}
		for _, rel := range left[:n] {
			args = append(args, "/p/"+filepath.ToSlash(rel))
		}
		if _, err := docker(ctx, args...); err != nil {
			return err
		}
		for _, rel := range left[:n] {
			if err := os.RemoveAll(filepath.Join(dir, rel)); err != nil && failed == nil {
				failed = err
			}
		}
		left = left[n:]
	}
	return failed
}

// --- VM images --------------------------------------------------------------

// winTidy is what the Windows image's rule needs to know; tests fake it.
type winTidy struct {
	dir     string
	wanted  bool // this machine runs Windows VMs
	busy    bool // a build or a VM is running
	current *winImage
}

func realWinTidy(ctx context.Context) winTidy {
	dir := windowsImageDir()
	w := winTidy{dir: dir, wanted: windowsVMsWanted(), current: currentWindowsImage(dir), busy: winBuildRunning(dir)}
	if out, err := virsh(ctx, "list", "--name"); err == nil {
		for _, n := range strings.Fields(out) {
			if strings.HasPrefix(n, "takt-win") {
				w.busy = true
			}
		}
	} else if w.wanted {
		w.busy = true // can't tell: leave it
	}
	return w
}

// windowsImageItems: the Windows image goes when it can't serve jobs any
// more (an old format), or when this machine no longer runs Windows VMs
// and it is vmImageMaxAge unused (sooner under pressure). An image
// replaced by a newer one goes too. Never while a build or a VM runs.
func windowsImageItems(e *tidyEnv, w winTidy) []tidyItem {
	if w.busy {
		return nil
	}
	entries, _ := os.ReadDir(filepath.Join(w.dir, "images"))
	used := lastUsed(filepath.Join(w.dir, "last-used"))
	if w.current != nil {
		used = latest(used, w.current.BuiltAt)
	}
	var out []tidyItem
	for _, en := range entries {
		path := filepath.Join(w.dir, "images", en.Name())
		item := tidyItem{what: "Windows image " + en.Name(), kind: tidyVMImages, disk: e.cacheDisk, used: used, expired: true, bytes: dirBytes(path),
			remove: func(context.Context) error { return os.RemoveAll(path) }}
		if w.current != nil && path == w.current.Dir {
			if w.wanted && w.current.usable() {
				continue // the image jobs run in
			}
			item.expired = !w.current.usable() || e.now.Sub(used) > vmImageMaxAge
			item.remove = func(context.Context) error {
				_ = os.Remove(filepath.Join(w.dir, "current"))
				return os.RemoveAll(path)
			}
		} else if w.current == nil && w.wanted {
			continue // a build that failed keeps its directory for the next try
		}
		out = append(out, item)
	}
	return out
}

// windowsProjectItems: a project's Windows image (and a setup that failed)
// goes once the base image it was made on is gone or replaced (its jobs get
// a new one, built on the new base), when Windows VMs are off, or after
// vmImageMaxAge unused; under pressure, least recently used first. Never
// while a build or a VM runs.
func windowsProjectItems(e *tidyEnv, w winTidy) []tidyItem {
	if w.busy {
		return nil
	}
	root := winProjectsDir(w.dir)
	entries, _ := os.ReadDir(root)
	base := ""
	if w.current != nil && w.current.usable() {
		base = winBaseVersion(*w.current)
	}
	var out []tidyItem
	for _, en := range entries {
		pdir := filepath.Join(root, en.Name())
		if !en.IsDir() || winProjectLocked(pdir) {
			continue
		}
		what, made, onBase := "Windows image "+en.Name(), time.Time{}, ""
		var p winProjectImage
		var f winSetupFailure
		if raw, err := os.ReadFile(filepath.Join(pdir, "project.json")); err == nil && json.Unmarshal(raw, &p) == nil {
			what, made, onBase = "Windows image for "+p.Project+" ("+en.Name()+")", p.BuiltAt, p.Base
		} else if raw, err := os.ReadFile(filepath.Join(pdir, "failed.json")); err == nil && json.Unmarshal(raw, &f) == nil {
			what, made, onBase = "failed Windows setup for "+f.Project+" ("+en.Name()+")", f.At, f.Base
		}
		used := latest(made, lastUsed(filepath.Join(pdir, "last-used")))
		item := tidyItem{what: what, kind: tidyVMImages, disk: e.cacheDisk, used: used, bytes: dirBytes(pdir),
			expired: onBase == "" || onBase != base || !w.wanted || e.now.Sub(used) > vmImageMaxAge,
			remove:  func(context.Context) error { return os.RemoveAll(pdir) }}
		out = append(out, item)
	}
	return out
}

// tartEntry is an image in Tart's OCI cache.
type tartEntry struct {
	Name string
	Path string // its directory, or the tag's link to one
}

// tartHome is where Tart keeps its VMs and images.
func tartHome() string {
	if h := os.Getenv("TART_HOME"); h != "" {
		return h
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".tart")
}

// tartRefPath is where Tart's OCI cache keeps ref: a tag is a link to the
// digest's directory beside it.
func tartRefPath(home, ref string) string {
	if repo, digest, ok := strings.Cut(ref, "@"); ok {
		return filepath.Join(home, "cache", "OCIs", repo, digest)
	}
	repo, tag := splitRef(ref)
	return filepath.Join(home, "cache", "OCIs", repo, tag)
}

var tartOCIs = func(ctx context.Context) ([]tartEntry, error) {
	out, err := tart(ctx, "list", "--source", "oci", "--format", "json")
	if err != nil {
		return nil, err
	}
	var raw []struct{ Name string }
	if err := json.Unmarshal([]byte(out), &raw); err != nil {
		return nil, err
	}
	home := tartHome()
	var list []tartEntry
	for _, r := range raw {
		list = append(list, tartEntry{Name: r.Name, Path: tartRefPath(home, r.Name)})
	}
	return list, nil
}

var tartDelete = func(ctx context.Context, name string) error {
	_, err := tart(ctx, "delete", name)
	return err
}

// tartImageItems: Tart images the Mac's settings don't need (an image it
// stopped using, an old digest a tag moved on from) go after
// vmImageMaxAge unused, sooner under pressure. The images the settings
// need, and the digests their tags point to, always stay.
func tartImageItems(e *tidyEnv, list []tartEntry, needed []string) []tidyItem {
	keep, keepRepo := map[string]bool{}, map[string]bool{}
	for _, ref := range needed {
		keep[ref] = true
		repo, _ := splitRef(ref)
		if target, err := os.Readlink(tartRefPath(tartHome(), ref)); err == nil {
			keep[repo+"@"+filepath.Base(target)] = true
		} else {
			keepRepo[repo] = true // can't tell which digest it is: keep them all
		}
	}
	var out []tidyItem
	for _, en := range list {
		repo, _ := splitRef(strings.SplitN(en.Name, "@", 2)[0])
		if keep[en.Name] || keepRepo[repo] {
			continue
		}
		used := lastUsed(tartUseMarker(e.root, en.Name))
		if info, err := os.Lstat(en.Path); err == nil {
			used = latest(used, info.ModTime())
		}
		if e.now.Sub(used) < recentlyUsed {
			continue
		}
		name := en.Name
		out = append(out, tidyItem{what: "Tart image " + name, kind: tidyVMImages, disk: e.vmDisk, used: used, bytes: dirBytes(en.Path),
			expired: e.now.Sub(used) > vmImageMaxAge,
			remove:  func(ctx context.Context) error { return tartDelete(ctx, name) }})
	}
	return out
}

func neededTartImages() []string {
	var refs []string
	for _, im := range macImages() {
		refs = append(refs, im.ref)
	}
	return refs
}

// --- The Mac's Linux VM -------------------------------------------------------

// linuxVMTidy has the takt in the Mac's Linux VM tidy the VM's own disk
// (its Docker and caches) by the same rules, when the VM is running; it
// never starts it. Tests replace it.
var linuxVMTidy = func(ctx context.Context) (string, error) {
	if !linuxVMRunning(ctx) {
		return "", errVMNotRunning
	}
	// A pass counts as a job, so the idle check leaves the VM up meanwhile.
	jobs := filepath.Join(linuxVMStateDir(), "jobs")
	_ = os.MkdirAll(jobs, 0o755)
	mark := filepath.Join(jobs, "disk-tidy")
	_ = os.WriteFile(mark, []byte(fmt.Sprint(os.Getpid())), 0o644)
	defer func() {
		_ = os.Remove(mark)
		touchLinuxVMActive()
	}()
	cmd := exec.CommandContext(ctx, tartBin(), "exec", LinuxVMName, vmTaktBin, "worker", "tidy-disk", "--vm")
	out, err := cmd.Output()
	return string(out), err
}

// linuxVMRunning says whether the Mac's Linux VM is up and answers.
func linuxVMRunning(ctx context.Context) bool {
	return linuxVMProcessUp() && linuxVMAnswers(ctx)
}

// readVMDiskNow reads the Mac's Linux VM's Docker disk, when it runs.
func readVMDiskNow(ctx context.Context) (free, size uint64, err error) {
	if runtime.GOOS != "darwin" || tartBin() == "" || !linuxVMRunning(ctx) {
		return 0, 0, errVMNotRunning
	}
	out, err := vmExec(ctx, LinuxVMName, vmDFCommand)
	if err != nil {
		return 0, 0, err
	}
	free, size, ok := parseDF(out)
	if !ok {
		return 0, 0, fmt.Errorf("df said %q", lastLines(out, 1))
	}
	return free, size, nil
}

// vmDiskGrowPlan says what happens to the Mac's short Linux VM disk: Takt
// grows it by itself while the Mac has the room (growRunningLinuxVMDisk),
// and only when it hasn't does the note give the command.
func vmDiskGrowPlan(d model.VMDisk) vmGrowPlan {
	// A reading from before Takt last grew it still counts the old size.
	if runtime.GOOS != "darwin" || !vmDiskShort(d) || !d.At.After(lastVMDiskGrowth()) {
		return vmGrowPlan{}
	}
	cur := cachedTartDiskGB()
	if cur <= 0 { // Tart can't say: the filesystem's size, which is a little less
		cur = int((d.SizeBytes + 1e9 - 1) / 1e9)
	}
	free, size, ok := vmOps.hostDisk()
	account := ""
	if sys, isSys := paths.SystemInstall(); isSys {
		account = sys.Account
	}
	return vmDiskGrowPlanFor(cur, free, size, ok, tartBin(), account)
}

// vmDiskGrowPlanFor plans growing a VM disk of cur GB on a Mac with
// hostFree of hostSize bytes free (hostOK when it could tell). The command
// names Tart by its path (bin), which a plain shell or ssh's PATH often
// lacks, and runs as Takt's account on a system install, whose Tart has
// the VM.
func vmDiskGrowPlanFor(cur int, hostFree, hostSize uint64, hostOK bool, bin, account string) vmGrowPlan {
	if hostOK {
		if to := planVMDiskGrowth(cur, hostFree, hostSize); to > cur {
			return vmGrowPlan{From: cur, To: to}
		}
	}
	t := "tart"
	if bin != "" {
		t = shellQuote(bin)
	}
	if account != "" {
		t = "sudo -u " + account + " -H " + t
	}
	return vmGrowPlan{
		Fix: fmt.Sprintf("%s stop %s; %s set %s --disk-size %d", t, LinuxVMName, t, LinuxVMName, grownDiskGB(cur)),
		Why: fmt.Sprintf("; this Mac hasn't the room to grow it and keep %d%% of its own disk free: make room on the Mac, then", keepFreePercent),
	}
}

var tartDiskCache struct {
	sync.Mutex
	gb int
	at time.Time
}

// cachedTartDiskGB is the VM's disk size as Tart set it, asked at most
// every vmDiskStale, for the probe.
func cachedTartDiskGB() int {
	tartDiskCache.Lock()
	defer tartDiskCache.Unlock()
	if time.Since(tartDiskCache.at) > vmDiskStale {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		tartDiskCache.gb, tartDiskCache.at = vmOps.diskGB(ctx), time.Now()
		cancel()
	}
	return tartDiskCache.gb
}

// tidyElsewhere tidies what this machine runs jobs in besides itself: a
// Mac's Linux VM, whose disk Takt grows when it is still short after that.
func tidyElsewhere(ctx context.Context, log io.Writer) tidyReport {
	if runtime.GOOS != "darwin" {
		return tidyReport{}
	}
	rep := tidyInLinuxVM(ctx, log)
	growRunningLinuxVMDisk(ctx, log)
	return rep
}

// dockerDiskShort says whether Docker's disk has less than keepFreePercent free.
func dockerDiskShort(ctx context.Context) bool {
	free, size, ok := dockerDiskSpace(ctx)
	return ok && free*100 < size*keepFreePercent
}

// dockerDiskSpace is the free and total bytes of Docker's disk, on Linux.
func dockerDiskSpace(ctx context.Context) (free, size uint64, ok bool) {
	if runtime.GOOS != "linux" {
		return 0, 0, false
	}
	dir, err := docker(ctx, "info", "--format", "{{.DockerRootDir}}")
	if err != nil {
		return 0, 0, false
	}
	free, size, _, ok = statDisk(strings.TrimSpace(dir))
	return free, size, ok
}

// tidyInLinuxVM runs the VM's pass and reads what it freed.
func tidyInLinuxVM(ctx context.Context, log io.Writer) tidyReport {
	out, err := linuxVMTidy(ctx)
	return readVMTidy(out, err, log)
}

// --- Passes -----------------------------------------------------------------

// newTidyEnv looks at this machine: its disks, Docker, its VM images.
// measure also adds up how much Takt's own files take (a walk of the
// cache dir and `docker system df`), which the hourly pass does.
func newTidyEnv(ctx context.Context, root string, measure bool) *tidyEnv {
	disks := diskSet{}
	e := &tidyEnv{now: time.Now(), root: root, jobs: filepath.Dir(JobRuntimeDir("job", 0)), cacheDisk: disks.at("the cache disk", root), ownedVM: ownedVM}
	if runtime.GOOS == "linux" {
		if dir, err := docker(ctx, "info", "--format", "{{.DockerRootDir}}"); err == nil {
			e.docker = dockerCLI{}
			e.dockerDisk = disks.at("Docker's disk", strings.TrimSpace(dir))
			if e.dockerDisk == nil {
				e.dockerDisk = e.cacheDisk // a rootful Docker's dir we can't stat: assume the same disk
			}
		}
		e.vmImages = func(e *tidyEnv, ctx context.Context) []tidyItem {
			w := realWinTidy(ctx)
			return append(windowsImageItems(e, w), windowsProjectItems(e, w)...)
		}
	}
	if runtime.GOOS == "darwin" && tartBin() != "" {
		e.vmDisk = disks.at("the Mac's disk", tartHome())
		e.vmImages = func(e *tidyEnv, ctx context.Context) []tidyItem {
			list, err := tartOCIs(ctx)
			if err != nil {
				return nil
			}
			return tartImageItems(e, list, neededTartImages())
		}
	}
	if measure {
		e.measure(ctx)
	}
	return e
}

// A retry checks its code out into the folder its first attempt used, where
// a job that ran as another user (a container's root) can leave files the
// worker's user can't remove.
func init() {
	gitship.RemoveTree = func(path string) error { return removeCache(context.Background(), path) }
}
