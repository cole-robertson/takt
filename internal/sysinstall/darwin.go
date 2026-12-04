//go:build darwin

package sysinstall

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"takt.now/takt/internal/paths"
)

const (
	sudoersPath = "/etc/sudoers.d/takt"
	cliLink     = "/usr/local/bin/takt"
	tartURL     = "https://github.com/cirruslabs/tart/releases/latest/download/tart.tar.gz"
)

// ExitRemoved: the worker daemon is kept alive only while its worker.json
// exists (DaemonPlist), so the status it exits with doesn't matter.
const ExitRemoved = 0

// Supported: every Mac has launchd.
func Supported() error { return nil }

// LookupPerson is name's home and ids, from the directory service (a
// Mac's people aren't in /etc/passwd).
func LookupPerson(name string) (home string, uid, gid int, err error) {
	u, err := exec.Command("id", "-u", name).Output()
	if err != nil {
		return "", 0, 0, fmt.Errorf("no user %s", name)
	}
	g, err := exec.Command("id", "-g", name).Output()
	if err != nil {
		return "", 0, 0, err
	}
	h, err := exec.Command("dscl", ".", "-read", "/Users/"+name, "NFSHomeDirectory").Output()
	if err != nil {
		return "", 0, 0, err
	}
	home = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(string(h)), "NFSHomeDirectory:"))
	uid, _ = strconv.Atoi(strings.TrimSpace(string(u)))
	gid, _ = strconv.Atoi(strings.TrimSpace(string(g)))
	return home, uid, gid, nil
}

// Install installs Takt for the whole Mac (as root): the hidden account,
// its folders, the program, Tart, the daemons, and the person's per-user
// install moved in. The worker daemon starts once it has joined.
func Install(o Options) (paths.System, Result, error) {
	var res Result
	if os.Geteuid() != 0 {
		return paths.System{}, res, ErrNeedAdmin
	}
	sys, had := paths.SystemInstall()
	if !had {
		sys = paths.SystemLayout("darwin")
	}
	sys.Users = addUser(sys.Users, o.person())
	cache, note, err := applyCacheOption(o.Cache, sys.Cache)
	if err != nil {
		return sys, res, err
	}
	sys.Cache = cache
	if note != "" {
		res.Notes = append(res.Notes, note)
	}
	uid, gid, err := ensureMacAccount(sys)
	if err != nil {
		return sys, res, err
	}
	if p := o.person(); p != "" {
		if err := run("dseditgroup", "-o", "edit", "-a", p, "-t", "user", sys.Account); err != nil {
			return sys, res, fmt.Errorf("adding %s to group %s: %w", p, sys.Account, err)
		}
	}
	coordinator := o.Coordinator || exists(DaemonPlistPath(CoordinatorLabel))
	if p := o.person(); p != "" {
		m, err := migrateMac(o, &sys, uid, gid)
		if err != nil {
			return sys, res, fmt.Errorf("moving %s's own Takt install: %w", p, err)
		}
		res.Migrated, res.Notes = m.moved, append(res.Notes, m.notes...)
		coordinator = coordinator || m.coordinator
	}
	if o.WorkerOnly && !o.Coordinator {
		// A worker of another machine's fleet: never a coordinator here, and
		// one an earlier move installed by mistake goes.
		coordinator = false
		if exists(DaemonPlistPath(CoordinatorLabel)) {
			_ = exec.Command("launchctl", "bootout", "system/"+CoordinatorLabel).Run()
			_ = os.Remove(DaemonPlistPath(CoordinatorLabel))
			res.Notes = append(res.Notes, "removed the coordinator's LaunchDaemon: this Mac is a worker of another machine's coordinator, and runs none of its own")
		}
	}
	for _, d := range []struct {
		path string
		mode os.FileMode
	}{
		{sys.Home, 0o711}, {sys.State, 0o711}, {sys.Cache, 0o750},
		{sys.Bin, 0o2775}, {filepath.Join(sys.Home, "builds"), 0o2775},
		{filepath.Join(sys.Home, ".local", "bin"), 0o755},
	} {
		if err := os.MkdirAll(d.path, 0o755); err != nil {
			return sys, res, err
		}
		if err := os.Chmod(d.path, d.mode); err != nil {
			return sys, res, err
		}
		if err := os.Lchown(d.path, uid, gid); err != nil {
			return sys, res, err
		}
	}
	_ = os.Lchown(filepath.Join(sys.Home, ".local"), uid, gid)
	prog := filepath.Join(sys.Bin, "takt")
	if err := installProgram(o.Exe, prog, uid, gid); err != nil {
		return sys, res, fmt.Errorf("installing %s: %w", prog, err)
	}
	if err := linkCLI(prog, cliLink); err != nil {
		res.Notes = append(res.Notes, fmt.Sprintf("couldn't link %s: %v", cliLink, err))
	}
	if p := o.person(); p != "" {
		if n := relinkPersonCLI(p); n != "" {
			res.Notes = append(res.Notes, n)
		}
	}
	if err := ensureMacTart(sys, uid, gid); err != nil {
		res.Notes = append(res.Notes, fmt.Sprintf("%v; this Mac runs no VMs until Tart is installed (run the installer again)", err))
	}
	if err := paths.WriteSystem(sys); err != nil {
		return sys, res, err
	}
	if err := writeSudoers(sys); err != nil {
		res.Notes = append(res.Notes, err.Error())
	}
	res.Notes = append(res.Notes, GrantPeople(sys)...)
	// So Takt can sleep it when idle and wake it for work, once someone
	// turns auto-sleep on; never the coordinator's machine (power_darwin.go).
	if !coordinator {
		changed, notes := applyPower(sys)
		if len(changed) > 0 {
			o.printf("turned on %s, so Takt can wake this Mac over the network (auto-sleep stays off until you turn it on)", strings.Join(changed, ", "))
		}
		res.Notes = append(res.Notes, notes...)
	}
	// Before the services start: the jobs that ran during the move are
	// requeued or marked, never followed into the person's home.
	if err := RecordMovedJobs(sys, o.Moved, o.MovedKeys); err != nil {
		res.Notes = append(res.Notes, "couldn't record the jobs that ran during the move: "+err.Error())
	}
	if out, err := exec.Command("fdesetup", "isactive").Output(); err == nil && strings.TrimSpace(string(out)) == "true" {
		res.Notes = append(res.Notes, "FileVault is on: after a restart Takt starts once someone unlocks the disk at the Mac's screen (no login needed); before a planned restart, sudo fdesetup authrestart unlocks it once by itself")
	}
	daemons := map[string][]string{WorkerLabel: {"worker", "serve"}}
	if coordinator {
		daemons[CoordinatorLabel] = []string{"serve"}
	}
	for label, args := range daemons {
		if err := os.WriteFile(DaemonPlistPath(label), []byte(DaemonPlist(sys, label, args)), 0o644); err != nil {
			return sys, res, err
		}
		_ = os.Chown(DaemonPlistPath(label), 0, 0)
	}
	if coordinator {
		if err := bootstrap(CoordinatorLabel); err != nil {
			return sys, res, err
		}
	}
	if exists(filepath.Join(sys.State, "worker.json")) {
		if err := StartWorker(); err != nil {
			return sys, res, err
		}
	}
	return sys, res, nil
}

// bootstrap loads the daemon label (again, so a new plist or program
// takes effect) and starts it.
func bootstrap(label string) error {
	_ = exec.Command("launchctl", "bootout", "system/"+label).Run()
	// bootout returns before the job is gone; bootstrap refuses meanwhile.
	var last error
	for i := 0; i < 50; i++ {
		out, err := exec.Command("launchctl", "bootstrap", "system", DaemonPlistPath(label)).CombinedOutput()
		if err == nil {
			return nil
		}
		last = fmt.Errorf("launchctl bootstrap system %s: %v: %s", DaemonPlistPath(label), err, strings.TrimSpace(string(out)))
		time.Sleep(200 * time.Millisecond)
	}
	return last
}

// StartWorker (re)starts the worker daemon.
func StartWorker() error { return bootstrap(WorkerLabel) }

// Own gives path to the account.
func Own(sys paths.System, path string) error {
	uid, gid, err := macIDs(sys.Account)
	if err != nil {
		return err
	}
	return os.Lchown(path, uid, gid)
}

// AddUser makes name one of Takt's people here.
func AddUser(name string) error {
	if os.Geteuid() != 0 {
		return ErrNeedAdmin
	}
	sys, ok := paths.SystemInstall()
	if !ok {
		return errors.New("Takt isn't installed for the whole machine here")
	}
	if _, _, _, err := LookupPerson(name); err != nil {
		return err
	}
	if err := run("dseditgroup", "-o", "edit", "-a", name, "-t", "user", sys.Account); err != nil {
		return err
	}
	sys.Users = addUser(sys.Users, name)
	if err := paths.WriteSystem(sys); err != nil {
		return err
	}
	for _, n := range GrantPeople(sys) {
		fmt.Fprintln(os.Stderr, "takt: note: "+n)
	}
	return writeSudoers(sys)
}

// GrantPeople gives each of Takt's people, by name, what group takt gives
// them from their next login, in the sessions they have now: they write
// the programs and the builds folder, inherited by what is made there, and
// read the worker's config. Restarting the daemons stays an
// administrator's (launchctl has no rule like polkit's).
func GrantPeople(sys paths.System) (notes []string) {
	for _, u := range sys.Users {
		if !validName(u) || u == "root" {
			continue
		}
		for _, args := range macACLArgs(sys, u) {
			if !exists(args[len(args)-1]) {
				continue
			}
			if out, err := exec.Command("chmod", args...).CombinedOutput(); err != nil {
				notes = append(notes, fmt.Sprintf("couldn't give %s access to %s (%s): from their next login, group %s does", u, args[len(args)-1], strings.TrimSpace(string(out)), sys.Account))
			}
		}
	}
	return notes
}

// macACLArgs are chmod's arguments for person u (macOS ACL entries).
func macACLArgs(sys paths.System, u string) [][]string {
	write := "user:" + u + " allow list,add_file,search,add_subdirectory,delete_child,readattr,writeattr,readextattr,writeextattr,readsecurity,read,write,append,execute,delete,file_inherit,directory_inherit"
	var out [][]string
	for _, d := range []string{sys.Bin, filepath.Join(sys.Home, "builds")} {
		out = append(out, []string{"-R", "+a", write, d})
	}
	out = append(out, []string{"+a", "user:" + u + " allow read", filepath.Join(sys.State, "worker.json")})
	// The services' logs, theirs to read without sudo (and the jobs' logs
	// the coordinator keeps, those made later too); nothing else in the state.
	for _, f := range []string{"worker.log", "coordinator.log"} {
		out = append(out, []string{"+a", "user:" + u + " allow read,readattr,readextattr,readsecurity", filepath.Join(sys.State, f)})
	}
	return append(out, []string{"-R", "+a", "user:" + u + " allow list,search,read,readattr,readextattr,readsecurity,file_inherit,directory_inherit", filepath.Join(sys.State, "logs")})
}

// Uninstall removes the system install: daemons, rules, folders, the
// program, Takt's Tart and VMs, and the account unless keepAccount.
func Uninstall(keepAccount bool, out func(string)) error {
	if os.Geteuid() != 0 {
		return ErrNeedAdmin
	}
	sys, ok := paths.SystemInstall()
	if !ok {
		return errors.New("Takt isn't installed for the whole machine here")
	}
	for _, label := range []string{WorkerLabel, CoordinatorLabel} {
		_ = exec.Command("launchctl", "bootout", "system/"+label).Run()
		if err := os.Remove(DaemonPlistPath(label)); err == nil {
			out("removed " + DaemonPlistPath(label))
		}
	}
	// Its VMs stop with it (the Linux VM runs on its own session).
	if tart := filepath.Join(sys.Home, ".local", "bin", "tart"); exists(tart) {
		_ = exec.Command("sudo", "-n", "-u", sys.Account, "-H", tart, "stop", "takt-linux").Run()
	}
	if uid, _, err := macIDs(sys.Account); err == nil {
		// What else runs as the account (a job's runner, a VM) ends: by
		// its uid, never by a name pattern.
		_ = exec.Command("pkill", "-KILL", "-U", strconv.Itoa(uid)).Run()
	}
	if err := os.Remove(sudoersPath); err == nil {
		out("removed " + sudoersPath)
	}
	revertPower(sys, out) // before its record in the state goes
	removeTree := func(p string) {
		if p == "" || !exists(p) {
			return
		}
		if err := os.RemoveAll(p); err != nil {
			out(fmt.Sprintf("couldn't remove %s: %v", p, err))
			return
		}
		out("removed " + p)
	}
	if target, err := os.Readlink(cliLink); err == nil && strings.HasPrefix(target, sys.Bin) {
		removeTree(cliLink)
	}
	for _, p := range sys.Users {
		if home, _, _, err := LookupPerson(p); err == nil {
			l := filepath.Join(home, ".local", "bin", "takt")
			if target, err := os.Readlink(l); err == nil && (target == cliLink || strings.HasPrefix(target, sys.Bin)) {
				removeTree(l)
			}
		}
	}
	removeTree(sys.Bin)
	if strings.Contains(filepath.Base(sys.Cache), "takt") {
		removeTree(sys.Cache)
	} else {
		out(sys.Cache + " stays: it was Takt's cache on another disk; remove what Takt put there yourself")
	}
	removeTree(sys.State)
	removeTree(sys.Home)
	if !keepAccount {
		_ = run("dscl", ".", "-delete", "/Users/"+sys.Account)
		_ = run("dscl", ".", "-delete", "/Groups/"+sys.Account)
		if _, _, err := macIDs(sys.Account); err == nil {
			out("the account " + sys.Account + " stays (dscl refused): sudo dscl . -delete /Users/" + sys.Account)
		} else {
			out("removed the account " + sys.Account)
		}
	}
	removeTree(filepath.Dir(paths.SystemMarker()))
	return nil
}

func run(name string, args ...string) error {
	out, err := exec.Command(name, args...).CombinedOutput()
	if err != nil {
		return fmt.Errorf("%s %s: %v: %s", name, strings.Join(args, " "), err, strings.TrimSpace(string(out)))
	}
	return nil
}

func macIDs(name string) (int, int, error) {
	u, err := exec.Command("id", "-u", name).Output()
	if err != nil {
		return 0, 0, err
	}
	g, err := exec.Command("id", "-g", name).Output()
	if err != nil {
		return 0, 0, err
	}
	uid, _ := strconv.Atoi(strings.TrimSpace(string(u)))
	gid, _ := strconv.Atoi(strings.TrimSpace(string(g)))
	return uid, gid, nil
}

// ensureMacAccount makes the hidden role account and its group, with a
// free id in 200-400 (below the ids people get), no password and no shell.
func ensureMacAccount(sys paths.System) (int, int, error) {
	if uid, gid, err := macIDs(sys.Account); err == nil {
		return uid, gid, nil
	}
	users, err := exec.Command("dscl", ".", "-list", "/Users", "UniqueID").Output()
	if err != nil {
		return 0, 0, fmt.Errorf("dscl: %w", err)
	}
	groups, err := exec.Command("dscl", ".", "-list", "/Groups", "PrimaryGroupID").Output()
	if err != nil {
		return 0, 0, fmt.Errorf("dscl: %w", err)
	}
	id, ok := freeID(parseDsclIDs(string(users)), parseDsclIDs(string(groups)), 200, 400)
	if !ok {
		return 0, 0, errors.New("no free user and group id between 200 and 400 for Takt's account")
	}
	ids := strconv.Itoa(id)
	g := "/Groups/" + sys.Account
	u := "/Users/" + sys.Account
	for _, args := range [][]string{
		{".", "-create", g},
		{".", "-create", g, "PrimaryGroupID", ids},
		{".", "-create", g, "RealName", "Takt"},
		{".", "-create", g, "Password", "*"},
		{".", "-create", u},
		{".", "-create", u, "UniqueID", ids},
		{".", "-create", u, "PrimaryGroupID", ids},
		{".", "-create", u, "UserShell", "/usr/bin/false"},
		{".", "-create", u, "NFSHomeDirectory", sys.Home},
		{".", "-create", u, "RealName", "Takt jobs"},
		{".", "-create", u, "Password", "*"},
		{".", "-create", u, "IsHidden", "1"},
	} {
		if err := run("dscl", args...); err != nil {
			return 0, 0, err
		}
	}
	return id, id, nil
}

// ensureMacTart installs Tart for the account, into its programs folder,
// linked from its ~/.local/bin, unless the Mac has one everyone can run.
func ensureMacTart(sys paths.System, uid, gid int) error {
	link := filepath.Join(sys.Home, ".local", "bin", "tart")
	for _, p := range []string{link, "/opt/homebrew/bin/tart", "/usr/local/bin/tart"} {
		if exists(p) {
			return nil
		}
	}
	tmp, err := os.MkdirTemp("", "takt-tart")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	if err := run("curl", "-fsSL", "-o", filepath.Join(tmp, "tart.tar.gz"), tartURL); err != nil {
		return fmt.Errorf("downloading Tart: %w", err)
	}
	app := filepath.Join(sys.Bin, "tart.app")
	_ = os.RemoveAll(app)
	if err := run("tar", "-xzf", filepath.Join(tmp, "tart.tar.gz"), "-C", sys.Bin); err != nil {
		return fmt.Errorf("unpacking Tart: %w", err)
	}
	if err := chownTree(app, uid, gid); err != nil {
		return err
	}
	_ = os.Remove(link)
	if err := os.Symlink(filepath.Join(app, "Contents", "MacOS", "tart"), link); err != nil {
		return err
	}
	return os.Lchown(link, uid, gid)
}

func linkCLI(prog, link string) error {
	if st, err := os.Lstat(link); err == nil && st.Mode().IsRegular() {
		if err := os.Remove(link); err != nil {
			return err
		}
	}
	_ = os.MkdirAll(filepath.Dir(link), 0o755)
	tmp := link + ".new"
	_ = os.Remove(tmp)
	if err := os.Symlink(prog, tmp); err != nil {
		return err
	}
	return os.Rename(tmp, link)
}

func relinkPersonCLI(person string) string {
	home, uid, gid, err := LookupPerson(person)
	if err != nil {
		return ""
	}
	l := filepath.Join(home, ".local", "bin", "takt")
	st, err := os.Lstat(l)
	if err != nil {
		return ""
	}
	if st.Mode()&os.ModeSymlink != 0 {
		if t, _ := os.Readlink(l); t == cliLink {
			return ""
		}
	}
	if err := os.Remove(l); err != nil {
		return fmt.Sprintf("couldn't replace %s (an old takt that would come first on %s's PATH): %v", l, person, err)
	}
	if err := os.Symlink(cliLink, l); err != nil {
		return err.Error()
	}
	_ = os.Lchown(l, uid, gid)
	return ""
}

func writeSudoers(sys paths.System) error {
	_ = os.MkdirAll(filepath.Dir(sudoersPath), 0o755)
	tmp := sudoersPath + ".new"
	// macOS's sudo is classic sudo, which takes requiretty.
	if err := os.WriteFile(tmp, []byte(SudoersRule(sys.Account, sys.Users, true)), 0o440); err != nil {
		return err
	}
	if out, err := exec.Command("visudo", "-cf", tmp).CombinedOutput(); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("the sudo rule for --here jobs didn't check out: %s", strings.TrimSpace(string(out)))
	}
	return os.Rename(tmp, sudoersPath)
}

type migration struct {
	moved       []string
	notes       []string
	coordinator bool
}

// migrateMac stops the person's LaunchAgents and moves their state (worker
// key, token and name, the coordinator's database), caches, served builds
// and Takt's Tart images into sys.
func migrateMac(o Options, sys *paths.System, uid, gid int) (migration, error) {
	var m migration
	home, puid, _, err := LookupPerson(o.person())
	if err != nil {
		return m, err
	}
	agents := filepath.Join(home, "Library", "LaunchAgents")
	var labels []string
	var plists []map[string]string
	for _, l := range []string{WorkerLabel, CoordinatorLabel, "now.takt.linuxvm"} {
		if b, err := os.ReadFile(filepath.Join(agents, l+".plist")); err == nil {
			plists = append(plists, plistEnv(string(b)))
			labels = append(labels, l)
			if l == CoordinatorLabel {
				m.coordinator = true
			}
		}
	}
	oldState := filepath.Join(home, "Library", "Application Support", "takt")
	if legacy := filepath.Join(home, ".local", "state", "takt"); exists(legacy) && !exists(filepath.Join(oldState, "worker.key")) && !exists(filepath.Join(oldState, "takt.db")) {
		oldState = legacy
	}
	if exists(filepath.Join(oldState, "takt.db")) {
		m.coordinator = true
	}
	oldConfigs := []string{filepath.Join(home, "Library", "Application Support", "takt", "worker.json"), filepath.Join(home, ".config", "takt", "worker.json")}
	haveConfig := slices.ContainsFunc(oldConfigs, exists)
	if len(labels) == 0 && !haveConfig && !exists(filepath.Join(oldState, "worker.key")) && !m.coordinator {
		return m, nil
	}
	if exists(filepath.Join(sys.State, "worker.key")) || exists(filepath.Join(sys.State, "takt.db")) {
		m.notes = append(m.notes, fmt.Sprintf("%s's own install stays as it is: this Mac's system install already has its state (%s)", o.person(), sys.State))
		return m, nil
	}
	o.printf("moving %s's own Takt install into the system install", o.person())

	// 1. Its agents stop, and stay stopped.
	for _, l := range labels {
		_ = exec.Command("launchctl", "bootout", fmt.Sprintf("gui/%d/%s", puid, l)).Run()
		_ = exec.Command("launchctl", "bootout", fmt.Sprintf("user/%d/%s", puid, l)).Run()
		_ = os.Remove(filepath.Join(agents, l+".plist"))
	}
	StopPersonJobs(o.person(), o.StopJobs) // nothing of the per-user install watches them now
	if len(labels) > 0 {
		m.moved = append(m.moved, "stopped and removed "+o.person()+"'s LaunchAgents "+strings.Join(labels, ", "))
		time.Sleep(2 * time.Second) // their programs end
	}

	// 2. The state, with the worker's config.
	if err := os.MkdirAll(sys.State, 0o711); err != nil {
		return m, err
	}
	for _, c := range oldConfigs {
		if exists(c) && !exists(filepath.Join(sys.State, "worker.json")) {
			if err := moveInto(c, filepath.Join(sys.State, "worker.json")); err != nil {
				return m, err
			}
			m.moved = append(m.moved, c+" -> "+filepath.Join(sys.State, "worker.json"))
		}
	}
	if entries, err := os.ReadDir(oldState); err == nil {
		for _, e := range entries {
			if e.Name() == "coord.sock" || exists(filepath.Join(sys.State, e.Name())) {
				continue
			}
			if err := moveInto(filepath.Join(oldState, e.Name()), filepath.Join(sys.State, e.Name())); err != nil {
				return m, fmt.Errorf("moving %s: %w", filepath.Join(oldState, e.Name()), err)
			}
		}
		_ = os.RemoveAll(oldState)
		m.moved = append(m.moved, oldState+" -> "+sys.State)
	}
	_ = os.Chmod(filepath.Join(sys.State, "worker.json"), 0o640)

	// 3. The cache: kept where the person put it on a disk of its own
	// (TAKT_CACHE_DIR in their LaunchAgent), else a rename on the same
	// volume, else Takt rebuilds it.
	overrides := firstDirs(plists...)
	if o.Cache == "" && keepCacheInPlace(overrides["TAKT_CACHE_DIR"], home) {
		sys.Cache = overrides["TAKT_CACHE_DIR"]
		m.notes = append(m.notes, cacheNote(sys.Cache))
	} else if oldCache := filepath.Join(home, "Library", "Caches", "takt"); exists(oldCache) {
		if !isEmptyDir(sys.Cache) {
			m.notes = append(m.notes, fmt.Sprintf("%s stays where it is: %s has a cache already", oldCache, sys.Cache))
		} else {
			cache, said, err := moveCache(oldCache, sys.Cache, home, o.CopyCache, realCacheOps(o.Ask))
			if err != nil {
				return m, err
			}
			sys.Cache = cache
			m.notes = append(m.notes, said...)
		}
	}

	// 4. The builds the coordinator serves.
	if oldBuilds := filepath.Join(home, ".local", "share", "takt", "bin"); exists(oldBuilds) {
		builds := filepath.Join(sys.Home, "builds")
		if isEmptyDir(builds) {
			_ = os.Remove(builds)
			if err := moveInto(oldBuilds, builds); err != nil {
				return m, err
			}
			m.moved = append(m.moved, oldBuilds+" -> "+builds)
		}
	}

	// 5. Tart's images and Takt's VMs: the whole ~/.tart when it holds
	// nothing but Takt's, else the image cache and Takt's own VMs only.
	if oldTart := filepath.Join(home, ".tart"); exists(oldTart) {
		newTart := filepath.Join(sys.Home, ".tart")
		var parts []string
		if onlyTakts(filepath.Join(oldTart, "vms")) {
			parts = []string{""}
		} else {
			parts = []string{filepath.Join("cache", "OCIs")}
			if vms, err := os.ReadDir(filepath.Join(oldTart, "vms")); err == nil {
				for _, v := range vms {
					if strings.HasPrefix(v.Name(), "takt-") {
						parts = append(parts, filepath.Join("vms", v.Name()))
					}
				}
			}
		}
		for _, part := range parts {
			src, dst := filepath.Join(oldTart, part), filepath.Join(newTart, part)
			if !exists(src) || exists(dst) {
				continue
			}
			_ = os.MkdirAll(filepath.Dir(dst), 0o755)
			if err := os.Rename(src, dst); err != nil {
				m.notes = append(m.notes, fmt.Sprintf("%s stays (%v): Takt downloads its VM images again", src, err))
				continue
			}
			m.moved = append(m.moved, src+" -> "+dst)
		}
		if exists(newTart) {
			_ = rebaseSymlinks(newTart, oldTart, newTart)
			_ = os.MkdirAll(sys.Home, 0o711)
		}
	}

	for _, d := range []string{sys.State, sys.Cache, filepath.Join(sys.Home, "builds"), filepath.Join(sys.Home, ".tart")} {
		if exists(d) {
			if err := chownTree(d, uid, gid); err != nil {
				return m, err
			}
		}
	}
	return m, nil
}

// onlyTakts says whether every VM in dir is Takt's (named takt-*).
func onlyTakts(dir string) bool {
	vms, _ := os.ReadDir(dir)
	for _, v := range vms {
		if !strings.HasPrefix(v.Name(), "takt-") {
			return false
		}
	}
	return true
}
