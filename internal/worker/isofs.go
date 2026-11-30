package worker

import (
	"encoding/binary"
	"fmt"
	"io"
	"os"
	"sort"
	"strings"
	"time"
)

// Windows Setup reads its answer file (autounattend.xml) from the root of
// any CD it finds, so the Windows image build hands it one: a small ISO 9660
// disc with the answer file, the first-logon script, Takt's SSH key and the
// installers the image gets. Writing that disc here keeps xorriso and
// genisoimage off the hosts' setup list.

const isoSector = 2048

// isoFile is one file in the root directory of an answer disc.
type isoFile struct {
	Name string // ISO 9660 level 2: A-Z, 0-9, _ and one dot, at most 30 characters
	Path string // read from disk when Data is nil
	Data []byte
}

func (f isoFile) size() (int64, error) {
	if f.Data != nil || f.Path == "" {
		return int64(len(f.Data)), nil
	}
	st, err := os.Stat(f.Path)
	if err != nil {
		return 0, err
	}
	return st.Size(), nil
}

func validISOName(n string) bool {
	if n == "" || len(n) > 30 || strings.Count(n, ".") > 1 {
		return false
	}
	for _, c := range n {
		if !(c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_' || c == '.') {
			return false
		}
	}
	return true
}

// writeISO writes files as a single-directory ISO 9660 disc labelled label.
func writeISO(w io.Writer, label string, files []isoFile, now time.Time) error {
	files = append([]isoFile(nil), files...)
	sort.Slice(files, func(i, j int) bool { return files[i].Name < files[j].Name })
	sizes := make([]int64, len(files))
	for i, f := range files {
		if !validISOName(f.Name) {
			return fmt.Errorf("answer disc: %q isn't an ISO 9660 name", f.Name)
		}
		if i > 0 && files[i-1].Name == f.Name {
			return fmt.Errorf("answer disc: %s twice", f.Name)
		}
		n, err := f.size()
		if err != nil {
			return err
		}
		if n >= 1<<32 {
			return fmt.Errorf("answer disc: %s is too large", f.Name)
		}
		sizes[i] = n
	}

	// Layout: system area (0-15), primary descriptor (16), terminator (17),
	// little- and big-endian path tables (18, 19), the root directory from
	// 20, then each file on sectors of its own.
	const pvdLBA, termLBA, lPathLBA, mPathLBA, rootLBA = 16, 17, 18, 19, 20
	records := [][]byte{nil, nil} // "." and "..", filled in once the root's size is known
	for _, f := range files {
		records = append(records, dirRecord(0, 0, now, false, []byte(f.Name+";1")))
	}
	rootSectors := 1
	used := 0
	for _, r := range records {
		rl := len(r)
		if r == nil {
			rl = 34
		}
		if used+rl > isoSector {
			rootSectors++
			used = 0
		}
		used += rl
	}
	rootSize := uint32(rootSectors * isoSector)
	next := uint32(rootLBA + rootSectors)
	extents := make([]uint32, len(files))
	for i := range files {
		extents[i] = next
		next += uint32((sizes[i] + isoSector - 1) / isoSector)
	}
	total := next

	records[0] = dirRecord(rootLBA, rootSize, now, true, []byte{0})
	records[1] = dirRecord(rootLBA, rootSize, now, true, []byte{1})
	for i, f := range files {
		records[i+2] = dirRecord(extents[i], uint32(sizes[i]), now, false, []byte(f.Name+";1"))
	}

	var buf []byte
	emit := func(b []byte) error {
		_, err := w.Write(b)
		return err
	}
	// System area.
	if err := emit(make([]byte, 16*isoSector)); err != nil {
		return err
	}
	// Primary volume descriptor.
	pvd := make([]byte, isoSector)
	pvd[0] = 1
	copy(pvd[1:6], "CD001")
	pvd[6] = 1
	padSpaces(pvd[8:40], "")
	padSpaces(pvd[40:72], strings.ToUpper(label))
	bothEndian32(pvd[80:88], total)
	bothEndian16(pvd[120:124], 1)
	bothEndian16(pvd[124:128], 1)
	bothEndian16(pvd[128:132], isoSector)
	bothEndian32(pvd[132:140], 10) // one path table entry: the root
	binary.LittleEndian.PutUint32(pvd[140:144], lPathLBA)
	binary.BigEndian.PutUint32(pvd[148:152], mPathLBA)
	copy(pvd[156:190], records[0])
	padSpaces(pvd[190:318], "")
	padSpaces(pvd[318:446], "")
	padSpaces(pvd[446:574], "")
	padSpaces(pvd[574:702], "TAKT")
	padSpaces(pvd[702:813], "")
	stamp := []byte(now.UTC().Format("20060102150405") + "00\x00")
	copy(pvd[813:830], stamp)
	copy(pvd[830:847], stamp)
	copy(pvd[847:864], "0000000000000000\x00")
	copy(pvd[864:881], "0000000000000000\x00")
	pvd[881] = 1
	if err := emit(pvd); err != nil {
		return err
	}
	term := make([]byte, isoSector)
	term[0] = 255
	copy(term[1:6], "CD001")
	term[6] = 1
	if err := emit(term); err != nil {
		return err
	}
	// Path tables: the root only.
	for _, order := range []binary.ByteOrder{binary.LittleEndian, binary.BigEndian} {
		pt := make([]byte, isoSector)
		pt[0] = 1
		order.PutUint32(pt[2:6], rootLBA)
		order.PutUint16(pt[6:8], 1)
		if err := emit(pt); err != nil {
			return err
		}
	}
	// Root directory: records never cross a sector.
	buf = make([]byte, 0, rootSize)
	for _, r := range records {
		if len(buf)%isoSector+len(r) > isoSector {
			buf = append(buf, make([]byte, isoSector-len(buf)%isoSector)...)
		}
		buf = append(buf, r...)
	}
	buf = append(buf, make([]byte, int(rootSize)-len(buf))...)
	if err := emit(buf); err != nil {
		return err
	}
	// Files.
	for i, f := range files {
		var n int64
		if f.Data != nil || f.Path == "" {
			if err := emit(f.Data); err != nil {
				return err
			}
			n = int64(len(f.Data))
		} else {
			src, err := os.Open(f.Path)
			if err != nil {
				return err
			}
			n, err = io.Copy(w, src)
			src.Close()
			if err != nil {
				return err
			}
		}
		if n != sizes[i] {
			return fmt.Errorf("answer disc: %s changed size while written", f.Name)
		}
		if pad := (isoSector - n%isoSector) % isoSector; pad > 0 {
			if err := emit(make([]byte, pad)); err != nil {
				return err
			}
		}
	}
	return nil
}

func dirRecord(extent, size uint32, t time.Time, dir bool, id []byte) []byte {
	n := 33 + len(id)
	if n%2 == 1 {
		n++
	}
	r := make([]byte, n)
	r[0] = byte(n)
	bothEndian32(r[2:10], extent)
	bothEndian32(r[10:18], size)
	t = t.UTC()
	r[18] = byte(t.Year() - 1900)
	r[19] = byte(t.Month())
	r[20] = byte(t.Day())
	r[21] = byte(t.Hour())
	r[22] = byte(t.Minute())
	r[23] = byte(t.Second())
	if dir {
		r[25] = 2
	}
	bothEndian16(r[28:32], 1)
	r[32] = byte(len(id))
	copy(r[33:], id)
	return r
}

func bothEndian32(b []byte, v uint32) {
	binary.LittleEndian.PutUint32(b[0:4], v)
	binary.BigEndian.PutUint32(b[4:8], v)
}

func bothEndian16(b []byte, v uint16) {
	binary.LittleEndian.PutUint16(b[0:2], v)
	binary.BigEndian.PutUint16(b[2:4], v)
}

func padSpaces(b []byte, s string) {
	for i := range b {
		b[i] = ' '
	}
	copy(b, s)
}
