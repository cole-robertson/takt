//go:build windows

package discover

import (
	"context"
	"errors"
	"net"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// On Windows, Browse asks Windows' own DNS-SD (DnsServiceBrowse, the DNS
// Client service's mDNS), never a socket of takt.exe's: a program that
// opens one to hear the network's answers makes Windows Firewall ask the
// person whether to let takt.exe in, on public networks by default, and
// that dialog takes the keyboard from the installer's question.

var (
	dnsapi              = windows.NewLazySystemDLL("dnsapi.dll")
	procBrowse          = dnsapi.NewProc("DnsServiceBrowse")
	procBrowseCancel    = dnsapi.NewProc("DnsServiceBrowseCancel")
	browseCallbackOnce  sync.Once
	browseCallbackPtr   uintptr
	browseSessions      = map[uintptr]chan<- []rrec{}
	browseSessionsMu    sync.Mutex
	browseSessionNextID uintptr

	// browseDebug, when set (a test), hears what Windows answered.
	browseDebug func(format string, a ...any)
)

// DNS_SERVICE_BROWSE_REQUEST, version 1 (its callback gets the records).
type serviceBrowseRequest struct {
	Version        uint32
	InterfaceIndex uint32
	QueryName      *uint16
	Callback       uintptr
	Context        uintptr
}

// DNS_SERVICE_CANCEL.
type serviceCancel struct{ reserved uintptr }

// DNS_TXT_DATAW: its count is a DWORD, the strings' pointers after it.
type txtData struct {
	Count   uint32
	Strings [1]*uint16
}

const (
	dnsQueryRequestVersion1 = 1
	dnsRequestPending       = 9506
	dnsFreeRecordList       = 1
)

// Browse asks the network for coordinators and gathers answers for wait.
func Browse(ctx context.Context, wait time.Duration) ([]Found, error) {
	if err := procBrowse.Find(); err != nil {
		return nil, errors.New("this Windows has no DNS-SD (DnsServiceBrowse); join with a code from takt join-command instead")
	}
	browseCallbackOnce.Do(func() { browseCallbackPtr = syscall.NewCallback(browseCallback) })
	name, err := windows.UTF16PtrFromString(strings.TrimSuffix(Service, "."))
	if err != nil {
		return nil, err
	}
	got := make(chan []rrec, 64)
	browseSessionsMu.Lock()
	browseSessionNextID++
	id := browseSessionNextID
	browseSessions[id] = got
	browseSessionsMu.Unlock()
	defer func() {
		browseSessionsMu.Lock()
		delete(browseSessions, id)
		browseSessionsMu.Unlock()
	}()
	req := serviceBrowseRequest{Version: dnsQueryRequestVersion1, QueryName: name, Callback: browseCallbackPtr, Context: id}
	var cancel serviceCancel
	r, _, _ := procBrowse.Call(uintptr(unsafe.Pointer(&req)), uintptr(unsafe.Pointer(&cancel)))
	if r != dnsRequestPending {
		return nil, syscall.Errno(r)
	}
	var recs []rrec
	timer := time.NewTimer(wait)
	defer timer.Stop()
	for done := false; !done; {
		select {
		case rs := <-got:
			if browseDebug != nil {
				browseDebug("records: %+v", rs)
			}
			recs = append(recs, rs...)
		case <-timer.C:
			done = true
		case <-ctx.Done():
			done = true
		}
	}
	_, _, _ = procBrowseCancel.Call(uintptr(unsafe.Pointer(&cancel)))
	for more := true; more; {
		select {
		case rs := <-got:
			recs = append(recs, rs...)
		default:
			more = false
		}
	}
	found := assemble(recs)
	// What it found without addresses (an answer that named its host
	// only) is asked of Windows' resolver, mDNS included.
	for i := range found {
		f := &found[i]
		if f.Port == 0 {
			f.Port = 7743
		}
		if len(f.Addrs) > 0 {
			continue
		}
		host := ""
		for _, r := range recs {
			if r.typ == typeSRV && strings.EqualFold(r.name, f.Name+"."+Service) {
				host = r.target
			}
		}
		if host == "" {
			host = hostFor(f.Name)
		}
		lctx, lcancel := context.WithTimeout(ctx, 2*time.Second)
		ips, _ := net.DefaultResolver.LookupIP(lctx, "ip4", strings.TrimSuffix(host, "."))
		lcancel()
		for _, ip := range ips {
			f.Addrs = appendNew(f.Addrs, ip.String())
		}
	}
	return found, nil
}

// browseCallback is DNS_SERVICE_BROWSE_CALLBACK: Windows calls it, on a
// thread of its own, with the records of each service it heard of.
func browseCallback(status uintptr, ctx uintptr, rec *windows.DNSRecord) uintptr {
	if browseDebug != nil {
		browseDebug("callback: status %d, records %v", status, rec != nil)
	}
	if rec == nil {
		return 0
	}
	recs := readRecords(rec)
	windows.DnsRecordListFree(rec, dnsFreeRecordList)
	browseSessionsMu.Lock()
	ch := browseSessions[ctx]
	browseSessionsMu.Unlock()
	if ch != nil {
		select {
		case ch <- recs:
		default: // Browse has all it can take
		}
	}
	return 0
}

// readRecords reads a DNS_RECORD list into rrecs, names ending in a dot
// as in an answer on the wire.
func readRecords(rec *windows.DNSRecord) []rrec {
	str := func(p *uint16) string {
		if p == nil {
			return ""
		}
		s := windows.UTF16PtrToString(p)
		if s != "" && !strings.HasSuffix(s, ".") {
			s += "."
		}
		return s
	}
	var out []rrec
	for r := rec; r != nil; r = r.Next {
		x := rrec{name: str(r.Name), typ: r.Type}
		data := unsafe.Pointer(&r.Data[0])
		switch r.Type {
		case typePTR:
			x.target = str((*windows.DNSPTRData)(data).Host)
		case typeSRV:
			d := (*windows.DNSSRVData)(data)
			x.target, x.port = str(d.Target), int(d.Port)
		case typeTXT:
			d := (*txtData)(data)
			for _, p := range unsafe.Slice(&d.Strings[0], d.Count) {
				if p != nil {
					x.txt = append(x.txt, windows.UTF16PtrToString(p))
				}
			}
		case typeA:
			x.ip = net.IPv4(r.Data[0], r.Data[1], r.Data[2], r.Data[3]).String()
		default:
			continue
		}
		out = append(out, x)
	}
	return out
}
