// Package engine — DOOMAS game state, player, entities, AI, raycaster.
package engine

import (
	"encoding/json"
	"fmt"
	"math"
	"strings"

	"doomas/pkg/wad"
)

// Player state.
type Player struct {
	X      float64
	Y      float64
	Angle  float64
	Health int
	Ammo   int
	Armor  int
	Keys   string
	Weapon int
	Map    string
	Dead   bool
}

// Entity is a world object (enemy, item, effect).
type Entity struct {
	X, Y     float64
	Sprite   string
	Kind     string // "enemy" or "item"
	Health   int
	Alive    bool
	Frame    int
	FrameTimer float64
	AttackTimer float64
	Pain     int
}

// Game holds all mutable state.
type Game struct {
	WAD      *wad.WAD
	Palette  *wad.Palette
	Player   *Player
	Entities []Entity
	Sprites  map[string]*wad.Sprite // cached parsed sprites
	Sounds   map[string]*wad.Sound  // cached parsed sounds
	Maps     map[string]*wad.MapData
	Textures map[string]*wad.Texture // cached parsed wall textures
	CurrentMap string

	// Raycaster state
	WallGrid   []uint8
	WallTexNames []string // texture name per wall grid cell (parallel to WallGrid)
	GridW      int
	GridH      int
	GridOffX   float64
	GridOffY   float64
	ZBuffer    []float32

	// Input
	KeysDown   map[string]bool
	Fire       bool
	JoyTouch   bool
	JoyX       float64
	JoyY       float64

	// Frame buffer (shared by castRays + renderSprites + renderWeapon)
	FrameData  []byte // RGBA
	FrameW     int
	FrameH     int

	// Weapon
	WeaponNames []string

	// Started
	Started bool
}

const (
	Scale    = 4       // world units per grid cell divisor (64/Scale = 16 units per cell)
	FOV      = math.Pi / 3 // 60 degrees
	MaxDist  = 200     // max ray distance in grid cells
)

// New creates a new Game from a merged WAD.
func New(w *wad.WAD) (*Game, error) {
	pal, err := w.ParsePalette()
	if err != nil {
		return nil, err
	}

	g := &Game{
		WAD:         w,
		Palette:     pal,
		Sprites:     make(map[string]*wad.Sprite),
		Sounds:      make(map[string]*wad.Sound),
		Maps:        make(map[string]*wad.MapData),
		Textures:    make(map[string]*wad.Texture),
		KeysDown:    make(map[string]bool),
		WeaponNames: []string{"PISGA0", "SHTGA0", "CHGGA0", "MISA0", "PLSGA0", "BFGGA0"},
		CurrentMap:  "E1M1",
	}

	g.Player = &Player{
		Health: 100,
		Ammo:   50,
		Armor:  0,
		Keys:   "",
		Weapon: 0,
		Map:    "E1M1",
	}

	// Parse all maps
	for _, mg := range w.ParseAllMaps() {
		g.Maps[mg.Name] = mg.Data
	}

	return g, nil
}

// ParseMapJSON parses the pre-parsed map JSON (from doomas-map.json) and
// populates g.Maps. Used in browser mode where the trimmed WAD lacks map lumps.
func (g *Game) ParseMapJSON(jsonStr string) error {
	// Strip control characters (from DOOM's padded texture names)
	cleaned := strings.Map(func(r rune) rune {
		if r < 32 && r != '\n' && r != '\r' && r != '\t' {
			return -1
		}
		return r
	}, jsonStr)

	// The JSON format is: {"maps":{"E1M1":{"things":[[x,y,angle,type],...],...},...}}
	var wrapper struct {
		Maps map[string]json.RawMessage `json:"maps"`
	}
	if err := json.Unmarshal([]byte(cleaned), &wrapper); err != nil {
		return fmt.Errorf("parse map json wrapper: %w", err)
	}

	for mapName, rawMap := range wrapper.Maps {
		// Parse each field as raw JSON, then convert to the right type
		var mapData struct {
			Things   json.RawMessage `json:"things"`
			Linedefs json.RawMessage `json:"linedefs"`
			SideDefs json.RawMessage `json:"sidedefs"`
			Verts    json.RawMessage `json:"verts"`
			Sectors  json.RawMessage `json:"sectors"`
		}
		if err := json.Unmarshal(rawMap, &mapData); err != nil {
			return fmt.Errorf("parse map %s fields: %w", mapName, err)
		}

		md := &wad.MapData{}

		// Things: [[x, y, angle, type], ...] — all integers
		if len(mapData.Things) > 0 {
			var things [][]int
			if err := json.Unmarshal(mapData.Things, &things); err == nil {
				md.Things = things
			}
		}

		// Linedefs: [[v1, v2, dx, dy, attributes], ...] — all integers
		if len(mapData.Linedefs) > 0 {
			var linedefs [][]int
			if err := json.Unmarshal(mapData.Linedefs, &linedefs); err == nil {
				md.Linedefs = linedefs
			}
		}

		// Verts: [[x, y], ...] — all integers
		if len(mapData.Verts) > 0 {
			var verts [][]int
			if err := json.Unmarshal(mapData.Verts, &verts); err == nil {
				for _, v := range verts {
					if len(v) >= 2 {
						md.Verts = append(md.Verts, [2]int{v[0], v[1]})
					}
				}
			}
		}

		// SideDefs: [["-", 30], ["NUKE24", 0], ...] — mixed string+int
		// Parse as [][]interface{} and convert. Also store texture names.
		if len(mapData.SideDefs) > 0 {
			var sideDefs [][]interface{}
			if err := json.Unmarshal(mapData.SideDefs, &sideDefs); err == nil {
				for _, sd := range sideDefs {
					row := make([]int, len(sd))
					for i, v := range sd {
						if f, ok := v.(float64); ok {
							row[i] = int(f)
						} else {
							row[i] = -1 // string value (texture name) — store as -1
						}
					}
					md.SideDefs = append(md.SideDefs, row)
					// Store the texture name (first element if string)
					texName := ""
					if len(sd) >= 1 {
						if s, ok := sd[0].(string); ok {
							texName = s
						}
					}
					md.SideDefNames = append(md.SideDefNames, texName)
				}
			}
		}

		// Sectors: mixed types [-80, 216, "NUKAGE3", "F_SKY1", ...]
		if len(mapData.Sectors) > 0 {
			var sectors [][]interface{}
			if err := json.Unmarshal(mapData.Sectors, &sectors); err == nil {
				for _, s := range sectors {
					row := make([]int, len(s))
					for i, v := range s {
						if f, ok := v.(float64); ok {
							row[i] = int(f)
						} else {
							row[i] = -1 // string value (texture name)
						}
					}
					md.Sectors = append(md.Sectors, row)
				}
			}
		}

		g.Maps[mapName] = md
	}

	return nil
}

// LoadSprite parses and caches a sprite.
func (g *Game) LoadSprite(name string) (*wad.Sprite, error) {
	if sp, ok := g.Sprites[name]; ok {
		return sp, nil
	}
	sp, err := g.WAD.ParseSprite(name)
	if err != nil {
		return nil, err
	}
	g.Sprites[name] = sp
	return sp, nil
}

// LoadSound parses and caches a sound.
func (g *Game) LoadSound(name string) (*wad.Sound, error) {
	if s, ok := g.Sounds[name]; ok {
		return s, nil
	}
	s, err := g.WAD.ParseSound(name)
	if err != nil {
		return nil, err
	}
	g.Sounds[name] = s
	return s, nil
}

// BuildGrid rasterizes linedefs into a grid for DDA raycasting.
func (g *Game) BuildGrid(mapKey string) {
	md, ok := g.Maps[mapKey]
	if !ok {
		return
	}

	// Bounding box — include vertex AND thing positions
	minX, minY := math.MaxInt32, math.MaxInt32
	maxX, maxY := math.MinInt32, math.MinInt32
	for _, v := range md.Verts {
		if v[0] < minX { minX = v[0] }
		if v[1] < minY { minY = v[1] }
		if v[0] > maxX { maxX = v[0] }
		if v[1] > maxY { maxY = v[1] }
	}
	for _, t := range md.Things {
		if t[0] < minX { minX = t[0] }
		if t[1] < minY { minY = t[1] }
		if t[0] > maxX { maxX = t[0] }
		if t[1] > maxY { maxY = t[1] }
	}

	cellSize := float64(64) / Scale // 32 units per cell
	g.GridW = int(math.Ceil(float64(maxX-minX)/cellSize)) + 10
	g.GridH = int(math.Ceil(float64(maxY-minY)/cellSize)) + 10
	g.GridOffX = float64(minX) / cellSize
	g.GridOffY = float64(minY) / cellSize
	g.WallGrid = make([]uint8, g.GridW*g.GridH)
	g.WallTexNames = make([]string, g.GridW*g.GridH)

	// Rasterize linedefs (Bresenham)
	for _, ld := range md.Linedefs {
		if ld[0] < 0 || ld[1] < 0 || ld[0] >= len(md.Verts) || ld[1] >= len(md.Verts) {
			continue
		}
		v1 := md.Verts[ld[0]]
		v2 := md.Verts[ld[1]]

		// Get texture name from front side definition
		// Linedef format: [v1, v2, dx, dy, attrs, frontSide, backSide]
		// Front side is at index 5 (if present), not index 2.
		texName := "STARTAN3" // fallback
		frontSideIdx := -1
		if len(ld) >= 6 {
			frontSideIdx = ld[5]
		}
		if frontSideIdx >= 0 && frontSideIdx < len(md.SideDefNames) {
			name := md.SideDefNames[frontSideIdx]
			if name != "" && name != "-" {
				texName = name
			}
		}

		x0 := int(math.Floor((float64(v1[0]) - g.GridOffX*cellSize) / cellSize))
		y0 := int(math.Floor((float64(v1[1]) - g.GridOffY*cellSize) / cellSize))
		x1 := int(math.Floor((float64(v2[0]) - g.GridOffX*cellSize) / cellSize))
		y1 := int(math.Floor((float64(v2[1]) - g.GridOffY*cellSize) / cellSize))

		dx := int(math.Abs(float64(x1 - x0)))
		dy := int(math.Abs(float64(y1 - y0)))
		sx := 1; if x0 > x1 { sx = -1 }
		sy := 1; if y0 > y1 { sy = -1 }
		err := dx - dy
		guard := 0
		for guard < 10000 {
			if x0 >= 0 && x0 < g.GridW && y0 >= 0 && y0 < g.GridH {
				idx := y0*g.GridW+x0
				g.WallGrid[idx] = 1
				g.WallTexNames[idx] = texName
			}
			if x0 == x1 && y0 == y1 { break }
			e2 := 2 * err
			if e2 > -dy { err -= dy; x0 += sx }
			if e2 < dx { err += dx; y0 += sy }
			guard++
		}
	}
}

// IsWall checks if a grid cell is a wall.
func (g *Game) IsWall(gx, gy int) bool {
	if gx < 0 || gx >= g.GridW || gy < 0 || gy >= g.GridH {
		return true
	}
	return g.WallGrid[gy*g.GridW+gx] > 0
}

// BuildTextureCache parses wall textures from the WAD.
// DOOM patches are column-based: each column is height pixels terminated by 0xFF.
// Only accepts reasonable-sized patches (16-256 pixels wide/tall).
func (g *Game) BuildTextureCache() {
	// Parse TEXTURE1 composites first — these are the real wall textures.
	texDefs, err := g.WAD.ParseTexture1()
	if err == nil {
		for _, def := range texDefs {
			if def.Width <= 0 || def.Height <= 0 || len(def.Patches) == 0 {
				continue
			}
			// Allocate composite texture
			data := make([]byte, def.Width*def.Height)
			// Fill with a default (transparent/magenta marker = 0)
			for i := range data {
				data[i] = 0
			}
			// Draw each patch into the composite
			for _, patch := range def.Patches {
				pt, err := g.WAD.ParsePatch(patch.Name)
				if err != nil {
					continue // patch missing from WAD
				}
				for py := 0; py < pt.Height; py++ {
					for px := 0; px < pt.Width; px++ {
						tx := patch.OriginX + px
						ty := patch.OriginY + py
						if tx >= 0 && tx < def.Width && ty >= 0 && ty < def.Height {
							data[ty*def.Width+tx] = pt.Data[py*pt.Width+px]
						}
					}
				}
			}
			g.Textures[def.Name] = &wad.Texture{
				Width:  def.Width,
				Height: def.Height,
				Data:   data,
			}
		}
	}

	// Also cache standalone patches that aren't already in TEXTURE1.
	for _, l := range g.WAD.LumpList {
		if len(l.Data) < 8 {
			continue
		}
		if l.Name == "PLAYPAL" || l.Name == "TEXTURE1" || l.Name == "STBAR" {
			continue
		}
		if _, exists := g.Textures[l.Name]; exists {
			continue // already have it from TEXTURE1
		}
		// Check if it looks like a patch: first 2 bytes = width (int16 LE), next 2 = height
		w := int(int16(l.Data[0]) | int16(l.Data[1])<<8)
		h := int(int16(l.Data[2]) | int16(l.Data[3])<<8)
		if w < 16 || w > 256 || h < 16 || h > 256 {
			continue
		}

		// Parse column-based patch data
		data := make([]byte, w*h)
		colStart := 8
		for col := 0; col < w; col++ {
			offset := colStart
			for row := 0; row < h && offset < len(l.Data); row++ {
				val := l.Data[offset]
				if val == 0xFF {
					break
				}
				data[row*w+col] = val
				offset++
			}
			colStart = offset + 1
		}

		g.Textures[l.Name] = &wad.Texture{Width: w, Height: h, Data: data}
	}
}

// GetWallTexture returns a texture by name, or generates a synthetic
// procedural texture based on the name. All columns of the same wall cell
// get the same texture (no stripes).
func (g *Game) GetWallTexture(name string) *wad.Texture {
	if tex, ok := g.Textures[name]; ok {
		return tex
	}
	// Generate a synthetic texture from the name hash.
	// This gives consistent, varied textures without needing DOOM patch data.
	tex := g.syntheticTexture(name)
	g.Textures[name] = tex // cache it
	return tex
}

// debugLog logs a message from Go to the JS console (WASM only).
var debugLog func(string)

func init() {
	// Will be set by main.go if console is available
}

// syntheticTexture generates a procedural wall texture from a name hash.
// Uses the DOOM palette to create brick/stone/metal patterns.
func (g *Game) syntheticTexture(name string) *wad.Texture {
	// Hash the name for deterministic variation
	h := 0
	for i := 0; i < len(name); i++ {
		h = h*131 + int(name[i])
	}
	if h < 0 {
		h = -h
	}

	// Texture dimensions: 64x128 (standard DOOM wall size)
	w, h2 := 64, 128
	data := make([]byte, w*h2)

	// Pick a base color from the palette based on the hash
	// Palette indices: 0-31 = browns/grays, 32-63 = greens, 64-95 = blues,
	// 96-127 = grays, 128-159 = reds, 160-191 = yellows, etc.
	baseIdx := 16 + (h % 48) // indices 16-63: browns, greens, some grays

	// Pattern type: 0=brick, 1=stone, 2=metal, 3=wood
	pattern := h % 4

	for y := 0; y < h2; y++ {
		for x := 0; x < w; x++ {
			var pix int
			switch pattern {
			case 0: // Brick pattern
				row := y / 8
				_ = row
				offset := (row % 2) * 8 // alternating offset
				mortar := (y%8 == 0) || ((x+offset)%16 == 0)
				if mortar {
					pix = baseIdx + 8 // lighter mortar
				} else {
					pix = baseIdx // brick color
					// Add some variation
					noise := ((x*7 + y*13 + h) % 5) - 2
					if noise > 0 && pix+noise < 255 {
						pix += noise
					}
				}
			case 1: // Stone pattern
				// Irregular blocks
				bx := (x / 12) % 3
				by := (y / 10) % 3
				blockHash := (bx*17 + by*31 + h) % 7
				pix = baseIdx + int(blockHash) - 3
				if pix < 0 {
					pix = 0
				}
				// Add mortar lines
				if x%12 == 0 || y%10 == 0 {
					pix = baseIdx + 6
				}
			case 2: // Metal/rivets pattern
				// Horizontal bands with rivets
				band := y % 16
				if band < 2 || band > 13 {
					pix = baseIdx + 4 // band edge
				} else {
					pix = baseIdx
					// Rivets at regular intervals
					rivetX := x % 16
					rivetY := y % 16
					if (rivetX == 4 || rivetX == 12) && (rivetY == 4 || rivetY == 12) {
						pix = baseIdx + 8 // rivet highlight
					}
				}
			case 3: // Wood grain pattern
				// Vertical grain lines
				grain := (x*3 + h/7) % 8
				pix = baseIdx
				if grain < 2 {
					pix = baseIdx - 2 // darker grain
				} else if grain > 6 {
					pix = baseIdx + 2 // lighter grain
				}
				// Add knots
				knotX := (x + h/3) % 32
				knotY := (y + h/5) % 48
				if knotX < 4 && knotY < 4 {
					pix = baseIdx - 4
				}
			}

			if pix < 0 {
				pix = 0
			}
			if pix > 255 {
				pix = 255
			}
			data[y*w+x] = byte(pix)
		}
	}

	return &wad.Texture{Width: w, Height: h2, Data: data}
}

func abs(x int) int {
	if x < 0 {
		return -x
	}
	return x
}

// SpawnEntities places things from the map into the entity list.
func (g *Game) SpawnEntities(mapKey string) {
	md, ok := g.Maps[mapKey]
	if !ok { return }
	g.Entities = g.Entities[:0]

	for _, t := range md.Things {
		x, y, _, typ := t[0], t[1], t[2], t[3]
		var sprite, kind string
		hp := 60

		switch {
		case typ == 1:
			continue // player start
		case typ >= 2 && typ <= 5:
			sprite, kind, hp = "TROOA1", "enemy", 60
		case typ == 6:
			sprite, kind, hp = "SARGA1", "enemy", 80
		case typ == 7 || typ == 8:
			sprite, kind, hp = "SPOSA1", "enemy", 300
		case typ == 9 || typ == 10:
			sprite, kind, hp = "PUNGA0", "enemy", 400
		case typ == 11:
			sprite, kind, hp = "CYBRA1", "enemy", 600
		case typ == 12:
			sprite, kind, hp = "BOSSA1", "enemy", 700
		case typ == 13:
			sprite, kind, hp = "TROOA1", "enemy", 50
		case typ == 14:
			sprite, kind, hp = "PUNGA0", "enemy", 550
		case typ == 15 || typ == 16:
			sprite, kind, hp = "POSSA1", "enemy", 250
		case typ == 17:
			sprite, kind, hp = "SPOSA1", "enemy", 450
		case typ == 24:
			sprite, kind, hp = "TROOA1", "enemy", 60
		case typ == 48:
			sprite, kind, hp = "TROOA1", "enemy", 20
		// Items
		case typ == 2001:
			sprite, kind = "CLIPA0", "item"
		case typ == 2002:
			sprite, kind = "SHELA0", "item"
		case typ == 2003:
			sprite, kind = "ROCKA0", "item"
		case typ == 2005:
			sprite, kind = "CELLA0", "item"
		case typ == 2006:
			sprite, kind = "SHELA0", "item"
		case typ == 2007:
			sprite, kind = "SHELA0", "item"
		case typ == 2008:
			sprite, kind = "CHGGA0", "item"
		case typ == 2011:
			sprite, kind = "STIMA0", "item"
		case typ == 2012:
			sprite, kind = "MEDIA0", "item"
		case typ == 2013:
			sprite, kind = "BPAKA0", "item"
		case typ == 2014:
			sprite, kind = "MISA0", "item"
		case typ == 2015:
			sprite, kind = "PLSGA0", "item"
		case typ == 2018:
			sprite, kind = "BPAKA0", "item"
		case typ == 2019:
			sprite, kind = "BFGGA0", "item"
		case typ == 2028:
			sprite, kind = "PINVA0", "item"
		case typ == 2035:
			sprite, kind = "ARM1A0", "item"
		case typ == 2046:
			sprite, kind = "ARM2A0", "item"
		case typ == 2048:
			sprite, kind = "BON1A0", "item"
		case typ == 2049:
			sprite, kind = "BON2A0", "item"
		case typ == 3001:
			sprite, kind = "RKEYA0", "item"
		case typ == 3004:
			sprite, kind = "YSKUA0", "item"
		default:
			continue
		}

		g.Entities = append(g.Entities, Entity{
			X:    float64(x) / 64,
			Y:    float64(y) / 64,
			Sprite: sprite,
			Kind: kind,
			Health: hp,
			Alive: true,
		})
	}
}

// PlacePlayer puts the player at the first player-start thing.
func (g *Game) PlacePlayer() {
	md, ok := g.Maps[g.Player.Map]
	if !ok { return }
	for _, t := range md.Things {
		if t[3] == 1 {
			g.Player.X = float64(t[0]) / 64
			g.Player.Y = float64(t[1]) / 64
			g.Player.Angle = float64(t[2]) * (math.Pi / 32) // DOOM angle unit = 5 degrees
			
			// Nudge out of walls if needed
			cellSize := float64(64) / Scale
			collides := func(x, y float64) bool {
				gx := int(math.Floor((x - g.GridOffX*cellSize) / cellSize))
				gy := int(math.Floor((y - g.GridOffY*cellSize) / cellSize))
				return g.IsWall(gx, gy)
			}
			if collides(g.Player.X, g.Player.Y) {
				// Try nudging in 8 directions
				for _, angle := range []float64{0, math.Pi/4, math.Pi/2, 3*math.Pi/4, math.Pi, 5*math.Pi/4, 3*math.Pi/2, 7*math.Pi/4} {
					for _, dist := range []float64{0.5, 1.0, 2.0, 4.0} {
						nx := g.Player.X + math.Cos(angle)*dist
						ny := g.Player.Y + math.Sin(angle)*dist
						if !collides(nx, ny) {
							g.Player.X = nx
							g.Player.Y = ny
							break
						}
					}
				}
			}
			return
		}
	}
	// Fallback: center of first sector
	g.Player.X = 0
	g.Player.Y = 0
	g.Player.Angle = 0
}

// Update runs one game tick: input, movement, AI, fire.
func (g *Game) Update(dt float64) {
	// Movement
	moveSpeed := 3.5
	turnSpeed := 2.2
	cellSize := float64(64) / Scale

	inputFwd := 0.0
	inputTurn := 0.0

	if g.KeysDown["ArrowUp"] || g.KeysDown["KeyW"] {
		inputFwd = 1
	} else if g.KeysDown["ArrowDown"] || g.KeysDown["KeyS"] {
		inputFwd = -1
	} else if !g.JoyTouch {
		inputFwd = 0
	}

	if g.KeysDown["ArrowLeft"] || g.KeysDown["KeyA"] {
		inputTurn = -1
	} else if g.KeysDown["ArrowRight"] || g.KeysDown["KeyD"] {
		inputTurn = 1
	} else if !g.JoyTouch {
		inputTurn = 0
	}

	// Joystick
	if g.JoyTouch {
		inputFwd = g.JoyY
		inputTurn = g.JoyX
	}

	// Movement with collision
	newX := g.Player.X + math.Cos(g.Player.Angle)*inputFwd*moveSpeed*dt
	newY := g.Player.Y + math.Sin(g.Player.Angle)*inputFwd*moveSpeed*dt

	// Helper: check if a world position collides with a wall
	collides := func(x, y float64) bool {
		gx := int(math.Floor((x - g.GridOffX*cellSize) / cellSize))
		gy := int(math.Floor((y - g.GridOffY*cellSize) / cellSize))
		return g.IsWall(gx, gy)
	}

	// Try X movement only
	if !collides(newX, g.Player.Y) {
		g.Player.X = newX
	}
	// Try Y movement only (slide along walls)
	if !collides(g.Player.X, newY) {
		g.Player.Y = newY
	}

	g.Player.Angle += inputTurn * turnSpeed * dt

	// Fire
	if g.Fire {
		g.Fire = false
		g.playerFire()
	}

	// Entity AI
	for i := range g.Entities {
		e := &g.Entities[i]
		if !e.Alive { continue }
		if e.Pain > 0 { e.Pain-- }

		dx := g.Player.X - e.X
		dy := g.Player.Y - e.Y
		dist := math.Sqrt(dx*dx + dy*dy)

		if e.Kind == "enemy" && dist < 8 && dist > 2.0 {
			speed := 1.5
			nx := e.X + (dx/dist)*speed*dt
			ny := e.Y + (dy/dist)*speed*dt
			gx := int(math.Floor((nx-g.GridOffX*cellSize)/cellSize))
			gy := int(math.Floor((ny-g.GridOffY*cellSize)/cellSize))
			if !g.IsWall(gx, gy) {
				e.X = nx
				e.Y = ny
			} else {
				// Wall avoidance: try sliding along the wall
				// Try X-only movement
				nxOnly := e.X + (dx/dist)*speed*dt
				gxOnly := int(math.Floor((nxOnly-g.GridOffX*cellSize)/cellSize))
				gyOnly := int(math.Floor((e.Y-g.GridOffY*cellSize)/cellSize))
				if !g.IsWall(gxOnly, gyOnly) {
					e.X = nxOnly
				}
				// Try Y-only movement
				nyOnly := e.Y + (dy/dist)*speed*dt
				gxY := int(math.Floor((e.X-g.GridOffX*cellSize)/cellSize))
				gyY := int(math.Floor((nyOnly-g.GridOffY*cellSize)/cellSize))
				if !g.IsWall(gxY, gyY) {
					e.Y = nyOnly
				}
			}
		}

		if e.Kind == "enemy" && dist < 2.5 {
			e.AttackTimer -= dt
			if e.AttackTimer <= 0 {
				e.AttackTimer = 2.0 // slower attack rate
				dmg := 5 // reduced damage
				if e.Sprite == "BOSSA1" { dmg = 10 }
				if e.Sprite == "CYBRA1" { dmg = 12 }
				g.Player.Health -= dmg
				if g.Player.Health < 0 { g.Player.Health = 0 }
			}
		}

		// Animation
		e.FrameTimer += dt
		if e.FrameTimer > 0.2 {
			e.FrameTimer = 0
			e.Frame = (e.Frame + 1) % 4
		}
	}
}

// playerFire fires the current weapon.
func (g *Game) playerFire() {
	if g.Player.Ammo <= 0 { return }
	g.Player.Ammo--

	bestDist := 2.0
	bestIdx := -1
	for i, e := range g.Entities {
		if !e.Alive || e.Kind != "enemy" { continue }
		dx := e.X - g.Player.X
		dy := e.Y - g.Player.Y
		dist := math.Sqrt(dx*dx + dy*dy)
		if dist > bestDist { continue }
		ang := math.Atan2(dy, dx) - g.Player.Angle
		for ang > math.Pi { ang -= 2*math.Pi }
		for ang < -math.Pi { ang += 2*math.Pi }
		if math.Abs(ang) < 0.3 {
			if bestIdx == -1 || dist < bestDist {
				bestIdx = i
				bestDist = dist
			}
		}
	}

	if bestIdx >= 0 {
		e := &g.Entities[bestIdx]
		e.Health -= 20 + g.randInt(15)
		e.Pain = 3
		if e.Health <= 0 {
			e.Alive = false
		}
	}
}

func (g *Game) randInt(max int) int {
	// Simple pseudo-random using entity count + player position as seed
	seed := len(g.Entities)*7 + int(g.Player.X*100) + 13
	return seed % max
}

// CastRays performs DDA raycasting and writes to FrameData.
func (g *Game) CastRays() {
	if g.FrameData == nil {
		g.FrameData = make([]byte, g.FrameW*g.FrameH*4)
	}
	data := g.FrameData

	for x := 0; x < g.FrameW; x++ {
		rayAngle := g.Player.Angle + (float64(x)/float64(g.FrameW)-0.5)*FOV
		rdx := math.Cos(rayAngle)
		rdy := math.Sin(rayAngle)

		cellSize := float64(64) / Scale
		mapX := int(math.Floor((g.Player.X-g.GridOffX*cellSize)/cellSize))
		mapY := int(math.Floor((g.Player.Y-g.GridOffY*cellSize)/cellSize))

		deltaDistX := math.Abs(1 / (rdx + 1e-6))
		deltaDistY := math.Abs(1 / (rdy + 1e-6))

		stepX, stepY := 1, 1
		sideDistX, sideDistY := 0.0, 0.0

		if rdx < 0 {
			stepX = -1
			sideDistX = (g.Player.X/cellSize - float64(mapX)) * deltaDistX
		} else {
			sideDistX = (float64(mapX+1) - g.Player.X/cellSize) * deltaDistX
		}
		if rdy < 0 {
			stepY = -1
			sideDistY = (g.Player.Y/cellSize - float64(mapY)) * deltaDistY
		} else {
			sideDistY = (float64(mapY+1) - g.Player.Y/cellSize) * deltaDistY
		}

		hit := false
		side := 0
		guard := 0
		for !hit && guard < 200 {
			if sideDistX < sideDistY {
				sideDistX += deltaDistX
				mapX += stepX
				side = 0
			} else {
				sideDistY += deltaDistY
				mapY += stepY
				side = 1
			}
			if g.IsWall(mapX, mapY) { hit = true }
			if mapX < 0 || mapX >= g.GridW || mapY < 0 || mapY >= g.GridH { hit = true }
			guard++
		}

		var dist float64
		if side == 0 {
			dist = (float64(mapX) - g.Player.X/cellSize - float64(1-stepX)/2) / rdx
		} else {
			dist = (float64(mapY) - g.Player.Y/cellSize - float64(1-stepY)/2) / rdy
		}
		if dist < 0.01 { dist = 0.01 }

		if x < len(g.ZBuffer) { g.ZBuffer[x] = float32(dist) }

		lineH := int(float64(g.FrameH) / dist)
		drawStart := (g.FrameH - lineH) / 2
		drawEnd := drawStart + lineH

		// Wall texture X
		var wallX float64
		if side == 0 {
			wallX = g.Player.Y/cellSize + dist*rdy
		} else {
			wallX = g.Player.X/cellSize + dist*rdx
		}
		wallX -= math.Floor(wallX)

		shade := math.Max(0.15, math.Min(1.0, 1.2-dist/20))
		if side == 1 { shade *= 0.7 }

		// Pick wall texture by grid position — use actual texture name from side definitions
		texName := "STARTAN3" // fallback
		if mapX >= 0 && mapX < g.GridW && mapY >= 0 && mapY < g.GridH {
			idx := mapY*g.GridW+mapX
			if idx < len(g.WallTexNames) && g.WallTexNames[idx] != "" {
				texName = g.WallTexNames[idx]
			}
		}
		tex := g.GetWallTexture(texName)
		var texW, texH int
		if tex != nil {
			texW = tex.Width
			texH = tex.Height
		}

		// Debug: log first few rays
		if x < 3 {
			fmt.Printf("ray %d: hit=%v side=%d mapX=%d mapY=%d dist=%.1f texName=%s tex=%v texW=%d drawStart=%d drawEnd=%d lineH=%d\n",
				x, hit, side, mapX, mapY, dist, texName, tex != nil, texW, drawStart, drawEnd, lineH)
		}

		for y := 0; y < g.FrameH; y++ {
			idx := (y*g.FrameW + x) * 4
			if y >= drawStart && y < drawEnd {
				var pix int
				if tex != nil && texW > 0 && texH > 0 {
					texX := int(wallX * float64(texW))
					texY := int(float64(y-drawStart) / float64(drawEnd-drawStart) * float64(texH))
					if texX >= 0 && texX < texW && texY >= 0 && texY < texH {
						pix = int(tex.Data[texY*texW+texX])
					} else {
						pix = 16
					}
				} else {
					pix = 16
				}
				c := g.Palette[pix]
				data[idx] = byte(float64(c[0]) * shade)
				data[idx+1] = byte(float64(c[1]) * shade)
				data[idx+2] = byte(float64(c[2]) * shade)
				data[idx+3] = 255
			} else if y < g.FrameH/2 {
				// Sky
				t := float64(y) / float64(g.FrameH/2)
				data[idx] = byte(8 + t*15)
				data[idx+1] = byte(4 + t*10)
				data[idx+2] = byte(18 + t*35)
				data[idx+3] = 255
			} else {
				// Floor
				t := float64(y-g.FrameH/2) / float64(g.FrameH/2)
				data[idx] = byte(25 + t*30)
				data[idx+1] = byte(22 + t*28)
				data[idx+2] = byte(20 + t*25)
				data[idx+3] = 255
			}
		}
	}
}

// RenderSprites draws billboard sprites with z-buffer occlusion.
func (g *Game) RenderSprites() {
	if g.FrameData == nil { return }
	data := g.FrameData

	type visEntity struct {
		e    *Entity
		dist float64
		a    float64
	}
	var visible []visEntity

	for i := range g.Entities {
		e := &g.Entities[i]
		if !e.Alive { continue }
		dx := e.X - g.Player.X
		dy := e.Y - g.Player.Y
		dist := math.Sqrt(dx*dx + dy*dy)
		if dist < 0.3 { continue }
		ang := math.Atan2(dy, dx) - g.Player.Angle
		for ang > math.Pi { ang -= 2*math.Pi }
		for ang < -math.Pi { ang += 2*math.Pi }
		if math.Abs(ang) > FOV*0.7 { continue }
		visible = append(visible, visEntity{e, dist, ang})
	}

	// Sort back to front
	for i := range visible {
		for j := i + 1; j < len(visible); j++ {
			if visible[j].dist > visible[i].dist {
				visible[i], visible[j] = visible[j], visible[i]
			}
		}
	}

	for _, v := range visible {
		sp, err := g.LoadSprite(v.e.Sprite)
		if err != nil { continue }

		screenX := int(float64(g.FrameW)/2 + math.Tan(v.a)*(float64(g.FrameW)/2)/math.Tan(FOV/2))
		spriteH := int(float64(g.FrameH) / v.dist * 0.8)
		spriteW := int(float64(spriteH) * float64(sp.Width) / float64(sp.Height))
		drawStartY := int(float64(g.FrameH)/2 - float64(spriteH)/2 + float64(spriteH)*0.1)
		drawStartX := screenX - spriteW/2

		zIdx := screenX
		if zIdx < 0 { zIdx = 0 }
		if zIdx >= len(g.ZBuffer) { zIdx = len(g.ZBuffer) - 1 }
		// Only occlude by wall if the wall is at a reasonable distance.
		// When the player is inside/near a wall cell, z-buffer is ~0 and
		// would occlude everything. Skip the check in that case.
		wallDist := float64(g.ZBuffer[zIdx])
		if wallDist > 0.5 && v.dist > wallDist+0.3 { continue }

		shade := math.Max(0.2, math.Min(1.0, 1.2-v.dist/20))
		painFlash := v.e.Pain > 0

		for sx := 0; sx < spriteW; sx++ {
			px := drawStartX + sx
			if px < 0 || px >= g.FrameW { continue }
			col := int(float64(sx) * float64(sp.Width) / float64(spriteW))
			if col < 0 || col >= sp.Width { continue }
			pixels := sp.Columns[col]
			if pixels == nil { continue }
			for sy := 0; sy < spriteH; sy++ {
				py := drawStartY + sy
				if py < 0 || py >= g.FrameH { continue }
				row := int(float64(sy) * float64(sp.Height) / float64(spriteH))
				if row >= len(pixels) { continue }
				pix := pixels[row]
				if pix == 0 { continue }
				idx := (py*g.FrameW + px) * 4
				if painFlash {
					data[idx] = 255
					data[idx+1] = 200
					data[idx+2] = 200
				} else {
					c := g.Palette[pix]
					data[idx] = byte(float64(c[0]) * shade)
					data[idx+1] = byte(float64(c[1]) * shade)
					data[idx+2] = byte(float64(c[2]) * shade)
				}
				data[idx+3] = 255
			}
		}
	}
}

// grinchRemap returns a palette index remapped toward green for the Grinch weapon.
// DOOM palette greens are at indices 112-125. Map brown/red indices (1-15) to greens.
func grinchRemap(pix byte) byte {
	if pix == 0 {
		return 0 // transparent
	}
	if pix <= 15 {
		// Map to green range: 112 + (pix % 14)
		g := 112 + int(pix)%14
		if g > 125 {
			g = 125
		}
		return byte(g)
	}
	if pix <= 31 {
		// Darker greens for shadow tones
		g := 112 + int(pix-16)%14
		if g > 125 {
			g = 125
		}
		return byte(g)
	}
	return pix // keep other indices
}

// RenderWeapon draws the player's weapon at the bottom of the screen.
func (g *Game) RenderWeapon() {
	if g.FrameData == nil { return }
	data := g.FrameData

	wname := g.WeaponNames[g.Player.Weapon]
	if g.Player.Weapon >= len(g.WeaponNames) { wname = "PISGA0" }
	wp, err := g.LoadSprite(wname)
	if err != nil { return }

	scale := int(float64(g.FrameH) / 3.5)
	dw := int(float64(scale) * float64(wp.Width) / float64(wp.Height))
	dh := scale
	dx := g.FrameW/2 - dw/2
	dy := g.FrameH - dh

	for x := 0; x < dw; x++ {
		px := dx + x
		if px < 0 || px >= g.FrameW { continue }
		col := int(float64(x) * float64(wp.Width) / float64(dw))
		if col < 0 || col >= wp.Width { continue }
		pixels := wp.Columns[col]
		if pixels == nil { continue }
		for y := 0; y < dh; y++ {
			py := dy + y
			if py < 0 || py >= g.FrameH { continue }
			row := int(float64(y) * float64(wp.Height) / float64(dh))
			if row >= len(pixels) { continue }
			pix := grinchRemap(pixels[row])
			if pix == 0 { continue }
			idx := (py*g.FrameW + px) * 4
			c := g.Palette[pix]
			data[idx] = c[0]
			data[idx+1] = c[1]
			data[idx+2] = c[2]
			data[idx+3] = 255
		}
	}
}

// Sign returns +1.0 or -1.0.
func sign(f float64) float64 {
	if f > 0 { return 1.0 }
	return -1.0
}