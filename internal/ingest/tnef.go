package ingest

import (
	"encoding/binary"
	"strings"
	"unicode/utf16"
)

// Outlook sometimes packs attachments into a file "winmail.dat", in a format
// named TNEF ([MS-OXTNEF]). readTNEF returns them. Damaged files give what
// comes before the damage; whole is false then.

const (
	tnefBody       = 0x0002800C
	tnefProps      = 0x00069003
	tnefNewFile    = 0x00069002
	tnefFileName   = 0x00018010
	tnefFileData   = 0x0006800F
	tnefFileProps  = 0x00069005
	mapiBody       = 0x1000
	mapiHTML       = 0x1013
	mapiData       = 0x3701
	mapiShortName  = 0x3704
	mapiLongName   = 0x3707
	mapiMIME       = 0x370E
	maxTNEFEntries = 10000
)

// bin reads little-endian values and remembers when it ran out of data.
type bin struct {
	b   []byte
	bad bool
}

func (r *bin) take(n int) []byte {
	if r.bad || n < 0 || n > len(r.b) {
		r.bad = true
		return nil
	}
	out := r.b[:n]
	r.b = r.b[n:]
	return out
}

func (r *bin) u16() int {
	if b := r.take(2); b != nil {
		return int(binary.LittleEndian.Uint16(b))
	}
	return 0
}

func (r *bin) u32() int {
	if b := r.take(4); b != nil {
		return int(binary.LittleEndian.Uint32(b))
	}
	return 0
}

// padded reads n bytes that fill up to a multiple of four.
func (r *bin) padded(n int) []byte {
	b := r.take(n)
	if pad := -n & 3; pad <= len(r.b) {
		r.take(pad)
	}
	return b
}

func readTNEF(data []byte) (files []mailPart, body string, whole bool) {
	r := &bin{b: data}
	r.take(6) // signature and key
	for range maxTNEFEntries {
		if len(r.b) == 0 && !r.bad {
			return files, body, true
		}
		r.take(1) // level
		id, n := r.u32(), r.u32()
		content := r.take(n)
		if r.bad {
			return files, body, false
		}
		r.take(min(2, len(r.b))) // checksum
		var last *mailPart
		if len(files) > 0 {
			last = &files[len(files)-1]
		}
		switch {
		case id == tnefNewFile:
			files = append(files, mailPart{named: true})
		case id == tnefBody && body == "":
			body = legacy(strings.TrimRight(string(content), "\x00"))
		case id == tnefProps:
			for id, v := range mapiProps(content) {
				if id == mapiBody && body == "" {
					body = strings.TrimRight(string(v), "\x00")
				}
				if id == mapiHTML && body == "" {
					if doc := parseHTML(decodeHTML(v, mimeHTML)); doc != nil {
						body = htmlText(doc)
					}
				}
			}
		case last == nil:
		case id == tnefFileName && last.name == "":
			last.name = fileName(strings.TrimRight(string(content), "\x00"))
		case id == tnefFileData:
			last.data = content
		case id == tnefFileProps:
			props := mapiProps(content)
			for _, key := range []int{mapiLongName, mapiShortName} {
				if name := fileName(strings.TrimRight(string(props[key]), "\x00")); name != "" {
					last.name = name
					break
				}
			}
			last.mime = strings.TrimRight(string(props[mapiMIME]), "\x00")
			if len(last.data) == 0 {
				last.data = props[mapiData]
			}
		}
	}
	return files, body, false
}

// mapiProps reads a list of properties. Strings come back as UTF-8.
func mapiProps(b []byte) map[int][]byte {
	out := map[int][]byte{}
	r := &bin{b: b}
	for range min(r.u32(), maxTNEFEntries) {
		typ, id := r.u16(), r.u16()
		if id >= 0x8000 { // named
			r.take(16)
			if r.u32() == 0 {
				r.take(4)
			} else {
				r.padded(r.u32())
			}
		}
		values := 1
		variable := false
		size := 0
		switch typ &^ 0x1000 {
		case 0x02, 0x03, 0x04, 0x0A, 0x0B:
			size = 4
		case 0x05, 0x06, 0x07, 0x14, 0x40:
			size = 8
		case 0x48:
			size = 16
		case 0x0D, 0x1E, 0x1F, 0x102:
			variable = true
		default:
			return out
		}
		if variable || typ&0x1000 != 0 {
			values = r.u32()
		}
		for range min(values, maxTNEFEntries) {
			if !variable {
				r.take(size)
				continue
			}
			v := r.padded(r.u32())
			if r.bad {
				return out
			}
			if typ&^0x1000 == 0x1F {
				v = fromUTF16(v)
			}
			if typ&^0x1000 == 0x0D && len(v) >= 16 { // an object starts with the id of its interface
				v = v[16:]
			}
			if _, ok := out[id]; !ok {
				out[id] = v
			}
		}
		if r.bad {
			return out
		}
	}
	return out
}

func fromUTF16(b []byte) []byte {
	u := make([]uint16, len(b)/2)
	for i := range u {
		u[i] = binary.LittleEndian.Uint16(b[2*i:])
	}
	return []byte(string(utf16.Decode(u)))
}
