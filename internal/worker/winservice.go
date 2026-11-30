package worker

import (
	"bytes"
	"debug/pe"
	"encoding/binary"
	"encoding/xml"
	"errors"
	"fmt"
	"unicode/utf16"
)

// A Windows machine's worker service is a per-user Scheduled Task, so
// joining needs no administrator: it starts at the person's logon (and at
// once when joining), runs as them with their normal rights, on battery
// too, for as long as it likes, and Task Scheduler starts it again if it
// fails. The task runs takt-worker.exe, which is takt.exe marked as a
// windowed program (windowedCopy): a console program started at logon
// opens a console window (in Windows Terminal, on Windows 11), and the
// worker must run unseen. That copy only supervises: it runs `takt.exe
// worker serve` with no window and starts it again whenever it exits (an
// update, a lost link), until the machine is removed from Takt.

// winTaskName is the worker's Scheduled Task.
const winTaskName = "takt-worker"

// winServiceExe is the windowed copy of takt.exe the task runs.
const winServiceExe = "takt-worker.exe"

// winTaskXML is the worker's Scheduled Task for user (DOMAIN\name),
// running exe (the windowed copy) in dir.
func winTaskXML(exe, dir, user string) string {
	esc := func(s string) string {
		var b bytes.Buffer
		_ = xml.EscapeText(&b, []byte(s))
		return b.String()
	}
	return fmt.Sprintf(`<?xml version="1.0" encoding="UTF-16"?>
<Task version="1.2" xmlns="http://schemas.microsoft.com/windows/2004/02/mit/task">
  <RegistrationInfo>
    <Description>Takt worker: runs the jobs the coordinator sends. takt remove on the coordinator removes it.</Description>
  </RegistrationInfo>
  <Triggers>
    <LogonTrigger>
      <Enabled>true</Enabled>
      <UserId>%[3]s</UserId>
    </LogonTrigger>
  </Triggers>
  <Principals>
    <Principal id="Author">
      <UserId>%[3]s</UserId>
      <LogonType>InteractiveToken</LogonType>
      <RunLevel>LeastPrivilege</RunLevel>
    </Principal>
  </Principals>
  <Settings>
    <MultipleInstancesPolicy>IgnoreNew</MultipleInstancesPolicy>
    <DisallowStartIfOnBatteries>false</DisallowStartIfOnBatteries>
    <StopIfGoingOnBatteries>false</StopIfGoingOnBatteries>
    <AllowHardTerminate>true</AllowHardTerminate>
    <StartWhenAvailable>true</StartWhenAvailable>
    <RunOnlyIfNetworkAvailable>false</RunOnlyIfNetworkAvailable>
    <IdleSettings>
      <StopOnIdleEnd>false</StopOnIdleEnd>
      <RestartOnIdle>false</RestartOnIdle>
    </IdleSettings>
    <AllowStartOnDemand>true</AllowStartOnDemand>
    <Enabled>true</Enabled>
    <Hidden>false</Hidden>
    <RunOnlyIfIdle>false</RunOnlyIfIdle>
    <WakeToRun>false</WakeToRun>
    <ExecutionTimeLimit>PT0S</ExecutionTimeLimit>
    <Priority>7</Priority>
    <RestartOnFailure>
      <Interval>PT1M</Interval>
      <Count>999</Count>
    </RestartOnFailure>
  </Settings>
  <Actions Context="Author">
    <Exec>
      <Command>%[1]s</Command>
      <Arguments>worker supervise</Arguments>
      <WorkingDirectory>%[2]s</WorkingDirectory>
    </Exec>
  </Actions>
</Task>
`, esc(exe), esc(dir), esc(user))
}

// utf16File encodes s as UTF-16LE with a byte-order mark, as schtasks
// reads a task's XML.
func utf16File(s string) []byte {
	u := utf16.Encode([]rune(s))
	out := make([]byte, 2, 2+2*len(u))
	out[0], out[1] = 0xFF, 0xFE
	for _, c := range u {
		out = binary.LittleEndian.AppendUint16(out, c)
	}
	return out
}

// windowedCopy returns the Windows executable exe marked as a windowed
// (GUI) program instead of a console one: Windows starts it with no
// console window. Nothing else in the file changes.
func windowedCopy(exe []byte) ([]byte, error) {
	f, err := pe.NewFile(bytes.NewReader(exe))
	if err != nil {
		return nil, fmt.Errorf("not a Windows program: %w", err)
	}
	defer f.Close()
	switch f.OptionalHeader.(type) {
	case *pe.OptionalHeader32, *pe.OptionalHeader64:
	default:
		return nil, errors.New("not a Windows program: no optional header")
	}
	if len(exe) < 0x40 {
		return nil, errors.New("not a Windows program")
	}
	// The PE header starts at e_lfanew; Subsystem is 68 bytes into the
	// optional header, after the signature (4) and the file header (20),
	// in both PE32 and PE32+.
	off := int(binary.LittleEndian.Uint32(exe[0x3C:])) + 4 + 20 + 68
	if off+2 > len(exe) {
		return nil, errors.New("not a Windows program: header out of range")
	}
	out := bytes.Clone(exe)
	switch binary.LittleEndian.Uint16(out[off:]) {
	case pe.IMAGE_SUBSYSTEM_WINDOWS_CUI, pe.IMAGE_SUBSYSTEM_WINDOWS_GUI:
		binary.LittleEndian.PutUint16(out[off:], pe.IMAGE_SUBSYSTEM_WINDOWS_GUI)
	default:
		return nil, errors.New("not a Windows console or windowed program")
	}
	return out, nil
}
