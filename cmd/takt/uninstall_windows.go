//go:build windows

package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"

	"takt.now/takt/internal/install"
)

// removeFromUserPath takes dir out of the person's PATH in the registry,
// keeping its kind (%VARS% stay unexpanded), and tells Windows the
// environment changed, as install.ps1 put it there.
func removeFromUserPath(dir string) {
	k, err := registry.OpenKey(registry.CURRENT_USER, "Environment", registry.QUERY_VALUE|registry.SET_VALUE)
	if err != nil {
		return
	}
	defer k.Close()
	p, kind, err := k.GetStringValue("Path")
	if err != nil {
		return
	}
	var keep []string
	for _, e := range strings.Split(p, ";") {
		if e != "" && !strings.EqualFold(strings.TrimRight(e, `\`), strings.TrimRight(dir, `\`)) {
			keep = append(keep, e)
		}
	}
	if next := strings.Join(keep, ";"); next != p {
		if kind == registry.EXPAND_SZ {
			_ = k.SetExpandStringValue("Path", next)
		} else {
			_ = k.SetStringValue("Path", next)
		}
		// WM_SETTINGCHANGE "Environment", as .NET's SetEnvironmentVariable
		// sends it, so new windows read the PATH again.
		env, _ := windows.UTF16PtrFromString("Environment")
		var res uintptr
		_, _, _ = windows.NewLazySystemDLL("user32.dll").NewProc("SendMessageTimeoutW").Call(0xffff, 0x001A, 0, uintptr(unsafe.Pointer(env)), 0x0002, 5000, uintptr(unsafe.Pointer(&res)))
	}
}

// runWindowsSystemUninstall runs script (install.WindowsSystemUninstallScript)
// as an administrator: here when this takt is elevated already, else
// through one User Account Control prompt, said beforehand, as the
// installer does. Its output is this command's. When the script moved
// this takt.exe to spareTo (it was the install's own), a process of its
// own deletes it once this one ends.
func runWindowsSystemUninstall(script, spareTo string) error {
	dir, err := os.MkdirTemp("", "takt-uninstall-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	path := filepath.Join(dir, "uninstall.ps1")
	// With a byte order mark, as Windows PowerShell reads a script without
	// one in the system's code page.
	if err := os.WriteFile(path, append([]byte("\xef\xbb\xbf"), script...), 0o600); err != nil {
		return err
	}
	var cmd *exec.Cmd
	if windows.GetCurrentProcessToken().IsElevated() {
		cmd = exec.Command("powershell.exe", "-NoProfile", "-ExecutionPolicy", "Bypass", "-File", path)
	} else {
		elevate := filepath.Join(dir, "elevate.ps1")
		run := "& '" + strings.ReplaceAll(path, "'", "''") + "'"
		if err := os.WriteFile(elevate, []byte(install.WindowsElevated(run, "remove Takt from this machine", "Run takt uninstall to try again.")), 0o600); err != nil {
			return err
		}
		cmd = exec.Command("powershell.exe", "-NoProfile", "-ExecutionPolicy", "Bypass", "-File", elevate)
	}
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	runErr := cmd.Run()
	if _, err := os.Stat(spareTo); err == nil {
		del := exec.Command("powershell.exe", "-NoProfile", "-NonInteractive", "-Command",
			"Start-Sleep -Seconds 3; Remove-Item -Force -LiteralPath '"+strings.ReplaceAll(spareTo, "'", "''")+"' -ErrorAction SilentlyContinue")
		del.SysProcAttr = &syscall.SysProcAttr{CreationFlags: 0x00000200 | 0x08000000} // a process group of its own, no window
		if err := del.Start(); err == nil {
			_ = del.Process.Release()
		}
	}
	if runErr != nil {
		return fmt.Errorf("the administrator step failed: %v", runErr)
	}
	return nil
}
