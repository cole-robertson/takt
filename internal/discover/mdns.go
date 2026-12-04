// Package discover finds a Takt coordinator on the local network: the
// coordinator advertises itself over multicast DNS as a DNS-SD service,
// _takt._tcp.local (what `avahi-browse _takt._tcp` and `dns-sd -B
// _takt._tcp` list too), and the installer's wizard browses for it.
//
// What it finds is only a suggestion: joining still needs the
// coordinator's approval, and the worker pins the key the coordinator
// shows, as a join line's does.
package discover

import (
	"context"
	"encoding/binary"
	"errors"
	"net"
	"sort"
	"strings"
	"sync"
	"time"
)

// Service is the DNS-SD service type Takt coordinators advertise.
const Service = "_takt._tcp.local."

var mdnsAddr = &net.UDPAddr{IP: net.IPv4(224, 0, 0, 251), Port: 5353}

const (
	typeA   = 1
	typePTR = 12
	typeTXT = 16
	typeSRV = 33
	classIN = 1
)

// Found is a coordinator an answer named.
type Found struct {
	Name  string            // its instance name: the coordinator's machine
	Port  int               // the port workers dial (7743)
	Addrs []string          // its IPv4 addresses
	TXT   map[string]string // version, and the key pin a worker checks
}

// Advert is what a coordinator advertises.
type Advert struct {
	Name string
	Port int
	TXT  map[string]string
}

// Advertise answers queries for the service on every multicast interface
// until ctx ends. It shares the port with the OS's own responder.
func Advertise(ctx context.Context, ad Advert) error {
	conn, err := net.ListenMulticastUDP("udp4", nil, mdnsAddr)
	if err != nil {
		return err
	}
	go func() { <-ctx.Done(); conn.Close() }()
	buf := make([]byte, 9000)
	for {
		n, from, err := conn.ReadFromUDP(buf)
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			return err
		}
		if !asksFor(buf[:n], Service) {
			continue
		}
		reply := answer(ad, localIPv4s())
		// A query from port 5353 wants the answer multicast; a one-shot
		// browser wants it back where it came from, and gets it both ways
		// (a unicast reply a firewall drops still arrives multicast).
		if from.Port != 5353 {
			_, _ = conn.WriteToUDP(reply, from)
		}
		_, _ = conn.WriteToUDP(reply, mdnsAddr)
	}
}

// browseSockets asks for the service and gathers answers for wait. It
// asks again every second (UDP loses packets, and mDNS browsers repeat),
// and reads answers sent back to it and answers sent to the group. Browse
// is this everywhere but on Windows (browse_windows.go).
func browseSockets(ctx context.Context, wait time.Duration) ([]Found, error) {
	conn, err := net.ListenUDP("udp4", &net.UDPAddr{})
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	deadline := time.Now().Add(wait)
	if d, ok := ctx.Deadline(); ok && d.Before(deadline) {
		deadline = d
	}
	var mu sync.Mutex
	byName := map[string]*Found{}
	read := func(c *net.UDPConn) {
		_ = c.SetReadDeadline(deadline)
		buf := make([]byte, 9000)
		for {
			n, from, err := c.ReadFromUDP(buf)
			if err != nil {
				return
			}
			mu.Lock()
			for _, f := range parseAnswer(buf[:n]) {
				if len(f.Addrs) == 0 {
					f.Addrs = []string{from.IP.String()}
				}
				if cur, ok := byName[f.Name]; ok {
					cur.Addrs = appendNew(cur.Addrs, f.Addrs...)
					continue
				}
				f := f
				byName[f.Name] = &f
			}
			mu.Unlock()
		}
	}
	var wg sync.WaitGroup
	if group, err := net.ListenMulticastUDP("udp4", nil, mdnsAddr); err == nil {
		defer group.Close()
		wg.Add(1)
		go func() { defer wg.Done(); read(group) }()
	}
	wg.Add(1)
	go func() { defer wg.Done(); read(conn) }()
	for time.Now().Before(deadline) {
		if _, err := conn.WriteToUDP(query(Service), mdnsAddr); err != nil {
			return nil, err
		}
		select {
		case <-ctx.Done():
			deadline = time.Now()
		case <-time.After(time.Second):
		}
	}
	wg.Wait()
	var out []Found
	for _, f := range byName {
		out = append(out, *f)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

func appendNew(list []string, more ...string) []string {
	for _, m := range more {
		dup := false
		for _, l := range list {
			dup = dup || l == m
		}
		if !dup {
			list = append(list, m)
		}
	}
	return list
}

func localIPv4s() []net.IP {
	var out []net.IP
	addrs, _ := net.InterfaceAddrs()
	for _, a := range addrs {
		if n, ok := a.(*net.IPNet); ok && n.IP.To4() != nil && !n.IP.IsLoopback() && !n.IP.IsLinkLocalUnicast() {
			out = append(out, n.IP.To4())
		}
	}
	return out
}

// --- a DNS message, as much of it as DNS-SD needs ---

func encodeName(name string) []byte {
	var b []byte
	for _, label := range strings.Split(strings.TrimSuffix(name, "."), ".") {
		if label == "" {
			continue
		}
		b = append(b, byte(len(label)))
		b = append(b, label...)
	}
	return append(b, 0)
}

func header(id uint16, flags uint16, qd, an int) []byte {
	b := make([]byte, 12)
	binary.BigEndian.PutUint16(b[0:], id)
	binary.BigEndian.PutUint16(b[2:], flags)
	binary.BigEndian.PutUint16(b[4:], uint16(qd))
	binary.BigEndian.PutUint16(b[6:], uint16(an))
	return b
}

func query(name string) []byte {
	b := header(0, 0, 1, 0)
	b = append(b, encodeName(name)...)
	return binary.BigEndian.AppendUint16(binary.BigEndian.AppendUint16(b, typePTR), classIN)
}

func record(name string, typ uint16, ttl uint32, data []byte) []byte {
	b := encodeName(name)
	b = binary.BigEndian.AppendUint16(b, typ)
	b = binary.BigEndian.AppendUint16(b, classIN)
	b = binary.BigEndian.AppendUint32(b, ttl)
	b = binary.BigEndian.AppendUint16(b, uint16(len(data)))
	return append(b, data...)
}

func instanceName(ad Advert) string {
	safe := strings.Map(func(r rune) rune {
		if r == '.' {
			return '-'
		}
		return r
	}, ad.Name)
	return safe + "." + Service
}

func answer(ad Advert, ips []net.IP) []byte {
	inst := instanceName(ad)
	host := hostFor(ad.Name)
	var recs [][]byte
	recs = append(recs, record(Service, typePTR, 120, encodeName(inst)))
	srv := make([]byte, 6)
	binary.BigEndian.PutUint16(srv[4:], uint16(ad.Port))
	recs = append(recs, record(inst, typeSRV, 120, append(srv, encodeName(host)...)))
	var txt []byte
	keys := make([]string, 0, len(ad.TXT))
	for k := range ad.TXT {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		kv := k + "=" + ad.TXT[k]
		if len(kv) > 255 {
			continue
		}
		txt = append(txt, byte(len(kv)))
		txt = append(txt, kv...)
	}
	recs = append(recs, record(inst, typeTXT, 120, txt))
	for _, ip := range ips {
		recs = append(recs, record(host, typeA, 120, ip.To4()))
	}
	b := header(0, 0x8400, 0, len(recs)) // a response, authoritative
	for _, r := range recs {
		b = append(b, r...)
	}
	return b
}

// readName reads a possibly compressed name at off; it returns the name
// and the offset after it.
func readName(msg []byte, off int) (string, int, error) {
	var labels []string
	end := -1
	for hops := 0; hops < 32; hops++ {
		if off >= len(msg) {
			return "", 0, errors.New("short name")
		}
		l := int(msg[off])
		switch {
		case l == 0:
			if end < 0 {
				end = off + 1
			}
			return strings.Join(labels, ".") + ".", end, nil
		case l&0xC0 == 0xC0:
			if off+1 >= len(msg) {
				return "", 0, errors.New("short pointer")
			}
			if end < 0 {
				end = off + 2
			}
			off = int(binary.BigEndian.Uint16(msg[off:]) & 0x3FFF)
		default:
			if off+1+l > len(msg) {
				return "", 0, errors.New("short label")
			}
			labels = append(labels, string(msg[off+1:off+1+l]))
			off += 1 + l
		}
	}
	return "", 0, errors.New("name loops")
}

func asksFor(msg []byte, name string) bool {
	if len(msg) < 12 || msg[2]&0x80 != 0 { // a response, not a query
		return false
	}
	qd := int(binary.BigEndian.Uint16(msg[4:]))
	off := 12
	for i := 0; i < qd; i++ {
		n, next, err := readName(msg, off)
		if err != nil || next+4 > len(msg) {
			return false
		}
		if strings.EqualFold(n, name) {
			return true
		}
		off = next + 4
	}
	return false
}

func parseAnswer(msg []byte) []Found {
	if len(msg) < 12 || msg[2]&0x80 == 0 {
		return nil
	}
	qd := int(binary.BigEndian.Uint16(msg[4:]))
	rr := int(binary.BigEndian.Uint16(msg[6:])) + int(binary.BigEndian.Uint16(msg[8:])) + int(binary.BigEndian.Uint16(msg[10:]))
	off := 12
	for i := 0; i < qd; i++ {
		_, next, err := readName(msg, off)
		if err != nil {
			return nil
		}
		off = next + 4
	}
	var recs []rrec
	for i := 0; i < rr; i++ {
		name, next, err := readName(msg, off)
		if err != nil || next+10 > len(msg) {
			break
		}
		typ := binary.BigEndian.Uint16(msg[next:])
		dl := int(binary.BigEndian.Uint16(msg[next+8:]))
		data := next + 10
		if data+dl > len(msg) {
			break
		}
		r := rrec{name: name, typ: typ}
		switch typ {
		case typePTR:
			if r.target, _, err = readName(msg, data); err != nil {
				r.typ = 0
			}
		case typeSRV:
			if dl < 6 {
				r.typ = 0
				break
			}
			r.port = int(binary.BigEndian.Uint16(msg[data+4:]))
			r.target, _, _ = readName(msg, data+6)
		case typeTXT:
			for p := data; p < data+dl; {
				l := int(msg[p])
				if p+1+l > data+dl {
					break
				}
				r.txt = append(r.txt, string(msg[p+1:p+1+l]))
				p += 1 + l
			}
		case typeA:
			if dl != 4 {
				r.typ = 0
				break
			}
			r.ip = net.IP(msg[data : data+4]).String()
		}
		recs = append(recs, r)
		off = data + dl
	}
	return assemble(recs)
}

// rrec is one resource record of an answer, as much of it as DNS-SD
// needs; names end in a dot.
type rrec struct {
	name   string
	typ    uint16
	target string   // PTR's instance, SRV's host
	port   int      // SRV's
	txt    []string // TXT's key=value strings
	ip     string   // A's
}

// assemble makes the coordinators an answer's records name.
func assemble(recs []rrec) []Found {
	insts := map[string]*Found{}
	hostOf := map[string]string{}
	addrs := map[string][]string{}
	inst := func(name string) *Found {
		f := insts[name]
		if f == nil {
			f = &Found{Name: strings.TrimSuffix(name, "."+Service), TXT: map[string]string{}}
			insts[name] = f
		}
		return f
	}
	for _, r := range recs {
		switch r.typ {
		case typePTR:
			if strings.EqualFold(r.name, Service) && r.target != "" {
				inst(r.target)
			}
		case typeSRV:
			f := inst(r.name)
			f.Port = r.port
			if r.target != "" {
				hostOf[r.name] = r.target
			}
		case typeTXT:
			f := inst(r.name)
			for _, kv := range r.txt {
				if k, v, ok := strings.Cut(kv, "="); ok {
					f.TXT[k] = v
				}
			}
		case typeA:
			addrs[strings.ToLower(r.name)] = appendNew(addrs[strings.ToLower(r.name)], r.ip)
		}
	}
	var out []Found
	for name, f := range insts {
		if !strings.HasSuffix(strings.ToLower(name), strings.ToLower(Service)) {
			continue
		}
		f.Addrs = addrs[strings.ToLower(hostOf[name])]
		out = append(out, *f)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// hostFor is the host name a coordinator called name advertises (answer).
func hostFor(name string) string {
	return strings.Map(func(r rune) rune {
		if r == '.' {
			return '-'
		}
		return r
	}, name) + "-takt.local."
}
