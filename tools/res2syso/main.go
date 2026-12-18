// Command res2syso turns a compiled Windows resource file (.res, from rc.exe) into a COFF object (.syso) that the
// Go linker embeds in the exe: the icon and version details. Visual Studio's cvtres.exe writes objects the Go
// linker rejects, so this writes the minimal form Go accepts: one .rsrc section, the resource directory tree, the
// data, ADDR32NB relocations for the data addresses, and one section symbol.
//
//	go run ./tools/res2syso <in.res> <out.syso>
package main

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"os"
	"sort"
)

type resource struct {
	typ, name, lang uint16
	data            []byte
}

func main() {
	if len(os.Args) != 3 {
		fmt.Fprintln(os.Stderr, "usage: res2syso <in.res> <out.syso>")
		os.Exit(2)
	}
	in, err := os.ReadFile(os.Args[1])
	if err != nil {
		fail(err)
	}
	res, err := parseRes(in)
	if err != nil {
		fail(err)
	}
	if err := os.WriteFile(os.Args[2], buildCOFF(res), 0o644); err != nil {
		fail(err)
	}
	fmt.Printf("wrote %s: %d resources\n", os.Args[2], len(res))
}

func fail(err error) {
	fmt.Fprintln(os.Stderr, "res2syso:", err)
	os.Exit(1)
}

// parseRes reads the resources in a .res file. Only numeric types and names are supported (what our .rc uses).
func parseRes(b []byte) ([]resource, error) {
	var out []resource
	le := binary.LittleEndian
	for off := 0; off+8 <= len(b); {
		dataSize := int(le.Uint32(b[off:]))
		headerSize := int(le.Uint32(b[off+4:]))
		if headerSize < 32 || off+headerSize+dataSize > len(b) {
			return nil, fmt.Errorf("bad resource header at %d", off)
		}
		h := b[off+8 : off+headerSize]
		ordinal := func(p []byte) (uint16, int, error) {
			if le.Uint16(p) != 0xFFFF {
				return 0, 0, fmt.Errorf("named resources are not supported; use numbers in the .rc")
			}
			return le.Uint16(p[2:]), 4, nil
		}
		typ, n1, err := ordinal(h)
		if err != nil {
			return nil, err
		}
		name, n2, err := ordinal(h[n1:])
		if err != nil {
			return nil, err
		}
		p := n1 + n2
		p = (p + 3) &^ 3 // DWORD align
		lang := le.Uint16(h[p+6:])
		data := b[off+headerSize : off+headerSize+dataSize]
		if dataSize > 0 || typ != 0 { // the first, empty entry marks a 32-bit .res
			if !(typ == 0 && dataSize == 0) {
				out = append(out, resource{typ, name, lang, append([]byte(nil), data...)})
			}
		}
		off += headerSize + dataSize
		off = (off + 3) &^ 3
	}
	return out, nil
}

func buildCOFF(res []resource) []byte {
	sort.Slice(res, func(i, j int) bool {
		a, b := res[i], res[j]
		if a.typ != b.typ {
			return a.typ < b.typ
		}
		if a.name != b.name {
			return a.name < b.name
		}
		return a.lang < b.lang
	})
	// Group: type -> name -> resources (one per language).
	type nameGroup struct {
		name  uint16
		items []int
	}
	type typeGroup struct {
		typ   uint16
		names []nameGroup
	}
	var types []typeGroup
	for i, r := range res {
		if len(types) == 0 || types[len(types)-1].typ != r.typ {
			types = append(types, typeGroup{typ: r.typ})
		}
		t := &types[len(types)-1]
		if len(t.names) == 0 || t.names[len(t.names)-1].name != r.name {
			t.names = append(t.names, nameGroup{name: r.name})
		}
		n := &t.names[len(t.names)-1]
		n.items = append(n.items, i)
	}

	// Lay out: root dir, type dirs, name dirs, data entries, data.
	dirSize := func(entries int) int { return 16 + 8*entries }
	offset := dirSize(len(types))
	typeDir := make([]int, len(types))
	for i, t := range types {
		typeDir[i] = offset
		offset += dirSize(len(t.names))
	}
	nameDir := make([][]int, len(types))
	for i, t := range types {
		for range t.names {
			nameDir[i] = append(nameDir[i], offset)
		}
		for j, n := range t.names {
			nameDir[i][j] = offset
			offset += dirSize(len(n.items))
		}
	}
	entryOff := make([]int, len(res))
	for i := range res {
		entryOff[i] = offset
		offset += 16
	}
	dataOff := make([]int, len(res))
	for i, r := range res {
		offset = (offset + 7) &^ 7
		dataOff[i] = offset
		offset += len(r.data)
	}
	size := (offset + 3) &^ 3
	sec := make([]byte, size)
	le := binary.LittleEndian
	dir := func(at, ids int) {
		le.PutUint16(sec[at+14:], uint16(ids)) // NumberOfIdEntries; time, version and named count stay 0
	}
	entry := func(at, i int, id uint16, target int, subdir bool) {
		e := at + 16 + 8*i
		le.PutUint32(sec[e:], uint32(id))
		v := uint32(target)
		if subdir {
			v |= 0x80000000
		}
		le.PutUint32(sec[e+4:], v)
	}
	dir(0, len(types))
	var relocs []uint32
	for i, t := range types {
		entry(0, i, t.typ, typeDir[i], true)
		dir(typeDir[i], len(t.names))
		for j, n := range t.names {
			entry(typeDir[i], j, n.name, nameDir[i][j], true)
			dir(nameDir[i][j], len(n.items))
			for k, ri := range n.items {
				entry(nameDir[i][j], k, res[ri].lang, entryOff[ri], false)
			}
		}
	}
	for i, r := range res {
		e := entryOff[i]
		le.PutUint32(sec[e:], uint32(dataOff[i])) // relocated to an RVA by the linker
		le.PutUint32(sec[e+4:], uint32(len(r.data)))
		relocs = append(relocs, uint32(e))
		copy(sec[dataOff[i]:], r.data)
	}

	var out bytes.Buffer
	const headerSize, sectionHeaderSize = 20, 40
	rawAt := headerSize + sectionHeaderSize
	relocAt := rawAt + len(sec)
	symAt := relocAt + 10*len(relocs)
	w := func(v any) { binary.Write(&out, le, v) }
	// File header.
	w(uint16(0x8664)) // AMD64
	w(uint16(1))      // sections
	w(uint32(0))      // time stamp
	w(uint32(symAt))  // symbol table
	w(uint32(1))      // symbols
	w(uint16(0))      // optional header size
	w(uint16(0))      // characteristics
	// Section header.
	out.WriteString(".rsrc\x00\x00\x00")
	w(uint32(0)) // virtual size
	w(uint32(0)) // virtual address
	w(uint32(len(sec)))
	w(uint32(rawAt))
	w(uint32(relocAt))
	w(uint32(0)) // line numbers
	w(uint16(len(relocs)))
	w(uint16(0))
	w(uint32(0x40000040)) // initialized data, readable
	out.Write(sec)
	for _, r := range relocs {
		w(r)         // where
		w(uint32(0)) // symbol 0: the section
		w(uint16(3)) // IMAGE_REL_AMD64_ADDR32NB
	}
	// Symbol: .rsrc, section 1, static.
	out.WriteString(".rsrc\x00\x00\x00")
	w(uint32(0))
	w(int16(1))
	w(uint16(0))
	w(uint8(3))
	w(uint8(0))
	w(uint32(4)) // empty string table
	return out.Bytes()
}
