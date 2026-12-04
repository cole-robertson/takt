package worker

import (
	"unsafe"

	"golang.org/x/sys/windows"

	"takt.now/takt/internal/model"
)

var (
	guidSleepSubgroup  = windows.GUID{Data1: 0x238C9FA8, Data2: 0x0AAD, Data3: 0x41ED, Data4: [8]byte{0x83, 0xF4, 0x97, 0xBE, 0x24, 0x2C, 0x8F, 0x20}}
	guidStandbyTimeout = windows.GUID{Data1: 0x29F6C1DB, Data2: 0x86DA, Data3: 0x48C5, Data4: [8]byte{0x9F, 0xDB, 0xF2, 0xB6, 0x7B, 0x1F, 0x44, 0xDA}}
)

// idleSleepAC is how long the active power plan lets Windows sit idle on
// mains power before it sleeps, in seconds (0: never); ok is false when
// Windows didn't say.
func idleSleepAC() (secs uint32, ok bool) {
	var scheme *windows.GUID
	if r, _, _ := procPowerGetActiveScheme.Call(0, uintptr(unsafe.Pointer(&scheme))); r != 0 || scheme == nil {
		return 0, false
	}
	defer windows.LocalFree(windows.Handle(uintptr(unsafe.Pointer(scheme))))
	r, _, _ := procPowerReadACValueIndex.Call(0, uintptr(unsafe.Pointer(scheme)),
		uintptr(unsafe.Pointer(&guidSleepSubgroup)), uintptr(unsafe.Pointer(&guidStandbyTimeout)), uintptr(unsafe.Pointer(&secs)))
	return secs, r == 0
}

// windowsIdleSleepNote is this machine's note when Windows sleeps it
// between jobs: never in a Windows job's own VM, which lives for one job.
func windowsIdleSleepNote() []model.ReadyItem {
	if !linuxVMsCapable() {
		return nil
	}
	secs, ok := idleSleepAC()
	if !ok {
		return nil
	}
	if item, ok := idleSleepNote(secs); ok {
		return []model.ReadyItem{item}
	}
	return nil
}
