// Command icon generates the NShell application icon.
//
// It renders ">_" (a terminal prompt) on a rounded dark gradient tile, with
// 4x4 supersampling for clean anti-aliasing, then writes a multi-resolution
// .ico plus PNG sizes for the web UI. Pure standard library so the build has
// no image-tooling dependency.
package main

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"math"
	"os"
	"path/filepath"
)

// rgb is a colour with 8-bit channels.
type rgb struct{ r, g, b float64 }

func lerp(a, b rgb, t float64) rgb {
	if t < 0 {
		t = 0
	}
	if t > 1 {
		t = 1
	}
	return rgb{
		a.r + (b.r-a.r)*t,
		a.g + (b.g-a.g)*t,
		a.b + (b.b-a.b)*t,
	}
}

// Palette: a deep slate tile with a cyan→emerald prompt glyph.
var (
	tileTop    = rgb{0x22, 0x2b, 0x3d}
	tileBottom = rgb{0x0b, 0x0e, 0x15}
	glyphTop   = rgb{0x5e, 0xb8, 0xff} // bright azure
	glyphBot   = rgb{0x35, 0xd6, 0xa4} // emerald
	rimColor   = rgb{0x4a, 0x9e, 0xff}
)

// insideRoundRect reports whether (x,y) lies inside a rounded rectangle.
func insideRoundRect(x, y, x0, y0, x1, y1, r float64) bool {
	if x < x0 || x > x1 || y < y0 || y > y1 {
		return false
	}
	cx := math.Min(math.Max(x, x0+r), x1-r)
	cy := math.Min(math.Max(y, y0+r), y1-r)
	dx, dy := x-cx, y-cy
	return dx*dx+dy*dy <= r*r
}

// distToSegment returns the distance from p to segment ab.
func distToSegment(px, py, ax, ay, bx, by float64) float64 {
	vx, vy := bx-ax, by-ay
	wx, wy := px-ax, py-ay
	L2 := vx*vx + vy*vy
	if L2 == 0 {
		return math.Hypot(wx, wy)
	}
	t := (wx*vx + wy*vy) / L2
	if t < 0 {
		t = 0
	} else if t > 1 {
		t = 1
	}
	dx, dy := wx-t*vx, wy-t*vy
	return math.Hypot(dx, dy)
}

// coverage returns how much of a unit cell is covered by predicate fn.
func coverage(cx, cy, pixelSize float64, fn func(x, y float64) bool) float64 {
	const n = 4
	step := pixelSize / n
	half := pixelSize / 2
	hit := 0
	for i := 0; i < n; i++ {
		for j := 0; j < n; j++ {
			x := cx - half + (float64(i)+0.5)*step
			y := cy - half + (float64(j)+0.5)*step
			if fn(x, y) {
				hit++
			}
		}
	}
	return float64(hit) / float64(n*n)
}

// render produces an RGBA image of the icon at the requested size.
//
// All geometry is expressed in 0..1 normalised coordinates so the same code
// works at every size; coverage() samples in that same space.
func render(size int) *image.NRGBA {
	img := image.NewNRGBA(image.Rect(0, 0, size, size))

	// Normalised geometry.
	const (
		tileX0, tileY0 = 0.03, 0.03
		tileX1, tileY1 = 0.97, 0.97
		tileR          = 0.22
		rim            = 0.024
	)

	// Terminal prompt: ">" chevron plus an underscore.
	stroke := 0.085 // stroke width
	ax, ay := 0.28, 0.29
	bx, by := 0.50, 0.50
	cx2, cy2 := 0.28, 0.71
	ux0, uy := 0.60, 0.705
	ux1 := 0.79

	inTile := func(x, y float64) bool {
		return insideRoundRect(x, y, tileX0, tileY0, tileX1, tileY1, tileR)
	}
	inRim := func(x, y float64) bool {
		if !inTile(x, y) {
			return false
		}
		return !insideRoundRect(x, y,
			tileX0+rim, tileY0+rim, tileX1-rim, tileY1-rim, tileR-rim)
	}
	inGlyph := func(x, y float64) bool {
		if distToSegment(x, y, ax, ay, bx, by) <= stroke/2 {
			return true
		}
		if distToSegment(x, y, bx, by, cx2, cy2) <= stroke/2 {
			return true
		}
		return distToSegment(x, y, ux0, uy, ux1, uy) <= stroke/2
	}
	inGlow := func(x, y float64) bool {
		glow := stroke/2 + 0.045
		if distToSegment(x, y, ax, ay, bx, by) <= glow {
			return true
		}
		if distToSegment(x, y, bx, by, cx2, cy2) <= glow {
			return true
		}
		return distToSegment(x, y, ux0, uy, ux1, uy) <= glow
	}

	for py := 0; py < size; py++ {
		for px := 0; px < size; px++ {
			// Cell centre in normalised space.
			pxSize := 1.0 / float64(size)
			nx := (float64(px) + 0.5) * pxSize
			ny := (float64(py) + 0.5) * pxSize

			tileCov := coverage(nx, ny, pxSize, inTile)
			if tileCov == 0 {
				continue
			}

			// Tile: vertical gradient plus a soft diagonal sheen.
			base := lerp(tileTop, tileBottom, (ny-tileY0)/(tileY1-tileY0))
			sheen := 0.14 * math.Max(0, 1-math.Abs(nx-ny*0.7)*1.9)
			r := math.Min(255, base.r+sheen*70)
			g := math.Min(255, base.g+sheen*85)
			b := math.Min(255, base.b+sheen*115)

			// Rim highlight.
			if rc := coverage(nx, ny, pxSize, inRim); rc > 0 {
				const k = 0.6
				r = r*(1-k*rc) + rimColor.r*k*rc
				g = g*(1-k*rc) + rimColor.g*k*rc
				b = b*(1-k*rc) + rimColor.b*k*rc
			}

			// Glow behind the glyph gives it depth.
			glyphCov := coverage(nx, ny, pxSize, inGlyph)
			if glowCov := coverage(nx, ny, pxSize, inGlow); glowCov > glyphCov {
				gc := lerp(glyphTop, glyphBot, (ny-0.28)/0.46)
				k := (glowCov - glyphCov) * 0.4
				r = r*(1-k) + gc.r*k
				g = g*(1-k) + gc.g*k
				b = b*(1-k) + gc.b*k
			}
			// Glyph itself, gradient from azure to emerald.
			if glyphCov > 0 {
				gc := lerp(glyphTop, glyphBot, (ny-0.28)/0.46)
				r = r*(1-glyphCov) + gc.r*glyphCov
				g = g*(1-glyphCov) + gc.g*glyphCov
				b = b*(1-glyphCov) + gc.b*glyphCov
			}

			img.SetNRGBA(px, py, color.NRGBA{
				R: clamp8(r),
				G: clamp8(g),
				B: clamp8(b),
				A: clamp8(255 * tileCov),
			})
		}
	}
	return img
}

// clamp8 rounds and clamps a channel to 0..255.
func clamp8(v float64) uint8 {
	if v <= 0 {
		return 0
	}
	if v >= 255 {
		return 255
	}
	return uint8(math.Round(v))
}

// encodePNG returns the PNG bytes for an image.
func encodePNG(img image.Image) ([]byte, error) {
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// icoEntry is one image inside the .ico container.
type icoEntry struct {
	size int
	data []byte
}

// writeICO writes a PNG-compressed multi-resolution .ico (Vista+ format).
func writeICO(path string, entries []icoEntry) error {
	var buf bytes.Buffer
	// ICONDIR
	binary.Write(&buf, binary.LittleEndian, uint16(0)) // reserved
	binary.Write(&buf, binary.LittleEndian, uint16(1)) // type: icon
	binary.Write(&buf, binary.LittleEndian, uint16(len(entries)))

	offset := 6 + 16*len(entries)
	type dir struct {
		w, h, colors, reserved uint8
		planes, bits           uint16
		bytes, off             uint32
	}
	for _, e := range entries {
		var w, h uint8
		if e.size >= 256 {
			w, h = 0, 0 // 0 means 256
		} else {
			w, h = uint8(e.size), uint8(e.size)
		}
		d := dir{
			w: w, h: h, colors: 0, reserved: 0,
			planes: 1, bits: 32,
			bytes: uint32(len(e.data)), off: uint32(offset),
		}
		binary.Write(&buf, binary.LittleEndian, d.w)
		binary.Write(&buf, binary.LittleEndian, d.h)
		binary.Write(&buf, binary.LittleEndian, d.colors)
		binary.Write(&buf, binary.LittleEndian, d.reserved)
		binary.Write(&buf, binary.LittleEndian, d.planes)
		binary.Write(&buf, binary.LittleEndian, d.bits)
		binary.Write(&buf, binary.LittleEndian, d.bytes)
		binary.Write(&buf, binary.LittleEndian, d.off)
		offset += int(d.bytes)
	}
	for _, e := range entries {
		buf.Write(e.data)
	}
	return os.WriteFile(path, buf.Bytes(), 0o644)
}

func main() {
	root := "."
	if len(os.Args) > 1 {
		root = os.Args[1]
	}

	// Sizes Windows picks from, plus web favicon sizes.
	icoSizes := []int{16, 24, 32, 48, 64, 128, 256}
	var entries []icoEntry
	cache := map[int][]byte{}
	for _, s := range icoSizes {
		data, err := encodePNG(render(s))
		if err != nil {
			fmt.Fprintln(os.Stderr, "渲染失败:", err)
			os.Exit(1)
		}
		cache[s] = data
		entries = append(entries, icoEntry{size: s, data: data})
	}

	distDir := filepath.Join(root, "dist")
	assetsDir := filepath.Join(root, "assets")
	_ = os.MkdirAll(assetsDir, 0o755)
	webDir := filepath.Join(root, "web")
	if err := os.MkdirAll(distDir, 0o755); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}

	if err := writeICO(filepath.Join(root, "assets", "app.ico"), entries); err != nil {
		fmt.Fprintln(os.Stderr, "写 ICO 失败:", err)
		os.Exit(1)
	}
	// The web UI needs a favicon at its root and a couple of PNG sizes.
	if err := os.WriteFile(filepath.Join(webDir, "favicon.ico"), mustICO(entries), 0o644); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	for _, s := range []int{32, 192, 512} {
		data, ok := cache[s]
		if !ok {
			var err error
			data, err = encodePNG(render(s))
			if err != nil {
				fmt.Fprintln(os.Stderr, err)
				os.Exit(1)
			}
		}
		name := fmt.Sprintf("icon-%d.png", s)
		if err := os.WriteFile(filepath.Join(webDir, name), data, 0o644); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
	}
	fmt.Println("已生成: dist/app.ico, web/favicon.ico, web/icon-{32,192,512}.png")
}

// mustICO serialises entries to bytes (shared by the two ICO outputs).
func mustICO(entries []icoEntry) []byte {
	var buf bytes.Buffer
	binary.Write(&buf, binary.LittleEndian, uint16(0))
	binary.Write(&buf, binary.LittleEndian, uint16(1))
	binary.Write(&buf, binary.LittleEndian, uint16(len(entries)))
	offset := 6 + 16*len(entries)
	for _, e := range entries {
		var w, h uint8
		if e.size >= 256 {
			w, h = 0, 0
		} else {
			w, h = uint8(e.size), uint8(e.size)
		}
		buf.Write([]byte{w, h, 0, 0})
		binary.Write(&buf, binary.LittleEndian, uint16(1))
		binary.Write(&buf, binary.LittleEndian, uint16(32))
		binary.Write(&buf, binary.LittleEndian, uint32(len(e.data)))
		binary.Write(&buf, binary.LittleEndian, uint32(offset))
		offset += len(e.data)
	}
	for _, e := range entries {
		buf.Write(e.data)
	}
	return buf.Bytes()
}
