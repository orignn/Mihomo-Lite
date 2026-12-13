//go:build windows

package main

import (
	"fmt"
	"image/color"
	"syscall"
	"unsafe"
)

type trayMenuIcon uint8 // Zero means no glyph.

const (
	trayMenuIconLauncher trayMenuIcon = iota + 1
	trayMenuIconPanel
	trayMenuIconConnect
	trayMenuIconRestart
	trayMenuIconQuit
)

const (
	trayMenuIconDesignSize = 16
	trayMenuIconMaxPixels  = 128 // At most 64 KiB of pixels per bitmap, well beyond normal menu DPI.
	trayMenuIconSamples    = 8   // Samples per axis in each output pixel.
	trayMenuIconRadius     = 0.75
	trayMenuIconRadiusSq   = trayMenuIconRadius * trayMenuIconRadius
)

var (
	trayMenuIconGDI              = syscall.NewLazyDLL("gdi32.dll") // Windows KnownDLL.
	trayMenuIconCreateDIBSection = trayMenuIconGDI.NewProc("CreateDIBSection")
	trayMenuIconDeleteObject     = trayMenuIconGDI.NewProc("DeleteObject")
)

// trayMenuIconBitmapInfoHeader is the Win32 BITMAPINFOHEADER layout.
type trayMenuIconBitmapInfoHeader struct {
	size          uint32
	width, height int32
	planes        uint16
	bitCount      uint16
	compression   uint32
	sizeImage     uint32
	xPelsPerMeter int32
	yPelsPerMeter int32
	clrUsed       uint32
	clrImportant  uint32
}

// makeTrayMenuIcon returns a top-down PARGB32 HBITMAP for the final physical
// size. Icon zero returns (0, nil). The caller owns a nonzero handle and must
// free it after the last native menu using it has been destroyed.
func makeTrayMenuIcon(icon trayMenuIcon, pixels int, tint color.NRGBA) (uintptr, error) {
	bgra, err := rasterTrayMenuIcon(icon, pixels, tint)
	if err != nil || bgra == nil {
		return 0, err
	}
	// Resolve both entry points before allocating anything that needs DeleteObject.
	if err := trayMenuIconCreateDIBSection.Find(); err != nil {
		return 0, err
	}
	if err := trayMenuIconDeleteObject.Find(); err != nil {
		return 0, err
	}

	const (
		biRGB        = 0
		dibRGBColors = 0
	)
	info := struct {
		header trayMenuIconBitmapInfoHeader
		colors [1]uint32 // BITMAPINFO's RGBQUAD; unused for 32-bit BI_RGB.
	}{header: trayMenuIconBitmapInfoHeader{
		size:        uint32(unsafe.Sizeof(trayMenuIconBitmapInfoHeader{})),
		width:       int32(pixels),
		height:      -int32(pixels),
		planes:      1,
		bitCount:    32,
		compression: biRGB,
		sizeImage:   uint32(len(bgra)),
	}}
	var bits unsafe.Pointer
	h, _, lastErr := trayMenuIconCreateDIBSection.Call(
		0, uintptr(unsafe.Pointer(&info)), dibRGBColors, uintptr(unsafe.Pointer(&bits)), 0, 0,
	)
	if h == 0 {
		if lastErr == nil || lastErr == syscall.Errno(0) {
			return 0, fmt.Errorf("CreateDIBSection returned a null bitmap")
		}
		return 0, fmt.Errorf("CreateDIBSection: %w", lastErr)
	}
	if bits == nil {
		freeTrayMenuIcon(h)
		return 0, fmt.Errorf("CreateDIBSection returned no pixel storage")
	}
	copy(unsafe.Slice((*byte)(bits), len(bgra)), bgra)
	return h, nil
}

func freeTrayMenuIcon(h uintptr) {
	if h != 0 {
		trayMenuIconDeleteObject.Call(h)
	}
}

// rasterTrayMenuIcon samples the union of the glyph strokes, so joins do not
// compound the tint's opacity. Output is tightly packed top-down BGRA.
func rasterTrayMenuIcon(icon trayMenuIcon, pixels int, tint color.NRGBA) ([]byte, error) {
	if icon == 0 {
		return nil, nil
	}
	if int(icon) >= len(trayMenuIconShapes) {
		return nil, fmt.Errorf("unknown tray menu icon %d", icon)
	}
	if pixels < 1 || pixels > trayMenuIconMaxPixels {
		return nil, fmt.Errorf("tray menu icon size %d is outside 1..%d pixels", pixels, trayMenuIconMaxPixels)
	}

	bgra := make([]byte, pixels*pixels*4)
	if tint.A == 0 {
		return bgra, nil
	}
	shape := trayMenuIconShapes[icon]
	const grid = trayMenuIconSamples
	const samples = grid * grid
	scale := float64(trayMenuIconDesignSize) / float64(pixels*grid)
	for y := range pixels {
		for x := range pixels {
			covered := 0
			for sy := range grid {
				py := (float64(y*grid+sy) + 0.5) * scale
				for sx := range grid {
					px := (float64(x*grid+sx) + 0.5) * scale
					if shape.covers(px, py) {
						covered++
					}
				}
			}
			if covered == 0 {
				continue
			}
			// Round the effective alpha, then premultiply each straight NRGBA channel.
			a := uint8((int(tint.A)*covered + samples/2) / samples)
			i := (y*pixels + x) * 4
			bgra[i+0] = trayMenuIconPremultiply(tint.B, a)
			bgra[i+1] = trayMenuIconPremultiply(tint.G, a)
			bgra[i+2] = trayMenuIconPremultiply(tint.R, a)
			bgra[i+3] = a
		}
	}
	return bgra, nil
}

func trayMenuIconPremultiply(channel, alpha uint8) byte {
	return byte((uint16(channel)*uint16(alpha) + 127) / 255)
}

type trayMenuIconSegment struct{ x1, y1, x2, y2 float64 }

type trayMenuIconArc struct {
	cx, cy, radius float64
	// Center-relative endpoints for a clockwise sweep greater than 180°.
	startX, startY, endX, endY float64
}

type trayMenuIconShape struct {
	lines []trayMenuIconSegment
	arc   trayMenuIconArc
}

// Original 16×16 outlines, each with the same 1.5 DIP stroke and round caps.
var trayMenuIconShapes = [...]trayMenuIconShape{
	trayMenuIconLauncher: {lines: []trayMenuIconSegment{ // External launch.
		{7, 3.5, 3.5, 3.5}, {3.5, 3.5, 3.5, 12.5}, {3.5, 12.5, 12.5, 12.5}, {12.5, 12.5, 12.5, 9},
		{7, 9, 12.75, 3.25}, {9.25, 3.25, 12.75, 3.25}, {12.75, 3.25, 12.75, 6.75},
	}},
	trayMenuIconPanel: {lines: []trayMenuIconSegment{ // Four dashboard panes.
		{2.5, 3.5, 13.5, 3.5}, {13.5, 3.5, 13.5, 12.5}, {13.5, 12.5, 2.5, 12.5}, {2.5, 12.5, 2.5, 3.5},
		{8, 3.5, 8, 12.5}, {2.5, 8, 13.5, 8},
	}},
	trayMenuIconConnect: { // Open power ring and switch stroke.
		lines: []trayMenuIconSegment{{8, 2.5, 8, 7.25}},
		arc:   trayMenuIconArc{cx: 8, cy: 8.5, radius: 5, startX: 3, startY: -4, endX: -3, endY: -4},
	},
	trayMenuIconRestart: { // Clockwise arrow, with the tip at the arc's endpoint.
		lines: []trayMenuIconSegment{{12.8, 3.3, 12.8, 6.6}, {9.5, 6.6, 12.8, 6.6}},
		arc:   trayMenuIconArc{cx: 8, cy: 8, radius: 5, startX: 4, startY: 3, endX: 4.8, endY: -1.4},
	},
	trayMenuIconQuit: {lines: []trayMenuIconSegment{ // Exit through an open door.
		{8, 3.5, 3.5, 3.5}, {3.5, 3.5, 3.5, 12.5}, {3.5, 12.5, 8, 12.5},
		{6.5, 8, 13, 8}, {10.5, 5.5, 13, 8}, {13, 8, 10.5, 10.5},
	}},
}

func (s trayMenuIconShape) covers(x, y float64) bool {
	for _, line := range s.lines {
		if line.covers(x, y) {
			return true
		}
	}
	return s.arc.radius != 0 && s.arc.covers(x, y)
}

func (s trayMenuIconSegment) covers(x, y float64) bool {
	dx, dy := s.x2-s.x1, s.y2-s.y1
	px, py := x-s.x1, y-s.y1
	lengthSq := dx*dx + dy*dy
	dot := px*dx + py*dy
	if dot <= 0 {
		return px*px+py*py <= trayMenuIconRadiusSq
	}
	if dot >= lengthSq {
		px, py = x-s.x2, y-s.y2
		return px*px+py*py <= trayMenuIconRadiusSq
	}
	cross := px*dy - py*dx
	return cross*cross <= lengthSq*trayMenuIconRadiusSq
}

func (a trayMenuIconArc) covers(x, y float64) bool {
	dx, dy := x-a.cx, y-a.cy
	distSq := dx*dx + dy*dy
	inner, outer := a.radius-trayMenuIconRadius, a.radius+trayMenuIconRadius
	if distSq < inner*inner || distSq > outer*outer {
		return false
	}
	// A major arc covers the union of the clockwise half-planes from its start
	// and to its end. In the remaining gap only the round end caps can paint.
	if a.startX*dy-a.startY*dx >= 0 || dx*a.endY-dy*a.endX >= 0 {
		return true
	}
	sx, sy := dx-a.startX, dy-a.startY
	ex, ey := dx-a.endX, dy-a.endY
	return sx*sx+sy*sy <= trayMenuIconRadiusSq || ex*ex+ey*ey <= trayMenuIconRadiusSq
}
