// Package wad parses DOOM WAD files: lumps, sprites, palette, sounds, maps.
package wad

import (
	"encoding/binary"
	"fmt"
	"strings"
)

// Lump is a single entry in a WAD file.
type Lump struct {
	Name string
	Off  uint32
	Size uint32
	Data []byte // lazily populated
}

// WAD is a parsed WAD file.
type WAD struct {
	Lumps    map[string]*Lump // name -> lump (first occurrence wins)
	LumpList []*Lump          // directory order (preserves duplicates like THINGS)
	Data     []byte           // raw file bytes
}

// Parse reads a WAD from raw bytes.
func Parse(data []byte) (*WAD, error) {
	if len(data) < 12 {
		return nil, fmt.Errorf("wad too small: %d bytes", len(data))
	}
	magic := string(data[:4])
	if magic != "PWAD" && magic != "IWAD" {
		return nil, fmt.Errorf("not a WAD: magic=%q", magic)
	}
	numLumps := binary.LittleEndian.Uint32(data[4:8])
	tableOff := binary.LittleEndian.Uint32(data[8:12])

	w := &WAD{
		Lumps:    make(map[string]*Lump),
		LumpList: make([]*Lump, 0, numLumps),
		Data:     data,
	}

	for i := uint32(0); i < numLumps; i++ {
		base := tableOff + i*16
		if base+16 > uint32(len(data)) {
			break
		}
		off := binary.LittleEndian.Uint32(data[base : base+4])
		size := binary.LittleEndian.Uint32(data[base+4 : base+8])
		name := strings.TrimRight(string(data[base+8:base+16]), "\x00")

		l := &Lump{Name: name, Off: off, Size: size}
		if off+size <= uint32(len(data)) {
			l.Data = data[off : off+size]
		}

		w.LumpList = append(w.LumpList, l)
		if _, exists := w.Lumps[name]; !exists {
			w.Lumps[name] = l
		}
	}
	return w, nil
}

// Get returns a lump by name, or nil.
func (w *WAD) Get(name string) *Lump {
	return w.Lumps[name]
}

// Sprite is a parsed DOOM sprite (offset-table + ff-terminated raw pixels).
type Sprite struct {
	Width    int
	Height   int
	XOffset  int
	Columns  [][]byte // per-column pixel rows
	Palette  []byte   // palette indices used
}

// ParseSprite reads a DOOM sprite lump.
// Format: 3x int16 LE (width, height, xoffset) = 6 bytes header,
// then width x (int16 field_a, int16 absolute_offset) column table,
// then 2-byte gap, then raw pixel data per column (0xff-terminated).
func (w *WAD) ParseSprite(name string) (*Sprite, error) {
	l := w.Get(name)
	if l == nil {
		return nil, fmt.Errorf("sprite not found: %s", name)
	}
	d := l.Data
	if len(d) < 6 {
		return nil, fmt.Errorf("sprite %s too small: %d bytes", name, len(d))
	}

	wid := int(int16(d[0]) | int16(d[1])<<8)
	hei := int(int16(d[2]) | int16(d[3])<<8)
	xoff := int(int16(d[4]) | int16(d[5])<<8)

	if wid <= 0 || hei <= 0 {
		return nil, fmt.Errorf("sprite %s: invalid dims %dx%d", name, wid, hei)
	}

	// Column table: wid entries of (int16 field_a, int16 offset_from_lump_start)
	tableSize := 6 + wid*4
	if tableSize > len(d) {
		return nil, fmt.Errorf("sprite %s: table overflow (%d > %d)", name, tableSize, len(d))
	}

	columns := make([][]byte, wid)
	for i := 0; i < wid; i++ {
		off := int(int16(d[6+i*4+2]) | int16(d[6+i*4+3])<<8)
		// Find the end: next column's offset, or end of data
		end := len(d)
		if i < wid-1 {
			nextOff := int(int16(d[6+(i+1)*4+2]) | int16(d[6+(i+1)*4+3])<<8)
			end = nextOff
		}
		if off < len(d) && off <= end {
			col := d[off:end]
			// Strip trailing 0xff terminators
			for len(col) > 0 && col[len(col)-1] == 0xff {
				col = col[:len(col)-1]
			}
			columns[i] = col
		}
	}

	return &Sprite{
		Width:   wid,
		Height:  hei,
		XOffset: xoff,
		Columns: columns,
	}, nil
}

// Texture is a parsed DOOM wall texture (patch lump → palette-indexed pixels).
type Texture struct {
	Width  int
	Height int
	Data   []byte // w*h palette indices, row-major
}

// TextureDef is a TEXTURE1 entry: name, width, height, and patch list.
type TextureDef struct {
	Name    string
	Width   int
	Height  int
	Patches []TexturePatch
}

// TexturePatch is a single patch within a composite texture.
type TexturePatch struct {
	Name    string
	OriginX int
	OriginY int
}

// ParseTexture1 reads the TEXTURE1 lump and returns texture definitions.
// Format: int32 numtextures, then numtextures * int32 offsets,
// then at each offset: name[8], flattened(int32), width(int16), height(int16),
// originx(int16), originy(int16), patchcount(int16),
// then patchcount * (name[8], originx(int16), originy(int16)).
func (w *WAD) ParseTexture1() ([]TextureDef, error) {
	l := w.Get("TEXTURE1")
	if l == nil {
		return nil, fmt.Errorf("TEXTURE1 not found")
	}
	d := l.Data
	if len(d) < 4 {
		return nil, fmt.Errorf("TEXTURE1 too small")
	}

	count := int(binary.LittleEndian.Uint32(d[0:4]))
	if count <= 0 {
		return nil, fmt.Errorf("TEXTURE1: invalid count %d", count)
	}

	// Read offset table
	offsets := make([]uint32, count)
	for i := 0; i < count; i++ {
		base := 4 + i*4
		if base+4 > len(d) {
			return nil, fmt.Errorf("TEXTURE1: offset table overflow at %d", i)
		}
		offsets[i] = binary.LittleEndian.Uint32(d[base : base+4])
	}

	// Parse each texture definition
	defs := make([]TextureDef, 0, count)
	for i := 0; i < count; i++ {
		off := offsets[i]
		if int(off)+22 > len(d) {
			defs = append(defs, TextureDef{Name: fmt.Sprintf("TEX%d", i)})
			continue
		}

		// Name: 8 bytes, null/space terminated
		name := strings.TrimRight(string(d[off:off+8]), " \x00")
		// Width, height: int16 at off+12, off+14
		width := int(binary.LittleEndian.Uint16(d[off+12 : off+14]))
		height := int(binary.LittleEndian.Uint16(d[off+14 : off+16]))
		// OriginX, OriginY: int16 at off+16, off+18
		// PatchCount: int16 at off+20
		patchCount := int(binary.LittleEndian.Uint16(d[off+20 : off+22]))

		// Parse patches
		patches := make([]TexturePatch, 0, patchCount)
		p := int(off) + 22
		for j := 0; j < patchCount; j++ {
			if p+12 > len(d) {
				break
			}
			pname := strings.TrimRight(string(d[p:p+8]), " \x00")
			px := int(int16(binary.LittleEndian.Uint16(d[p+8 : p+10])))
			py := int(int16(binary.LittleEndian.Uint16(d[p+10 : p+12])))
			patches = append(patches, TexturePatch{Name: pname, OriginX: px, OriginY: py})
			p += 12
		}

		defs = append(defs, TextureDef{
			Name:    name,
			Width:   width,
			Height:  height,
			Patches: patches,
		})
	}

	return defs, nil
}

// ParsePatch reads a DOOM patch lump into a Texture.
// Format: int16 width, int16 height, int16 leftoffset = 6 bytes header,
// then 2-byte gap, then width*height bytes of palette indices.
func (w *WAD) ParsePatch(name string) (*Texture, error) {
	l := w.Get(name)
	if l == nil {
		return nil, fmt.Errorf("patch not found: %s", name)
	}
	d := l.Data
	if len(d) < 8 {
		return nil, fmt.Errorf("patch %s too small: %d bytes", name, len(d))
	}

	wid := int(int16(d[0]) | int16(d[1])<<8)
	hei := int(int16(d[2]) | int16(d[3])<<8)

	if wid <= 0 || hei <= 0 {
		return nil, fmt.Errorf("patch %s: invalid dims %dx%d", name, wid, hei)
	}

	// Patch data starts at byte 8 (6-byte header + 2-byte gap)
	dataLen := wid * hei
	avail := len(d) - 8
	if avail < dataLen {
		dataLen = avail
	}

	data := make([]byte, wid*hei)
	copy(data, d[8:8+dataLen])

	return &Texture{Width: wid, Height: hei, Data: data}, nil
}

// Palette is a DOOM PLAYPAL (256 RGB colors).
type Palette [256][3]byte

// ParsePalette reads the PLAYPAL lump.
func (w *WAD) ParsePalette() (*Palette, error) {
	l := w.Get("PLAYPAL")
	if l == nil || len(l.Data) < 768 {
		return nil, fmt.Errorf("PLAYPAL not found or too small")
	}
	p := &Palette{}
	for i := 0; i < 256; i++ {
		p[i] = [3]byte{l.Data[i*3], l.Data[i*3+1], l.Data[i*3+2]}
	}
	return p, nil
}

// Sound is a parsed DOOM sound (raw unsigned 8-bit PCM at 22050 Hz).
type Sound struct {
	Samples []float32 // normalized -1..1
	Rate    int       // sample rate (always 22050 for DOOM)
}

// ParseSound reads a DOOM sound lump.
func (w *WAD) ParseSound(name string) (*Sound, error) {
	l := w.Get(name)
	if l == nil {
		return nil, fmt.Errorf("sound not found: %s", name)
	}
	samples := make([]float32, len(l.Data))
	for i, b := range l.Data {
		samples[i] = (float32(b) - 128) / 128
	}
	return &Sound{Samples: samples, Rate: 22050}, nil
}

// MapData is a parsed DOOM map (THINGS, LINEDEFS, SIDEDEFS, VERTEXES, SECTORS).
type MapData struct {
	Things    [][]int // [x, y, angle, type] per thing
	Linedefs  [][]int // [v1, v2, dx, dy, attributes] per linedef
	SideDefs  [][]int // per sidedef
	SideDefNames []string // texture name for each sidedef (upper texture)
	Verts     [][2]int
	Sectors   [][]int
}

// ParseMap reads a map group (marker lump followed by data lumps).
func (w *WAD) ParseMap(marker string) (*MapData, error) {
	// Find the marker in the directory
	idx := -1
	for i, l := range w.LumpList {
		if l.Name == marker {
			idx = i
			break
		}
	}
	if idx == -1 {
		return nil, fmt.Errorf("map marker not found: %s", marker)
	}

	// Collect data lumps until the next map marker
	group := make(map[string]*Lump)
	for i := idx + 1; i < len(w.LumpList) && i <= idx+12; i++ {
		l := w.LumpList[i]
		if l.Name == marker || (len(l.Name) == 4 && l.Name[0] == 'E' && l.Name[2] == 'M') {
			break // next map
		}
		group[l.Name] = l
	}

	m := &MapData{}

	// THINGS: 10 bytes each (x:int16, y:int16, angle:int16, type:int16, unused:int16)
	if l, ok := group["THINGS"]; ok && l != nil {
		for i := 0; i+10 <= len(l.Data); i += 10 {
			x := int(int16(l.Data[i]) | int16(l.Data[i+1])<<8)
			y := int(int16(l.Data[i+2]) | int16(l.Data[i+3])<<8)
			ang := int(int16(l.Data[i+4]) | int16(l.Data[i+5])<<8)
			typ := int(int16(l.Data[i+6]) | int16(l.Data[i+7])<<8)
			m.Things = append(m.Things, []int{x, y, ang, typ})
		}
	}

	// VERTEXES: 4 bytes each (x:int16, y:int16)
	if l, ok := group["VERTEXES"]; ok && l != nil {
		for i := 0; i+4 <= len(l.Data); i += 4 {
			x := int(int16(l.Data[i]) | int16(l.Data[i+1])<<8)
			y := int(int16(l.Data[i+2]) | int16(l.Data[i+3])<<8)
			m.Verts = append(m.Verts, [2]int{x, y})
		}
	}

	// LINEDEFS: 16 bytes each (v1:int16, v2:int16, dx:int16, dy:int16, attrs:int16, frontSide:int16, backSide:int16)
	if l, ok := group["LINEDEFS"]; ok && l != nil {
		for i := 0; i+16 <= len(l.Data); i += 16 {
			v1 := int(int16(l.Data[i]) | int16(l.Data[i+1])<<8)
			v2 := int(int16(l.Data[i+2]) | int16(l.Data[i+3])<<8)
			frontSide := int(int16(l.Data[i+10]) | int16(l.Data[i+11])<<8)
			backSide := int(int16(l.Data[i+12]) | int16(l.Data[i+13])<<8)
			m.Linedefs = append(m.Linedefs, []int{v1, v2, frontSide, backSide})
		}
	}

	// SIDEDEFS: 30 bytes each (offset_x:2, offset_y:2, upper_tex:8, lower_tex:8, middle_tex:8, sector:2)
	if l, ok := group["SIDEDEFS"]; ok && l != nil {
		for i := 0; i+30 <= len(l.Data); i += 30 {
			m.SideDefs = append(m.SideDefs, nil) // parse on demand
			// Extract upper texture name (8 bytes at offset 4)
			nameBytes := l.Data[i+4 : i+12]
			name := ""
			for _, b := range nameBytes {
				if b == 0 {
					break
				}
				name += string(rune(b))
			}
			m.SideDefNames = append(m.SideDefNames, name)
		}
	}

	// SECTORS: 26 bytes each
	if l, ok := group["SECTORS"]; ok && l != nil {
		for i := 0; i+26 <= len(l.Data); i += 26 {
			floor := int(int16(l.Data[i]) | int16(l.Data[i+1])<<8)
			ceil := int(int16(l.Data[i+2]) | int16(l.Data[i+3])<<8)
			m.Sectors = append(m.Sectors, []int{floor, ceil})
		}
	}

	return m, nil
}

// MapGroup represents a complete map (marker + parsed data).
type MapGroup struct {
	Name string
	Data *MapData
}

// ParseAllMaps finds and parses all E1M1–E1M9 (and beyond) map groups.
func (w *WAD) ParseAllMaps() []MapGroup {
	var maps []MapGroup
	for _, l := range w.LumpList {
		if len(l.Name) == 4 && l.Name[0] == 'E' && l.Name[2] == 'M' {
			md, err := w.ParseMap(l.Name)
			if err == nil && md != nil {
				maps = append(maps, MapGroup{Name: l.Name, Data: md})
			}
		}
	}
	return maps
}

// Merge parses multiple WADs and merges them (first WAD wins per lump name).
func Merge(wads []*WAD) *WAD {
	merged := &WAD{
		Lumps:    make(map[string]*Lump),
		LumpList: make([]*Lump, 0),
	}
	for _, w := range wads {
		for _, l := range w.LumpList {
			if _, exists := merged.Lumps[l.Name]; !exists {
				merged.Lumps[l.Name] = l
				merged.LumpList = append(merged.LumpList, l)
			}
		}
	}
	// Data = first WAD's data (for map parsing)
	if len(wads) > 0 {
		merged.Data = wads[0].Data
	}
	return merged
}