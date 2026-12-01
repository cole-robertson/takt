//go:build windows

package worker

import (
	"sync"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// Performance counters read through PDH, the library perfmon and Task
// Manager use, with no administrator rights. Only raw values are read: the
// cumulative counts (bytes, 100 ns of engine time) a rate is worked out
// from against the previous probe's, so a probe never waits a second
// between two samples.

var (
	modpdh                     = windows.NewLazySystemDLL("pdh.dll")
	procPdhOpenQueryW          = modpdh.NewProc("PdhOpenQueryW")
	procPdhAddEnglishCounterW  = modpdh.NewProc("PdhAddEnglishCounterW")
	procPdhCollectQueryData    = modpdh.NewProc("PdhCollectQueryData")
	procPdhGetRawCounterArrayW = modpdh.NewProc("PdhGetRawCounterArrayW")
	procPdhCloseQuery          = modpdh.NewProc("PdhCloseQuery")
)

const pdhMoreData = 0x800007D2

// pdhRawCounter is PDH_RAW_COUNTER.
type pdhRawCounter struct {
	CStatus     uint32
	TimeStamp   windows.Filetime
	FirstValue  int64
	SecondValue int64
	MultiCount  uint32
}

// pdhRawCounterItem is PDH_RAW_COUNTER_ITEM_W.
type pdhRawCounterItem struct {
	Name     *uint16
	RawValue pdhRawCounter
}

// The counters a probe reads, by their English names (the same on every
// display language).
const (
	pdhDiskRead      = `\PhysicalDisk(_Total)\Disk Read Bytes/sec`
	pdhDiskWrite     = `\PhysicalDisk(_Total)\Disk Write Bytes/sec`
	pdhGPUEngineTime = `\GPU Engine(*)\Running Time`
	pdhGPUDedicated  = `\GPU Adapter Memory(*)\Dedicated Usage`
	pdhGPUShared     = `\GPU Adapter Memory(*)\Shared Usage`
)

var pdhProbeCounters = []string{pdhDiskRead, pdhDiskWrite, pdhGPUEngineTime, pdhGPUDedicated, pdhGPUShared}

// perfSample is one reading of pdhProbeCounters: each counter's raw value
// by instance ("_Total", or a GPU engine's). A counter Windows doesn't have
// (no GPU counters in a VM without a GPU) is missing.
type perfSample struct {
	At     time.Time
	Values map[string]map[string]uint64
}

var (
	perfMu   sync.Mutex
	perfLast *perfSample
)

// readPerf reads the probe's counters once for the GPU and telemetry steps
// of the same probe.
func readPerf() *perfSample {
	perfMu.Lock()
	defer perfMu.Unlock()
	if perfLast != nil && time.Since(perfLast.At) < 2*time.Second {
		return perfLast
	}
	perfLast = pdhRaw(pdhProbeCounters)
	return perfLast
}

func pdhRaw(paths []string) *perfSample {
	s := &perfSample{At: time.Now(), Values: map[string]map[string]uint64{}}
	var q windows.Handle
	if r, _, _ := procPdhOpenQueryW.Call(0, 0, uintptr(unsafe.Pointer(&q))); r != 0 {
		return s
	}
	defer procPdhCloseQuery.Call(uintptr(q))
	counters := map[string]windows.Handle{}
	for _, p := range paths {
		var h windows.Handle
		u, err := windows.UTF16PtrFromString(p)
		if err != nil {
			continue
		}
		if r, _, _ := procPdhAddEnglishCounterW.Call(uintptr(q), uintptr(unsafe.Pointer(u)), 0, uintptr(unsafe.Pointer(&h))); r == 0 {
			counters[p] = h
		}
	}
	if r, _, _ := procPdhCollectQueryData.Call(uintptr(q)); r != 0 {
		return s
	}
	s.At = time.Now()
	for p, h := range counters {
		if v := pdhRawArray(h); v != nil {
			s.Values[p] = v
		}
	}
	return s
}

func pdhRawArray(h windows.Handle) map[string]uint64 {
	var size, count uint32
	r, _, _ := procPdhGetRawCounterArrayW.Call(uintptr(h), uintptr(unsafe.Pointer(&size)), uintptr(unsafe.Pointer(&count)), 0)
	if uint32(r) != pdhMoreData || size == 0 {
		return nil
	}
	buf := make([]uint64, (size+7)/8) // 8-byte aligned, as the items need
	r, _, _ = procPdhGetRawCounterArrayW.Call(uintptr(h), uintptr(unsafe.Pointer(&size)), uintptr(unsafe.Pointer(&count)), uintptr(unsafe.Pointer(&buf[0])))
	if r != 0 || count == 0 {
		return nil
	}
	items := unsafe.Slice((*pdhRawCounterItem)(unsafe.Pointer(&buf[0])), count)
	out := make(map[string]uint64, count)
	for _, it := range items {
		if it.RawValue.CStatus > 1 || it.RawValue.FirstValue < 0 { // PDH_CSTATUS_VALID_DATA, _NEW_DATA
			continue
		}
		name := ""
		if it.Name != nil {
			name = windows.UTF16PtrToString(it.Name)
		}
		out[name] += uint64(it.RawValue.FirstValue)
	}
	return out
}

// total is a single-instance counter's value (PhysicalDisk's _Total).
func (s *perfSample) total(path string) (uint64, bool) {
	vals, ok := s.Values[path]
	if !ok || len(vals) == 0 {
		return 0, false
	}
	var sum uint64
	for _, v := range vals {
		sum += v
	}
	return sum, true
}
