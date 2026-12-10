package web

import (
	"bytes"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"math"
	"sync"
)

// iconSizes are the PNG icons served under /icons/: 180 for iOS, 192 and
// 512 for the manifest.
var iconSizes = map[string]int{"180.png": 180, "192.png": 192, "512.png": 512}

var (
	iconMu    sync.Mutex
	iconCache = map[int][]byte{}
)

var (
	iconBackground = color.RGBA{0x1c, 0x19, 0x17, 0xff}
	iconDisc       = color.RGBA{0x0a, 0x0a, 0x0b, 0xff}
	iconGroove     = color.RGBA{0x2a, 0x2a, 0x2e, 0xff}
	iconLabel      = color.RGBA{0xff, 0x6a, 0x3d, 0xff}
	iconLabelRing  = color.RGBA{0xe0, 0x4f, 0x24, 0xff}
)

// iconPNG returns the app icon, a vinyl record on a dark square, as a PNG
// of the given size. It is drawn once per size and cached. The record stays
// inside the middle 80% so the icon also works as a maskable icon.
func iconPNG(size int) ([]byte, error) {
	iconMu.Lock()
	defer iconMu.Unlock()
	if b, ok := iconCache[size]; ok {
		return b, nil
	}

	img := image.NewRGBA(image.Rect(0, 0, size, size))
	const samples = 4
	for y := 0; y < size; y++ {
		for x := 0; x < size; x++ {
			var r, g, b float64
			for sy := 0; sy < samples; sy++ {
				for sx := 0; sx < samples; sx++ {
					// Position relative to the centre, in units of the icon size.
					px := (float64(x)+(float64(sx)+0.5)/samples)/float64(size) - 0.5
					py := (float64(y)+(float64(sy)+0.5)/samples)/float64(size) - 0.5
					c := iconColorAt(math.Hypot(px, py))
					r += float64(c.R)
					g += float64(c.G)
					b += float64(c.B)
				}
			}
			n := float64(samples * samples)
			img.SetRGBA(x, y, color.RGBA{uint8(r/n + 0.5), uint8(g/n + 0.5), uint8(b/n + 0.5), 0xff})
		}
	}

	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		return nil, fmt.Errorf("failed to encode %dpx icon: %w", size, err)
	}
	iconCache[size] = buf.Bytes()
	return iconCache[size], nil
}

// iconColorAt is the icon's colour at distance d from the centre.
func iconColorAt(d float64) color.RGBA {
	switch {
	case d < 0.022:
		return iconBackground // spindle hole
	case d < 0.13:
		return iconLabel
	case d < 0.145:
		return iconLabelRing
	case d < 0.38:
		// A few fine grooves between the label and the rim.
		for _, g := range []float64{0.19, 0.235, 0.28, 0.325} {
			if math.Abs(d-g) < 0.004 {
				return iconGroove
			}
		}
		return iconDisc
	default:
		return iconBackground
	}
}
