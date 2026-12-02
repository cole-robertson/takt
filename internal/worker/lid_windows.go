//go:build windows

package worker

import (
	"fmt"
	"os"
	"runtime"
	"sync"
	"unsafe"

	"golang.org/x/sys/windows"
)

// Closing a laptop's lid always wins over Takt's jobs. While a job runs,
// Takt holds Windows awake (keepSystemAwake), and on a Modern Standby
// laptop that request also kept a closed lid from sleeping it. So every
// process that holds Windows awake watches the lid itself, through a power
// setting callback (PowerSettingRegisterNotification with
// DEVICE_NOTIFY_CALLBACK): it needs no window and no service handle, so it
// works the same in the service's session 0 worker, a per-user worker
// started by a Scheduled Task, and the detached runners their jobs run in.
// When the lid closes and Windows' lid action (on the current power
// source) is to sleep, hibernate or shut down, the process lets go of its
// request at once, and the worker service tells the coordinator, which
// sends the jobs running here back to the queue. A lid action of "do
// nothing" (a laptop docked with its lid shut) keeps everything running.

var (
	powrprof                             = windows.NewLazySystemDLL("powrprof.dll")
	procPowerSettingRegisterNotification = powrprof.NewProc("PowerSettingRegisterNotification")
	procPowerGetActiveScheme             = powrprof.NewProc("PowerGetActiveScheme")
	procPowerReadACValueIndex            = powrprof.NewProc("PowerReadACValueIndex")
	procPowerReadDCValueIndex            = powrprof.NewProc("PowerReadDCValueIndex")
	procSetThreadExecutionState          = windows.NewLazySystemDLL("kernel32.dll").NewProc("SetThreadExecutionState")
	guidLidSwitchStateChange             = windows.GUID{Data1: 0xBA3E0F4D, Data2: 0xB817, Data3: 0x4094, Data4: [8]byte{0xA2, 0xD1, 0xD5, 0x63, 0x79, 0xE6, 0xA0, 0xF3}}
	guidSystemButtonSubgroup             = windows.GUID{Data1: 0x4F971E89, Data2: 0xEEBD, Data3: 0x4455, Data4: [8]byte{0xA8, 0xDE, 0x9E, 0x59, 0x04, 0x0E, 0x73, 0x47}}
	guidLidCloseAction                   = windows.GUID{Data1: 0x5CA83367, Data2: 0x6E45, Data3: 0x459F, Data4: [8]byte{0xA2, 0x7B, 0x47, 0x6B, 0x1D, 0x01, 0xC9, 0x36}}
	lidSubscribeParams                   *deviceNotifySubscribeParameters // kept for as long as Windows calls back
	lidWatchOnce                         sync.Once
	lidEvents                            chan bool
	lidState                             struct {
		mu     sync.Mutex
		sleeps bool          // the lid is closed and its action sleeps Windows
		subs   []chan<- bool // the worker service's reporter
	}
)

const (
	deviceNotifyCallback   = 2      // DEVICE_NOTIFY_CALLBACK
	pbtPowerSettingChange  = 0x8013 // PBT_POWERSETTINGCHANGE
	esContinuous           = 0x80000000
	esSystemRequired       = 0x00000001
	lidActionDoNothing     = 0 // the lid close action's "Do nothing"
	powerBroadcastLidBytes = 4 // the lid switch setting's data: a DWORD, 0 closed, 1 open
)

// deviceNotifySubscribeParameters is DEVICE_NOTIFY_SUBSCRIBE_PARAMETERS.
type deviceNotifySubscribeParameters struct {
	Callback uintptr
	Context  uintptr
}

// powerBroadcastSetting is POWERBROADCAST_SETTING, its data a DWORD here.
type powerBroadcastSetting struct {
	PowerSetting windows.GUID
	DataLength   uint32
	Data         uint32
}

// lidCallback is the power setting callback: it hands the lid's state to
// the watcher's goroutine and returns at once, off Windows' thread.
func lidCallback(_ uintptr, typ uintptr, s *powerBroadcastSetting) uintptr {
	if uint32(typ) != pbtPowerSettingChange || s == nil || s.PowerSetting != guidLidSwitchStateChange || s.DataLength < powerBroadcastLidBytes {
		return 0
	}
	select {
	case lidEvents <- s.Data == 0:
	default: // a burst of flips: the next one says where it ended
	}
	return 0
}

// startLidWatch registers this process for the lid's state, once. Windows
// calls back right away with the current state, then on every change.
func startLidWatch() {
	lidWatchOnce.Do(func() {
		if procPowerSettingRegisterNotification.Find() != nil {
			return
		}
		lidEvents = make(chan bool, 16)
		lidSubscribeParams = &deviceNotifySubscribeParameters{Callback: windows.NewCallback(lidCallback)}
		var handle uintptr
		r, _, _ := procPowerSettingRegisterNotification.Call(
			uintptr(unsafe.Pointer(&guidLidSwitchStateChange)), deviceNotifyCallback,
			uintptr(unsafe.Pointer(lidSubscribeParams)), uintptr(unsafe.Pointer(&handle)))
		if r != 0 {
			fmt.Fprintf(os.Stderr, "takt worker: couldn't watch the lid (error %d); a closed lid may not sleep this machine while it runs jobs\n", r)
			return
		}
		go func() {
			for closed := range lidEvents {
				noteLid(closed)
			}
		}()
	})
}

// noteLid applies a lid change: the keep-awake lets go (or holds again),
// and the worker service hears of it.
func noteLid(closed bool) {
	sleeps := closed && lidActionSleeps()
	lidState.mu.Lock()
	changed := lidState.sleeps != sleeps
	lidState.sleeps = sleeps
	subs := append([]chan<- bool(nil), lidState.subs...)
	lidState.mu.Unlock()
	if closed && !sleeps {
		fmt.Fprintln(os.Stderr, "takt worker: the lid was closed, and Windows' lid action is to do nothing; jobs go on")
	}
	if !changed {
		return
	}
	kickAwake() // first: the lid wins, whatever the coordinator hears
	if sleeps && awakeHolders() > 0 {
		fmt.Fprintln(os.Stderr, "takt worker: the lid was closed; let go of the keep-awake so Windows sleeps as its lid action says")
	}
	for _, ch := range subs {
		select {
		case ch <- sleeps:
		default:
		}
	}
}

// lidSleeps says whether the lid is closed and Windows sleeps when it is.
func lidSleeps() bool {
	startLidWatch()
	lidState.mu.Lock()
	defer lidState.mu.Unlock()
	return lidState.sleeps
}

// lidChanges starts watching the lid and returns a channel that says,
// on every change, whether the lid is now closed with a sleeping lid action.
func lidChanges() <-chan bool {
	ch := make(chan bool, 4)
	lidState.mu.Lock()
	lidState.subs = append(lidState.subs, ch)
	lidState.mu.Unlock()
	startLidWatch()
	return ch
}

// lidActionSleeps says whether Windows' lid close action, on the power
// source it runs on now, puts it to sleep (or hibernates or shuts it down)
// rather than doing nothing. When it can't tell, the lid wins.
func lidActionSleeps() bool {
	var scheme *windows.GUID
	if r, _, _ := procPowerGetActiveScheme.Call(0, uintptr(unsafe.Pointer(&scheme))); r != 0 || scheme == nil {
		return true
	}
	defer windows.LocalFree(windows.Handle(uintptr(unsafe.Pointer(scheme))))
	read := procPowerReadACValueIndex
	if onBattery() {
		read = procPowerReadDCValueIndex
	}
	var action uint32
	r, _, _ := read.Call(0, uintptr(unsafe.Pointer(scheme)),
		uintptr(unsafe.Pointer(&guidSystemButtonSubgroup)), uintptr(unsafe.Pointer(&guidLidCloseAction)), uintptr(unsafe.Pointer(&action)))
	if r != 0 {
		return true
	}
	return action != lidActionDoNothing
}

// The keep-awake: every job, VM or image build that needs Windows awake
// holds it (keepSystemAwake), and one thread of this process holds the
// power request while any of them does and the lid allows.
var awake struct {
	once    sync.Once
	mu      sync.Mutex
	holders int
	kick    chan struct{}
}

// keepSystemAwake keeps Windows from sleeping by its own idle timer while
// work runs, as a power request (ES_SYSTEM_REQUIRED; never the display),
// and returns the func that lets it sleep again. A closed lid whose action
// sleeps Windows ends the request at once. It changes no power setting.
func keepSystemAwake() func() {
	startLidWatch()
	awake.once.Do(func() {
		awake.kick = make(chan struct{}, 1)
		go holdAwake()
	})
	awake.mu.Lock()
	awake.holders++
	awake.mu.Unlock()
	kickAwake()
	var once sync.Once
	return func() {
		once.Do(func() {
			awake.mu.Lock()
			awake.holders--
			awake.mu.Unlock()
			kickAwake()
		})
	}
}

func awakeHolders() int {
	awake.mu.Lock()
	defer awake.mu.Unlock()
	return awake.holders
}

func kickAwake() {
	if awake.kick == nil {
		return
	}
	select {
	case awake.kick <- struct{}{}:
	default:
	}
}

// holdAwake owns the power request: it belongs to the thread that made it,
// so this goroutine keeps its thread for good.
func holdAwake() {
	runtime.LockOSThread()
	held := false
	for range awake.kick {
		want := awakeHolders() > 0 && !lidSleeps()
		if want == held {
			continue
		}
		if want {
			procSetThreadExecutionState.Call(esContinuous | esSystemRequired)
		} else {
			procSetThreadExecutionState.Call(esContinuous)
		}
		held = want
	}
}
