package sysinstall

import (
	"fmt"
	"html"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"takt.now/takt/internal/paths"
)

// The LaunchDaemons on macOS. launchd starts them at boot, before anyone
// logs in, as Takt's account. With FileVault on, a Mac boots only once its
// disk is unlocked at the screen; after that nothing waits for a login.

const (
	// WorkerLabel and CoordinatorLabel are the daemons' launchd labels,
	// the same as the per-user LaunchAgents' had.
	WorkerLabel      = "now.takt.worker"
	CoordinatorLabel = "now.takt.coordinator"
)

// DaemonPlistPath is where the daemon labelled label is installed.
func DaemonPlistPath(label string) string {
	return filepath.Join("/Library/LaunchDaemons", label+".plist")
}

// DaemonPlist is a LaunchDaemon that runs Takt's program with args as
// sys.Account. The worker's is kept alive only while it has joined (its
// worker.json exists): removed from its coordinator, it stops for good, and
// a join starts it again. The coordinator's is kept alive always.
func DaemonPlist(sys paths.System, label string, args []string) string {
	x := html.EscapeString
	var prog strings.Builder
	for _, a := range append([]string{filepath.Join(sys.Bin, "takt")}, args...) {
		fmt.Fprintf(&prog, "<string>%s</string>", x(a))
	}
	keepAlive := "<true/>"
	logName := "coordinator.log"
	what := "Takt's coordinator: it holds the fleet's queue and decides where each job runs."
	if label == WorkerLabel {
		keepAlive = fmt.Sprintf("<dict><key>PathState</key><dict><key>%s</key><true/></dict></dict>", x(filepath.Join(sys.State, "worker.json")))
		logName = "worker.log"
		what = "Takt's worker: it runs the jobs the coordinator sends this Mac. launchd keeps it running while this Mac is in a fleet (its worker.json is there)."
	}
	logPath := filepath.Join(sys.State, logName)
	about := fmt.Sprintf("%s\n     Written by Takt's installer. takt uninstall removes it, and installing\n     Takt again writes it anew.\n     Its log: %s\n     More: %s", what, logPath, paths.ServiceDocs)
	path := strings.Join([]string{filepath.Join(sys.Home, ".local", "bin"), "/opt/homebrew/bin", "/usr/local/bin", "/usr/bin", "/bin", "/usr/sbin", "/sbin"}, ":")
	return fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<!-- %[8]s -->
<plist version="1.0">
<dict>
  <key>Label</key><string>%[1]s</string>
  <key>ProgramArguments</key><array>%[2]s</array>
  <key>UserName</key><string>%[3]s</string>
  <key>GroupName</key><string>%[3]s</string>
  <key>InitGroups</key><true/>
  <key>RunAtLoad</key><true/>
  <key>KeepAlive</key>%[4]s
  <key>ThrottleInterval</key><integer>5</integer>
  <key>ProcessType</key><string>Standard</string>
  <key>WorkingDirectory</key><string>%[5]s</string>
  <key>EnvironmentVariables</key><dict><key>HOME</key><string>%[5]s</string><key>PATH</key><string>%[6]s</string></dict>
  <key>StandardOutPath</key><string>%[7]s</string>
  <key>StandardErrorPath</key><string>%[7]s</string>
</dict>
</plist>
`, x(label), prog.String(), x(sys.Account), keepAlive, x(sys.Home), x(path), x(logPath), strings.ReplaceAll(x(about), "--", "- -"))
}

// freeID is the first id in [lo, hi] that neither users nor groups use.
func freeID(usedUIDs, usedGIDs map[int]bool, lo, hi int) (int, bool) {
	for id := lo; id <= hi; id++ {
		if !usedUIDs[id] && !usedGIDs[id] {
			return id, true
		}
	}
	return 0, false
}

// parseDsclIDs reads `dscl . -list /Users UniqueID` (or /Groups
// PrimaryGroupID): a name and a number per line.
func parseDsclIDs(out string) map[int]bool {
	ids := map[int]bool{}
	for _, line := range strings.Split(out, "\n") {
		f := strings.Fields(line)
		if len(f) < 2 {
			continue
		}
		var n int
		if _, err := fmt.Sscanf(f[len(f)-1], "%d", &n); err == nil {
			ids[n] = true
		}
	}
	return ids
}

// rebaseSymlinks points the absolute symlinks under root that pointed
// under oldPrefix at newPrefix instead (Tart links image tags to their
// digests by absolute path, which a move breaks).
func rebaseSymlinks(root, oldPrefix, newPrefix string) error {
	oldPrefix = strings.TrimRight(oldPrefix, "/") + "/"
	return filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.Type()&fs.ModeSymlink == 0 {
			return nil
		}
		t, err := os.Readlink(p)
		if err != nil || !strings.HasPrefix(t, oldPrefix) {
			return nil
		}
		if err := os.Remove(p); err != nil {
			return err
		}
		return os.Symlink(filepath.Join(newPrefix, strings.TrimPrefix(t, oldPrefix)), p)
	})
}
