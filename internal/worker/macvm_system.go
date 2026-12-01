package worker

import (
	"os"
	"runtime"

	"takt.now/takt/internal/model"
	"takt.now/takt/internal/paths"
)

// A Mac's system install runs Takt as a LaunchDaemon. Its Linux VM runs
// fine there, but macOS guests don't start: Apple's Virtualization
// framework isn't daemon-safe (it links AppKit, and a macOS guest needs a
// logged-in session's security context: an unlocked login keychain, the
// Secure Enclave), and Tart's macOS VMs fail with "is not running" or a
// security error. So on a system install a Mac offers no macOS VMs, says
// why on its card, downloads none of their images, and the coordinator
// sends it no macOS job; Linux container jobs run as before.
// TAKT_MACOS_VMS_FROM_DAEMON=1 (in the daemon's environment) tries anyway.

// macOSVMsBlockedText is the card's note.
const macOSVMsBlockedText = "don't start from Takt's system service: Apple's Virtualization framework runs macOS guests only in a logged-in session, so this Mac runs Linux container jobs only"

// macOSVMsBlockedFix is what gets them back.
const macOSVMsBlockedFix = "run sudo takt setup --user in a Terminal on this Mac's desktop: it moves Takt back to the person who logs in, keeping this machine's name, settings and caches, and macOS VMs run again"

// macOSVMsBlocked says why macOS VMs can't run here, "" when they can.
func macOSVMsBlocked() string {
	_, system := paths.SystemInstall()
	return macOSVMsBlockedOn(runtime.GOOS, system, os.Getenv("TAKT_MACOS_VMS_FROM_DAEMON"))
}

func macOSVMsBlockedOn(goos string, system bool, tryAnyway string) string {
	if goos != "darwin" || !system || tryAnyway == "1" {
		return ""
	}
	return "macOS VMs: " + macOSVMsBlockedText
}

// macOSVMsBlockedItem is the card's note when macOS VMs are wanted here but
// can't run.
func macOSVMsBlockedItem() (model.ReadyItem, bool) {
	if macOSVMsBlocked() == "" || !macOSVMsWanted() {
		return model.ReadyItem{}, false
	}
	return model.ReadyItem{What: "macOS VMs", Detail: macOSVMsBlockedText, Fix: macOSVMsBlockedFix, Info: true}, true
}
