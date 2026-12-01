//go:build !windows

package worker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"syscall"
	"time"

	"takt.now/takt/internal/gitship"
)

// The worker's side of the disk policy (disk.go): what it finds on this
// machine, and how it removes it.

var cacheRoot = gitship.WorkerCacheDir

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

func statDisk(path string) (free, size, dev uint64, ok bool) {
	var st syscall.Statfs_t
	if syscall.Statfs(path, &st) != nil {
		return 0, 0, 0, false
	}
	var s syscall.Stat_t
	if syscall.Stat(path, &s) != nil {
		return 0, 0, 0, false
	}
	return uint64(st.Bavail) * uint64(st.Bsize), uint64(st.Blocks) * uint64(st.Bsize), uint64(s.Dev), true
}

// diskSet gives one tidyDisk per device, so a cache dir and Docker on the
// same disk share their budget.
type diskSet map[uint64]*tidyDisk

func (s diskSet) at(name, path string) *tidyDisk {
	free, size, dev, ok := statDisk(path)
	if !ok {
		return nil
	}
	if d, have := s[dev]; have {
		return d
	}
	d := &tidyDisk{name: name, free: free, size: size, stat: func() (uint64, uint64, bool) {
		f, sz, _, ok := statDisk(path)
		return f, sz, ok
	}}
	s[dev] = d
	return d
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

type dImage struct {
	ID      string
	Tags    []string
	Labels  map[string]string
	Created time.Time
	LastTag time.Time
}

type dContainer struct {
	ID       string
	State    string // running, exited, created, ...
	Labels   map[string]string
	ImageID  string
	Created  time.Time
	Finished time.Time
	Volumes  []string // named volumes it mounts
	Binds    []string // host paths it mounts
}

func (c dContainer) running() bool {
	return c.State == "running" || c.State == "paused" || c.State == "restarting" || c.State == "removing"
}

type dVolume struct {
	Name    string
	Labels  map[string]string
	Created time.Time
}

// dockerOps is what tidying needs from Docker; tests fake it.
type dockerOps interface {
	Images(ctx context.Context) ([]dImage, error)
	Containers(ctx context.Context) ([]dContainer, error)
	Volumes(ctx context.Context) ([]dVolume, error)
	// PruneBuildCache removes build cache unused for olderThan.
	PruneBuildCache(ctx context.Context, olderThan time.Duration) error
	RemoveImage(ctx context.Context, ref string) error
	RemoveContainer(ctx context.Context, id string) error
	RemoveVolume(ctx context.Context, name string) error
	// TaktBytes is how much of Docker's disk the policy could free (Takt's
	// images other than each project's newest, its volumes), 0 when unknown.
	TaktBytes(ctx context.Context) uint64
}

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
	proxyRefRe    = regexp.MustCompile(`^(127\.0\.0\.1|localhost|\[::1\]):[0-9]+/takt/`)
	legacyVolRe   = regexp.MustCompile(`^takt-.+-(cache|cargo-registry|cargo-git|cargo-target-[a-z0-9._-]+)$`)
	imageVolumeRe = regexp.MustCompile(`^takt-(.+)-vol-.+$`)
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

// isImageVolumeCache says whether v keeps a VOLUME a project's image
// declares (imageVolumeMounts), and names the project.
func isImageVolumeCache(v dVolume) (string, bool) {
	if p := v.Labels["takt.project"]; p != "" && v.Labels["takt.cache"] != "" {
		return p, true
	}
	if m := imageVolumeRe.FindStringSubmatch(v.Name); m != nil {
		return m[1], true
	}
	return "", false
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

type tidyEnv struct {
	now        time.Time
	root       string    // Takt's cache directory
	docker     dockerOps // nil: no Docker on this machine
	cacheDisk  *tidyDisk
	dockerDisk *tidyDisk
	vmDisk     *tidyDisk // where VM images live
	// vmImages lists the VM image items of this OS (Windows on Linux, Tart on a Mac).
	vmImages func(e *tidyEnv, ctx context.Context) []tidyItem
}

func (e *tidyEnv) steps() []tidyStep {
	var steps []tidyStep
	if e.docker != nil {
		steps = append(steps,
			tidyStep{"images", e.imageItems},
			tidyStep{"containers", e.containerItems},
			tidyStep{"volumes", e.orphanVolumeItems})
	}
	steps = append(steps, tidyStep{"caches", e.cacheItems})
	if e.vmImages != nil {
		steps = append(steps, tidyStep{"VM images", func(ctx context.Context) []tidyItem { return e.vmImages(e, ctx) }})
	}
	if e.docker != nil {
		steps = append(steps, tidyStep{"build cache", e.buildCacheItems}) // the last resort
	}
	return steps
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

func mountedVolumes(ctrs []dContainer) map[string]bool {
	m := map[string]bool{}
	for _, c := range ctrs {
		for _, v := range c.Volumes {
			m[v] = true
		}
	}
	return m
}

// inUse says whether path, or anything under it, is mounted by a job.
func inUse(path string, mounted map[string]bool) bool {
	for m := range mounted {
		if m == path || strings.HasPrefix(m, path+"/") {
			return true
		}
	}
	return false
}

// cacheItems: each project's caches in the cache dir, and the volumes its
// image declares. Unused for projectCacheMaxAge they go; under pressure
// the least recently used go first. A cargo target dir from before there
// was one per project goes once the project has its one.
func (e *tidyEnv) cacheItems(ctx context.Context) []tidyItem {
	mounted := map[string]bool{}
	var ctrs []dContainer
	if e.docker != nil {
		var err error
		if ctrs, err = e.docker.Containers(ctx); err != nil {
			return nil // can't tell what running jobs mount
		}
		for _, c := range ctrs {
			if c.running() {
				for _, b := range c.Binds {
					mounted[b] = true
				}
			}
		}
	}
	var out []tidyItem
	projectUse := map[string]time.Time{}
	projects, _ := os.ReadDir(filepath.Join(e.root, "cache"))
	for _, p := range projects {
		if !p.IsDir() {
			continue
		}
		dir := filepath.Join(e.root, "cache", p.Name())
		entries, _ := os.ReadDir(dir)
		if len(entries) == 0 {
			_ = os.Remove(dir)
			continue
		}
		hasTarget := false
		for _, en := range entries {
			if en.Name() == "cargo-target" {
				hasTarget = true
			}
		}
		for _, en := range entries {
			info, err := en.Info()
			if err != nil || !en.IsDir() {
				continue
			}
			path := filepath.Join(dir, en.Name())
			used := info.ModTime()
			projectUse[p.Name()] = latest(projectUse[p.Name()], used)
			legacy := hasTarget && strings.HasPrefix(en.Name(), "cargo-target-")
			if inUse(path, mounted) || (!legacy && e.now.Sub(used) < recentlyUsed) {
				continue
			}
			out = append(out, tidyItem{what: path, kind: tidyCaches, disk: e.cacheDisk, used: used,
				expired: legacy || e.now.Sub(used) > projectCacheMaxAge,
				remove:  func(ctx context.Context) error { return removeCache(ctx, path) }})
		}
	}
	if e.docker == nil {
		return out
	}
	vols, err := e.docker.Volumes(ctx)
	if err != nil {
		return out
	}
	mountedVols := mountedVolumes(ctrs)
	for _, v := range vols {
		project, ok := isImageVolumeCache(v)
		if !ok || mountedVols[v.Name] {
			continue
		}
		used := projectUse[project]
		if used.IsZero() {
			used = v.Created
		}
		if e.now.Sub(used) < recentlyUsed {
			continue
		}
		name := v.Name
		out = append(out, tidyItem{what: "volume " + name, kind: tidyCaches, disk: e.dockerDisk, used: used,
			expired: e.now.Sub(used) > projectCacheMaxAge,
			remove:  func(ctx context.Context) error { return e.docker.RemoveVolume(ctx, name) }})
	}
	return out
}

// removeCache deletes a cache, through a root container when a job that ran
// as root left files the worker's user can't remove.
func removeCache(ctx context.Context, path string) error {
	if err := os.RemoveAll(path); err == nil {
		return nil
	}
	parent, name := filepath.Dir(path), filepath.Base(path)
	if _, err := docker(ctx, "run", "--rm", "--user", "0", "--entrypoint", "rm", "-v", parent+":/p", "busybox:stable", "-rf", "/p/"+name); err != nil {
		return err
	}
	return os.RemoveAll(path)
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
	if exec.Command("launchctl", "print", fmt.Sprintf("gui/%d/%s", os.Getuid(), linuxVMAgent)).Run() != nil || !linuxVMAnswers(ctx) {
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
	cmd := exec.CommandContext(ctx, tartBin(), "exec", LinuxVMName, vmTaktBin, "worker", "tidy-disk")
	out, err := cmd.Output()
	return string(out), err
}

var errVMNotRunning = errors.New("the Linux VM isn't running")

// tidyInLinuxVM runs the VM's pass and reads what it freed.
func tidyInLinuxVM(ctx context.Context, log io.Writer) tidyReport {
	out, err := linuxVMTidy(ctx)
	if err != nil {
		if !errors.Is(err, errVMNotRunning) {
			fmt.Fprintf(log, "takt: couldn't tidy the Linux VM's disk: %s\n", lastLines(err.Error(), 1))
		}
		return tidyReport{}
	}
	var rep tidyReport
	lines := strings.Split(strings.TrimSpace(out), "\n")
	if json.Unmarshal([]byte(lines[len(lines)-1]), &rep) != nil {
		fmt.Fprintln(log, "takt: the Linux VM's takt didn't say what it freed")
		return tidyReport{}
	}
	if t := rep.total(); t > 0 {
		fmt.Fprintf(log, "takt: freed %d MB in the Linux VM\n", t>>20)
	}
	return rep
}

// --- Passes -----------------------------------------------------------------

// newTidyEnv looks at this machine: its disks, Docker, its VM images.
// measure also adds up how much Takt's own files take (a walk of the
// cache dir and `docker system df`), which the hourly pass does.
func newTidyEnv(ctx context.Context, root string, measure bool) *tidyEnv {
	disks := diskSet{}
	e := &tidyEnv{now: time.Now(), root: root, cacheDisk: disks.at("the cache disk", root)}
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

// measure adds up, per disk, what the policy could remove: project caches
// in the cache dir, Takt's images and volumes, and VM images no longer
// needed. The registry, mirrors, checkouts and a needed VM image stay
// whatever the policy does, so they don't count against maxTaktPercent.
func (e *tidyEnv) measure(ctx context.Context) {
	if e.cacheDisk != nil {
		e.cacheDisk.takt += dirBytes(filepath.Join(e.root, "cache"))
	}
	if e.docker != nil && e.dockerDisk != nil {
		e.dockerDisk.takt += e.docker.TaktBytes(ctx)
	}
	if e.vmImages != nil {
		for _, it := range e.vmImages(e, ctx) {
			if it.disk != nil {
				it.disk.takt += it.bytes
			}
		}
	}
}

// tidyDisks runs one pass over this machine (and a Mac's Linux VM), one at
// a time across processes.
func tidyDisks(ctx context.Context, log io.Writer, measure bool) tidyReport {
	root := cacheRoot()
	if err := os.MkdirAll(root, 0o755); err != nil {
		return tidyReport{}
	}
	unlock := lockFile(filepath.Join(root, ".evict.lock"))
	defer unlock()
	rep := runTidy(ctx, newTidyEnv(ctx, root, measure).steps(), log)
	if runtime.GOOS == "darwin" {
		rep.merge(tidyInLinuxVM(ctx, log))
	}
	return rep
}

// keepDisksTidy runs a pass every DiskTidyEvery, the first a few minutes
// after the worker starts.
func keepDisksTidy(ctx context.Context) {
	wait := 5 * time.Minute
	for {
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
		wait = DiskTidyEvery
		pctx, cancel := context.WithTimeout(ctx, 50*time.Minute)
		rep := tidyDisks(pctx, os.Stderr, true)
		cancel()
		reportTidy(ctx, tidyMachineName(), rep)
	}
}

// KeepDisksTidy is keepDisksTidy for the coordinator's own machine, which
// runs no worker service.
func KeepDisksTidy(ctx context.Context) { keepDisksTidy(ctx) }

// tidyBeforeJob runs a pass before a job builds or starts when a disk it
// writes to has less than keepFreePercent free.
func tidyBeforeJob(out io.Writer) {
	root := cacheRoot()
	_ = os.MkdirAll(root, 0o755)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	short := false
	if free, size, _, ok := statDisk(root); ok && free*100 < size*keepFreePercent {
		short = true
	}
	if runtime.GOOS == "linux" && !short {
		if dir, err := docker(ctx, "info", "--format", "{{.DockerRootDir}}"); err == nil {
			if free, size, _, ok := statDisk(strings.TrimSpace(dir)); ok && free*100 < size*keepFreePercent {
				short = true
			}
		}
	}
	if !short {
		return
	}
	rep := tidyDisks(ctx, out, false)
	reportTidy(ctx, tidyMachineName(), rep)
}

// runTidyDiskCLI is `takt worker tidy-disk`: one pass, then what it freed
// as JSON on stdout. The Mac runs it in its Linux VM.
func runTidyDiskCLI() int {
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Minute)
	defer cancel()
	rep := tidyDisks(ctx, os.Stderr, true)
	if rep.total() > 0 && runtime.GOOS == "linux" {
		// Hand freed blocks back to the disk image (the Mac's, in its VM).
		_ = exec.CommandContext(ctx, "sudo", "-n", "fstrim", "-a").Run()
	}
	b, _ := json.Marshal(rep)
	fmt.Println(string(b))
	return 0
}
