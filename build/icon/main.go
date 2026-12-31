// Command icon renders the Spareshelf application icon.
//
// It rasterises by hand with 4x supersampling rather than pulling in a vector
// library: the shape is a rounded square, a ring and two arrowheads, all of
// which are cheap to express as distance functions, and a build-time tool that
// needs no dependencies is one less thing to break.
//
//	go run ./build/icon
package main

import (
	"bytes"
	"encoding/binary"
	"image"
	"image/color"
	"image/png"
	"math"
	"os"
	"path/filepath"
)

// The icon's two brand colours, matching --accent and --bulk in the stylesheet
// so the app and its icon are visibly the same product.
var (
	accent = color.RGBA{0x5A, 0x9B, 0xFF, 0xFF}
	bulk   = color.RGBA{0xB0, 0x7A, 0xE0, 0xFF}
)

const ss = 4 // supersampling factor

func main() {
	out := "build"
	if len(os.Args) > 1 {
		out = os.Args[1]
	}

	// 256 is the largest size Windows uses in an ICO; everything else is
	// downscaled from the same render so the shape stays consistent.
	sizes := []int{16, 24, 32, 48, 64, 128, 256}
	var pngs [][]byte
	for _, s := range sizes {
		img := render(s)
		var buf bytes.Buffer
		if err := png.Encode(&buf, img); err != nil {
			panic(err)
		}
		pngs = append(pngs, buf.Bytes())
		if s == 256 {
			write(filepath.Join(out, "appicon.png"), buf.Bytes())
		}
	}
	write(filepath.Join(out, "windows", "icon.ico"), ico(sizes, pngs))
}

func write(path string, data []byte) {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		panic(err)
	}
	if err := os.WriteFile(path, data, 0o644); err != nil {
		panic(err)
	}
	println("wrote", path, len(data), "bytes")
}

func render(size int) *image.RGBA {
	n := size * ss
	big := image.NewRGBA(image.Rect(0, 0, n, n))
	f := float64(n)

	// Rounded square tile with a diagonal gradient.
	radius := f * 0.22
	for y := 0; y < n; y++ {
		for x := 0; x < n; x++ {
			fx, fy := float64(x)+0.5, float64(y)+0.5
			if roundedRectSDF(fx, fy, f, radius) > 0 {
				continue
			}
			t := (fx/f + fy/f) / 2
			big.SetRGBA(x, y, lerp(accent, bulk, t))
		}
	}

	// Two arcs chasing each other, each ending in an arrowhead: the standard
	// "in sync" mark. Drawn as two open arcs rather than a closed ring so the
	// shape still reads at 16px, where a continuous circle turns to mush.
	cx, cy := f/2, f/2
	r := f * 0.26
	w := f * 0.09
	white := color.RGBA{0xFF, 0xFF, 0xFF, 0xFF}

	// Arc A sweeps the top, arc B the bottom; the gaps sit left and right.
	const (
		aStart, aEnd = 0.30, math.Pi - 0.52 // radians, screen space (y down)
		bStart, bEnd = math.Pi + 0.30, 2*math.Pi - 0.52
	)
	// The band stops short of aEnd so the arrowhead reads as a separate shape
	// rather than a thickening of the ring. At 32px — the size Windows uses in
	// the taskbar — a head drawn directly on top of the arc disappears into it
	// and the mark degrades into two plain brackets.
	const trim = 0.17
	arc(big, cx, cy, r, w, aStart, aEnd-trim, white)
	arc(big, cx, cy, r, w, bStart, bEnd-trim, white)

	// An arrowhead at the leading end of each arc, rotated to the tangent so it
	// points the way the arc travels.
	head := f * 0.15
	tri(big, cx+r*math.Cos(aEnd), cy+r*math.Sin(aEnd), head, aEnd+math.Pi/2, white)
	tri(big, cx+r*math.Cos(bEnd), cy+r*math.Sin(bEnd), head, bEnd+math.Pi/2, white)

	// Downsample with a box filter — with 4x supersampling that is enough to
	// look clean and avoids the ringing a sharper kernel gives at 16px.
	small := image.NewRGBA(image.Rect(0, 0, size, size))
	for y := 0; y < size; y++ {
		for x := 0; x < size; x++ {
			var r, g, b, a int
			for sy := 0; sy < ss; sy++ {
				for sx := 0; sx < ss; sx++ {
					c := big.RGBAAt(x*ss+sx, y*ss+sy)
					r += int(c.R)
					g += int(c.G)
					b += int(c.B)
					a += int(c.A)
				}
			}
			k := ss * ss
			small.SetRGBA(x, y, color.RGBA{uint8(r / k), uint8(g / k), uint8(b / k), uint8(a / k)})
		}
	}
	return small
}

// roundedRectSDF is negative inside the rounded square inset from the tile.
func roundedRectSDF(x, y, size, radius float64) float64 {
	inset := size * 0.06
	half := size/2 - inset
	dx := math.Abs(x-size/2) - (half - radius)
	dy := math.Abs(y-size/2) - (half - radius)
	ax, ay := math.Max(dx, 0), math.Max(dy, 0)
	return math.Hypot(ax, ay) + math.Min(math.Max(dx, dy), 0) - radius
}

// arc paints a band of the circle between two angles, measured clockwise in
// screen space (y grows downward).
func arc(img *image.RGBA, cx, cy, r, w, from, to float64, c color.RGBA) {
	b := img.Bounds()
	for y := b.Min.Y; y < b.Max.Y; y++ {
		for x := b.Min.X; x < b.Max.X; x++ {
			fx, fy := float64(x)+0.5, float64(y)+0.5
			dx, dy := fx-cx, fy-cy
			if math.Abs(math.Hypot(dx, dy)-r) > w/2 {
				continue
			}
			a := math.Atan2(dy, dx)
			if a < 0 {
				a += 2 * math.Pi
			}
			if a >= from && a <= to {
				blendOver(img, x, y, c)
			}
		}
	}
}

// tri draws an equilateral arrowhead centred at (x, y) rotated by rot.
func tri(img *image.RGBA, x, y, size, rot float64, c color.RGBA) {
	for i := -size; i <= size; i += 0.4 {
		for j := -size; j <= size; j += 0.4 {
			// Point-in-triangle in local space, then rotate into place.
			if j < -size/2 || j > size/2 {
				continue
			}
			if math.Abs(i) > (size/2-j/2)*1.15 {
				continue
			}
			px := x + i*math.Cos(rot) - j*math.Sin(rot)
			py := y + i*math.Sin(rot) + j*math.Cos(rot)
			blendOver(img, int(px), int(py), c)
		}
	}
}

func blendOver(img *image.RGBA, x, y int, c color.RGBA) {
	if !(image.Point{x, y}).In(img.Bounds()) {
		return
	}
	if img.RGBAAt(x, y).A == 0 {
		return // never paint outside the tile
	}
	img.SetRGBA(x, y, c)
}

func lerp(a, b color.RGBA, t float64) color.RGBA {
	if t < 0 {
		t = 0
	}
	if t > 1 {
		t = 1
	}
	return color.RGBA{
		uint8(float64(a.R) + (float64(b.R)-float64(a.R))*t),
		uint8(float64(a.G) + (float64(b.G)-float64(a.G))*t),
		uint8(float64(a.B) + (float64(b.B)-float64(a.B))*t),
		0xFF,
	}
}

// ico packs PNG-encoded images into a Windows .ico container.
//
// Every size here is stored as PNG rather than BMP. Windows has accepted PNG
// entries since Vista, and it keeps the 256px entry from bloating the file to
// megabytes.
func ico(sizes []int, images [][]byte) []byte {
	var buf bytes.Buffer
	n := len(images)

	binary.Write(&buf, binary.LittleEndian, uint16(0)) // reserved
	binary.Write(&buf, binary.LittleEndian, uint16(1)) // type: icon
	binary.Write(&buf, binary.LittleEndian, uint16(n))

	offset := 6 + 16*n
	for i, data := range images {
		s := sizes[i]
		b := byte(s)
		if s >= 256 {
			b = 0 // 0 means 256 in the ICO format
		}
		buf.WriteByte(b)                                           // width
		buf.WriteByte(b)                                           // height
		buf.WriteByte(0)                                           // palette
		buf.WriteByte(0)                                           // reserved
		binary.Write(&buf, binary.LittleEndian, uint16(1))         // planes
		binary.Write(&buf, binary.LittleEndian, uint16(32))        // bpp
		binary.Write(&buf, binary.LittleEndian, uint32(len(data))) // size
		binary.Write(&buf, binary.LittleEndian, uint32(offset))    // offset
		offset += len(data)
	}
	for _, data := range images {
		buf.Write(data)
	}
	return buf.Bytes()
}
