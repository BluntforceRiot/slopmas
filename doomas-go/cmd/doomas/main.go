//go:build js

package main

import (
	"encoding/base64"
	"fmt"
	"math"
	"syscall/js"

	"doomas/pkg/engine"
	"doomas/pkg/wad"
)

var globalGame *engine.Game

func jsInit(this js.Value, args []js.Value) interface{} {
	wadB64 := ""
	mapJson := ""
	if len(args) > 0 {
		wadB64 = args[0].String()
	}
	if len(args) > 1 {
		mapJson = args[1].String()
	}
	if wadB64 == "" {
		return -5
	}
	decoded, err := base64.StdEncoding.DecodeString(wadB64)
	if err != nil {
		return -4
	}
	w, err := wad.Parse(decoded)
	if err != nil {
		return -1
	}
	g, err := engine.New(w)
	if err != nil {
		return -2
	}
	globalGame = g
	globalGame.Started = true
	globalGame.FrameW = 320
	globalGame.FrameH = 200
	globalGame.FrameData = make([]byte, 320*200*4)
	globalGame.ZBuffer = make([]float32, 320)

	// Parse map JSON if provided (browser mode — maps aren't in the trimmed WAD)
	if mapJson != "" {
		if err := g.ParseMapJSON(mapJson); err != nil {
			return -3
		}
	}

	// Build the first map and spawn entities
	if len(globalGame.Maps) > 0 {
		mapName := "E1M1"
		if _, ok := globalGame.Maps["E1M1"]; !ok {
			for name := range globalGame.Maps {
				mapName = name
				break
			}
		}
		globalGame.BuildGrid(mapName)
		globalGame.SpawnEntities(mapName)
		globalGame.PlacePlayer()
	}

	// Build texture cache for wall rendering
	globalGame.BuildTextureCache()

	// Debug: log texture cache state and wall tex names
	js.Global().Get("console").Call("log",
		"Texture cache:", len(globalGame.Textures), "textures;",
		"WallTexNames populated:", countNonEmpty(globalGame.WallTexNames),
		"WallGrid walls:", countWalls(globalGame.WallGrid),
		"SideDefNames:", len(globalGame.Maps["E1M1"].SideDefNames) > 0)

	return 0
}

func countNonEmpty(ss []string) int {
	n := 0
	for _, s := range ss {
		if s != "" {
			n++
		}
	}
	return n
}

func countWalls(g []uint8) int {
	n := 0
	for _, v := range g {
		if v > 0 {
			n++
		}
	}
	return n
}

func jsTick(this js.Value, args []js.Value) interface{} {
	if globalGame == nil || !globalGame.Started {
		return js.Null()
	}
	dt := 0.016
	if len(args) > 0 {
		dt = args[0].Float()
	}
	globalGame.Update(dt)
	return js.Null()
}

func jsRender(this js.Value, args []js.Value) interface{} {
	if globalGame == nil {
		return js.Null()
	}
	globalGame.CastRays()
	globalGame.RenderSprites()
	globalGame.RenderWeapon()
	return js.Null()
}

func jsGetFrameData(this js.Value, args []js.Value) interface{} {
	if globalGame == nil || globalGame.FrameData == nil {
		return js.Null()
	}
	buf := js.Global().Get("Uint8Array").New(len(globalGame.FrameData))
	js.CopyBytesToJS(buf, globalGame.FrameData)
	return buf
}

func jsGetFrameW(this js.Value, args []js.Value) interface{} {
	if globalGame == nil {
		return 320
	}
	return globalGame.FrameW
}

func jsGetFrameH(this js.Value, args []js.Value) interface{} {
	if globalGame == nil {
		return 200
	}
	return globalGame.FrameH
}

func jsKeyDown(this js.Value, args []js.Value) interface{} {
	if globalGame == nil {
		return js.Null()
	}
	globalGame.KeysDown[args[0].String()] = true
	return js.Null()
}

func jsKeyUp(this js.Value, args []js.Value) interface{} {
	if globalGame == nil {
		return js.Null()
	}
	globalGame.KeysDown[args[0].String()] = false
	return js.Null()
}

func jsFire(this js.Value, args []js.Value) interface{} {
	if globalGame == nil {
		return js.Null()
	}
	globalGame.Fire = true
	return js.Null()
}

func jsSetJoystick(this js.Value, args []js.Value) interface{} {
	if globalGame == nil {
		return js.Null()
	}
	globalGame.JoyTouch = true
	globalGame.JoyX = args[0].Float()
	globalGame.JoyY = args[1].Float()
	return js.Null()
}

func jsClearJoystick(this js.Value, args []js.Value) interface{} {
	if globalGame == nil {
		return js.Null()
	}
	globalGame.JoyTouch = false
	return js.Null()
}

func jsGetHealth(this js.Value, args []js.Value) interface{} {
	if globalGame == nil {
		return 100
	}
	return globalGame.Player.Health
}

func jsGetAmmo(this js.Value, args []js.Value) interface{} {
	if globalGame == nil {
		return 50
	}
	return globalGame.Player.Ammo
}

func jsGetEntityCount(this js.Value, args []js.Value) interface{} {
	if globalGame == nil {
		return 0
	}
	return len(globalGame.Entities)
}

func jsSetViewport(this js.Value, args []js.Value) interface{} {
	if globalGame == nil {
		return js.Null()
	}
	w := args[0].Int()
	h := args[1].Int()
	globalGame.FrameW = w
	globalGame.FrameH = h
	globalGame.FrameData = make([]byte, w*h*4)
	globalGame.ZBuffer = make([]float32, w)
	return js.Null()
}

// jsGetFacePixels returns the PLAYA1 sprite columns as a JS object for face rendering.
func jsGetFacePixels(this js.Value, args []js.Value) interface{} {
	if globalGame == nil {
		return js.Null()
	}
	sp, err := globalGame.LoadSprite("PLAYA1")
	if err != nil {
		return js.Null()
	}
	// Return width, height, and column data as a flat array
	// Each column: length + pixels
	result := js.ValueOf(map[string]interface{}{
		"w": sp.Width,
		"h": sp.Height,
	})
	cols := make([]interface{}, sp.Width)
	for i := 0; i < sp.Width; i++ {
		col := sp.Columns[i]
		if col == nil {
			cols[i] = []interface{}{}
			continue
		}
		pixels := make([]interface{}, len(col))
		for j, p := range col {
			pixels[j] = int(p)
		}
		cols[i] = pixels
	}
	result.Set("cols", js.ValueOf(cols))
	return result
}

func jsDebugSprites(this js.Value, args []js.Value) interface{} {
	if globalGame == nil {
		return "no game"
	}
	tests := []string{"PISGA0", "PLAYA1", "TROOA1", "CYBRA1", "BOSSA1"}
	results := ""
	for _, name := range tests {
		_, err := globalGame.LoadSprite(name)
		if err != nil {
			results += name + ": ERR(" + err.Error() + ") "
		} else {
			results += name + ": OK "
		}
	}
	results += "| entities: "
	for i := 0; i < len(globalGame.Entities) && i < 5; i++ {
		e := &globalGame.Entities[i]
		results += e.Sprite + " "
	}
	results += fmt.Sprintf("| player: (%.1f, %.1f) angle=%.2f", globalGame.Player.X, globalGame.Player.Y, globalGame.Player.Angle)
	// Debug: check if player position collides
	cellSize := float64(64) / 4 // Scale=4
	gx := int(math.Floor((globalGame.Player.X - globalGame.GridOffX*cellSize) / cellSize))
	gy := int(math.Floor((globalGame.Player.Y - globalGame.GridOffY*cellSize) / cellSize))
	results += fmt.Sprintf(" gridCell=(%d,%d) isWall=%v gridW=%d gridH=%d", gx, gy, globalGame.IsWall(gx, gy), globalGame.GridW, globalGame.GridH)
	// Check what happens with movement
	newX := globalGame.Player.X + math.Cos(globalGame.Player.Angle)*3.5*0.016
	newY := globalGame.Player.Y + math.Sin(globalGame.Player.Angle)*3.5*0.016
	ngx := int(math.Floor((newX - globalGame.GridOffX*cellSize) / cellSize))
	ngy := int(math.Floor((newY - globalGame.GridOffY*cellSize) / cellSize))
	results += fmt.Sprintf(" fwd->(%d,%d) wall=%v", ngx, ngy, globalGame.IsWall(ngx, ngy))
	// Debug sprite rendering: check first entity's projection
	if len(globalGame.Entities) > 0 {
		e := &globalGame.Entities[0]
		dx := e.X - globalGame.Player.X
		dy := e.Y - globalGame.Player.Y
		dist := math.Sqrt(dx*dx + dy*dy)
		ang := math.Atan2(dy, dx) - globalGame.Player.Angle
		for ang > math.Pi {
			ang -= 2 * math.Pi
		}
		for ang < -math.Pi {
			ang += 2 * math.Pi
		}
		results += fmt.Sprintf("| ent0: dist=%.1f ang=%.2f alive=%v sprite=%s", dist, ang, e.Alive, e.Sprite)
		// Check z-buffer at center
		cx := globalGame.FrameW / 2
		if cx < len(globalGame.ZBuffer) {
			results += fmt.Sprintf(" zbuf[%d]=%.2f", cx, globalGame.ZBuffer[cx])
		}
		// Check projection math
		screenX := int(float64(globalGame.FrameW)/2 + math.Tan(ang)*(float64(globalGame.FrameW)/2)/math.Tan(math.Pi/6))
		spriteH := int(float64(globalGame.FrameH) / dist * 0.8)
		results += fmt.Sprintf(" screenX=%d spriteH=%d", screenX, spriteH)
		// Try loading the sprite
		sp, err := globalGame.LoadSprite(e.Sprite)
		if err != nil {
			results += fmt.Sprintf(" LOAD_ERR=%v", err)
		} else {
			results += fmt.Sprintf(" spriteOK=%dx%d cols=%d", sp.Width, sp.Height, len(sp.Columns))
		}
	}
	return results
}

func jsGetPaletteEntry(this js.Value, args []js.Value) interface{} {
	if globalGame == nil {
		return js.ValueOf([]interface{}{0, 0, 0})
	}
	i := args[0].Int()
	if i < 0 || i >= 256 {
		return js.ValueOf([]interface{}{0, 0, 0})
	}
	c := globalGame.Palette[i]
	return js.ValueOf([]interface{}{int(c[0]), int(c[1]), int(c[2])})
}

func main() {
	js.Global().Set("doomasInit", js.FuncOf(jsInit))
	js.Global().Set("doomasTick", js.FuncOf(jsTick))
	js.Global().Set("doomasRender", js.FuncOf(jsRender))
	js.Global().Set("doomasGetFrameData", js.FuncOf(jsGetFrameData))
	js.Global().Set("doomasGetFrameW", js.FuncOf(jsGetFrameW))
	js.Global().Set("doomasGetFrameH", js.FuncOf(jsGetFrameH))
	js.Global().Set("doomasKeyDown", js.FuncOf(jsKeyDown))
	js.Global().Set("doomasKeyUp", js.FuncOf(jsKeyUp))
	js.Global().Set("doomasFire", js.FuncOf(jsFire))
	js.Global().Set("doomasSetJoystick", js.FuncOf(jsSetJoystick))
	js.Global().Set("doomasClearJoystick", js.FuncOf(jsClearJoystick))
	js.Global().Set("doomasGetHealth", js.FuncOf(jsGetHealth))
	js.Global().Set("doomasGetAmmo", js.FuncOf(jsGetAmmo))
	js.Global().Set("doomasGetEntityCount", js.FuncOf(jsGetEntityCount))
	js.Global().Set("doomasSetViewport", js.FuncOf(jsSetViewport))
	js.Global().Set("doomasDebugSprites", js.FuncOf(jsDebugSprites))
	js.Global().Set("doomasGetFacePixels", js.FuncOf(jsGetFacePixels))
	js.Global().Set("doomasGetPaletteEntry", js.FuncOf(jsGetPaletteEntry))

	// Signal JS that we're ready — the handshake resolves the promise.
	js.Global().Call("goReady")

	// Block forever. The js.FuncOf wrappers above remain callable.
	select {}
}