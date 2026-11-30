package worker

import (
	"bytes"
	"debug/pe"
	"encoding/binary"
	"encoding/xml"
	"strings"
	"testing"
	"unicode/utf16"
)

// minimalPE is the smallest PE32+ file debug/pe reads: a DOS header
// pointing at the PE header, a file header and an optional header with
// subsystem, and no sections.
func minimalPE(t *testing.T, subsystem uint16) []byte {
	t.Helper()
	var b bytes.Buffer
	dos := make([]byte, 0x40)
	copy(dos, "MZ")
	binary.LittleEndian.PutUint32(dos[0x3C:], 0x40)
	b.Write(dos)
	b.WriteString("PE\x00\x00")
	oh := pe.OptionalHeader64{Magic: 0x20b, Subsystem: subsystem, NumberOfRvaAndSizes: 16}
	fh := pe.FileHeader{Machine: pe.IMAGE_FILE_MACHINE_AMD64, SizeOfOptionalHeader: uint16(binary.Size(oh))}
	if err := binary.Write(&b, binary.LittleEndian, fh); err != nil {
		t.Fatal(err)
	}
	if err := binary.Write(&b, binary.LittleEndian, oh); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// The worker service runs a windowed copy of takt.exe, so Windows opens no
// console window for it at logon; nothing but the subsystem changes.
func TestWindowedCopyMarksTheProgramWindowed(t *testing.T) {
	exe := minimalPE(t, pe.IMAGE_SUBSYSTEM_WINDOWS_CUI)
	gui, err := windowedCopy(exe)
	if err != nil {
		t.Fatal(err)
	}
	f, err := pe.NewFile(bytes.NewReader(gui))
	if err != nil {
		t.Fatal(err)
	}
	if s := f.OptionalHeader.(*pe.OptionalHeader64).Subsystem; s != pe.IMAGE_SUBSYSTEM_WINDOWS_GUI {
		t.Fatalf("subsystem %d", s)
	}
	diff := 0
	for i := range exe {
		if exe[i] != gui[i] {
			diff++
		}
	}
	if diff != 1 || len(gui) != len(exe) {
		t.Fatalf("%d bytes changed", diff)
	}
	if orig, _ := pe.NewFile(bytes.NewReader(exe)); orig.OptionalHeader.(*pe.OptionalHeader64).Subsystem != pe.IMAGE_SUBSYSTEM_WINDOWS_CUI {
		t.Fatal("changed the original")
	}
	if _, err := windowedCopy([]byte("#!/bin/sh\n")); err == nil {
		t.Fatal("took a script for a Windows program")
	}
	if _, err := windowedCopy(minimalPE(t, 1)); err == nil { // a driver
		t.Fatal("took a driver for a program")
	}
}

// The task starts the worker at the person's logon, as them with their
// normal rights, on battery too, with no time limit, and again on failure.
func TestWinTaskXML(t *testing.T) {
	x := winTaskXML(`C:\Users\a&b\AppData\Local\takt\bin\takt-worker.exe`, `C:\Users\a&b\AppData\Local\takt\bin`, `PC\a&b`)
	var task struct {
		Triggers struct {
			LogonTrigger struct{ UserId string }
		}
		Principals struct {
			Principal struct{ UserId, LogonType, RunLevel string }
		}
		Settings struct {
			DisallowStartIfOnBatteries, StopIfGoingOnBatteries, ExecutionTimeLimit string
			RestartOnFailure                                                       struct{ Count int }
		}
		Actions struct {
			Exec struct{ Command, Arguments string }
		}
	}
	// encoding/xml reads UTF-8; the file schtasks gets says UTF-16 and is.
	if err := xml.Unmarshal([]byte(strings.Replace(x, `encoding="UTF-16"`, `encoding="UTF-8"`, 1)), &task); err != nil {
		t.Fatal(err)
	}
	if task.Triggers.LogonTrigger.UserId != `PC\a&b` || task.Principals.Principal.UserId != `PC\a&b` {
		t.Fatalf("%+v", task)
	}
	if task.Principals.Principal.LogonType != "InteractiveToken" || task.Principals.Principal.RunLevel != "LeastPrivilege" {
		t.Fatalf("%+v", task.Principals)
	}
	if task.Settings.DisallowStartIfOnBatteries != "false" || task.Settings.StopIfGoingOnBatteries != "false" || task.Settings.ExecutionTimeLimit != "PT0S" || task.Settings.RestartOnFailure.Count == 0 {
		t.Fatalf("%+v", task.Settings)
	}
	if task.Actions.Exec.Command != `C:\Users\a&b\AppData\Local\takt\bin\takt-worker.exe` || task.Actions.Exec.Arguments != "worker supervise" {
		t.Fatalf("%+v", task.Actions)
	}

	b := utf16File("<a/>")
	if !bytes.HasPrefix(b, []byte{0xFF, 0xFE}) || len(b) != 2+2*4 {
		t.Fatalf("%x", b)
	}
	u := make([]uint16, (len(b)-2)/2)
	for i := range u {
		u[i] = binary.LittleEndian.Uint16(b[2+2*i:])
	}
	if string(utf16.Decode(u)) != "<a/>" {
		t.Fatal("not UTF-16LE")
	}
}

// Windows lists every display adapter; Takt offers the real cards, and
// leaves NVIDIA ones to nvidia-smi when it answers.
func TestWMIGPUs(t *testing.T) {
	out := "AMD Radeon(TM) 890M Graphics|PCI\\VEN_1002&DEV_150E&SUBSYS_1DF31043&REV_C1\\4&35FE04F8&0&0041|536870912\r\n" +
		"NVIDIA GeForce RTX 4070|PCI\\VEN_10DE&DEV_2786&SUBSYS_00000000&REV_A1\\4&1|4293918720\r\n" +
		"Microsoft Basic Display Adapter|ROOT\\BASICDISPLAY\\0000|\r\n" +
		"Intel(R) Arc(TM) A770 Graphics|PCI\\VEN_8086&DEV_56A0&SUBSYS_00000000&REV_08\\6&1|4293918720\r\n\r\n"
	rows := parseWMICards(out)
	if len(rows) != 4 {
		t.Fatalf("%+v", rows)
	}
	gpus := wmiHostGPUs(rows, false)
	if len(gpus) != 3 || gpus[0].Vendor != "amd" || !gpus[0].Shared || gpus[1].Vendor != "nvidia" || gpus[2].Vendor != "intel" || gpus[2].Shared {
		t.Fatalf("%+v", gpus)
	}
	if gpus := wmiHostGPUs(rows, true); len(gpus) != 2 || gpus[0].Vendor != "amd" || gpus[1].Vendor != "intel" {
		t.Fatalf("with nvidia-smi: %+v", gpus)
	}
}
