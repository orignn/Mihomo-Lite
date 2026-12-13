//go:build windows

package main

import (
	"bytes"
	"image/color"
	"math"
	"runtime"
	"strconv"
	"testing"
	"unsafe"
)

func TestTrayMenuIconBGRA(t *testing.T) {
	const pixels = 16
	opaque, err := rasterTrayMenuIcon(trayMenuIconLauncher, pixels, color.NRGBA{A: 255})
	if err != nil || len(opaque) != pixels*pixels*4 {
		t.Fatalf("opaque reference: %d bytes, err=%v", len(opaque), err)
	}
	for _, tt := range []struct {
		name string
		tint color.NRGBA
	}{
		{"opaque_color", color.NRGBA{R: 29, G: 106, B: 230, A: 255}},
		{"translucent_color", color.NRGBA{R: 243, G: 147, B: 13, A: 173}},
		{"opaque_black", color.NRGBA{A: 255}},
		{"transparent_color", color.NRGBA{R: 255, G: 77, B: 19, A: 0}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			bgra, err := rasterTrayMenuIcon(trayMenuIconLauncher, pixels, tt.tint)
			if err != nil || len(bgra) != len(opaque) {
				t.Fatalf("raster: %d bytes, err=%v", len(bgra), err)
			}
			var clear, edge, full int
			for i := 0; i < len(bgra); i += 4 {
				a := bgra[i+3]
				// The opaque reference has already been quantized to eight bits.
				wantAlpha := math.Round(float64(opaque[i+3]) * float64(tt.tint.A) / 255)
				if a > tt.tint.A || math.Abs(float64(a)-wantAlpha) > 1 {
					t.Fatalf("pixel %d alpha %d does not match tint-scaled coverage (want about %.0f)", i/4, a, wantAlpha)
				}
				for j, channel := range [3]uint8{tt.tint.B, tt.tint.G, tt.tint.R} {
					want := byte(math.Round(float64(channel) * float64(a) / 255))
					if got := bgra[i+j]; got != want {
						t.Fatalf("pixel %d BGRA=%v: channel %d, want %d", i/4, bgra[i:i+4], j, want)
					}
				}
				switch a {
				case 0:
					clear++
				case tt.tint.A:
					full++
				default:
					edge++
				}
			}
			if tt.tint.A == 0 {
				if clear != pixels*pixels {
					t.Fatalf("fully transparent tint: only %d pixels clear", clear)
				}
			} else if clear == 0 || edge == 0 || full == 0 {
				t.Fatalf("want clear background, antialiased edges and full coverage; got %d/%d/%d pixels", clear, edge, full)
			}
		})
	}
}

func TestTrayMenuIconShapesAtDPI(t *testing.T) {
	// Probe distinctive stroke and negative-space features rather than exact
	// per-scale goldens. Coordinates are in the 16 DIP design square.
	type point struct{ x, y float64 }
	cases := []struct {
		name         string
		icon         trayMenuIcon
		paint, clear []point
	}{
		{"launcher", trayMenuIconLauncher,
			[]point{{3.5, 8.5}, {8.5, 12.5}, {9.5, 6.5}, {12.5, 4.5}}, // Window and angled arrow.
			[]point{{5.5, 9.5}, {9.5, 10.5}, {10.5, 1.5}}},
		{"panel", trayMenuIconPanel,
			[]point{{2.5, 6.5}, {8.25, 5.5}, {11.5, 8.25}, {13.5, 10.5}}, // Frame and both dividers.
			[]point{{5.5, 5.5}, {10.5, 5.5}, {5.5, 10.5}, {10.5, 10.5}}},
		{"connect", trayMenuIconConnect,
			[]point{{8.25, 3.5}, {3.25, 9.5}, {8.25, 13.25}}, // Switch stroke and ring.
			[]point{{8.25, 9.5}, {6.5, 2.5}, {12.5, 2.5}}},
		{"restart", trayMenuIconRestart,
			[]point{{8.5, 3.25}, {3.25, 8.5}, {8.5, 12.75}, {12.75, 5.25}, {10.25, 6.6}}, // Ring and two-part arrowhead.
			[]point{{7.5, 8.75}, {13.5, 8.5}}},
		{"quit", trayMenuIconQuit,
			[]point{{3.5, 8.5}, {6.5, 3.5}, {9.5, 8.25}, {12.65, 8.25}}, // Door, arrow shaft and tip.
			[]point{{5.5, 6.5}, {5.5, 10.5}, {9.5, 12}}},
	}
	for _, pixels := range []int{16, 20, 24, 32, 48} {
		t.Run(strconv.Itoa(pixels)+"px", func(t *testing.T) {
			for _, tt := range cases {
				t.Run(tt.name, func(t *testing.T) {
					bgra, err := rasterTrayMenuIcon(tt.icon, pixels, color.NRGBA{R: 255, G: 255, B: 255, A: 255})
					if err != nil || len(bgra) != pixels*pixels*4 {
						t.Fatalf("raster: %d bytes, err=%v", len(bgra), err)
					}
					alpha := func(x, y int) byte { return bgra[(y*pixels+x)*4+3] }
					alphaAt := func(p point) byte {
						return alpha(int(p.x*float64(pixels)/16), int(p.y*float64(pixels)/16))
					}
					for _, p := range tt.paint {
						if got := alphaAt(p); got < 128 {
							t.Errorf("stroke at %v has alpha %d, want at least 128", p, got)
						}
					}
					for _, p := range tt.clear {
						if got := alphaAt(p); got != 0 {
							t.Errorf("negative space at %v has alpha %d, want 0", p, got)
						}
					}
					for i := range pixels {
						if alpha(i, 0)|alpha(i, pixels-1)|alpha(0, i)|alpha(pixels-1, i) != 0 {
							t.Fatalf("outer border is not clear at row/column %d", i)
						}
					}
				})
			}
		})
	}
}

func TestTrayMenuIconInputs(t *testing.T) {
	tint := color.NRGBA{A: 255}
	if h, err := makeTrayMenuIcon(0, 16, tint); h != 0 || err != nil {
		freeTrayMenuIcon(h)
		t.Fatalf("no glyph: got (%#x, %v), want (0, nil)", h, err)
	}
	freeTrayMenuIcon(0)
	if h, err := makeTrayMenuIcon(255, 16, tint); h != 0 || err == nil {
		freeTrayMenuIcon(h)
		t.Fatalf("unknown glyph: got (%#x, %v), want error without a handle", h, err)
	}
	for _, pixels := range []int{math.MinInt, -1, 0, trayMenuIconMaxPixels + 1, math.MaxInt} {
		if h, err := makeTrayMenuIcon(trayMenuIconLauncher, pixels, tint); h != 0 || err == nil {
			freeTrayMenuIcon(h)
			t.Errorf("size %d: got (%#x, %v), want error without a handle", pixels, h, err)
		}
	}
	for _, pixels := range []int{1, trayMenuIconMaxPixels} {
		if bgra, err := rasterTrayMenuIcon(trayMenuIconLauncher, pixels, tint); err != nil || len(bgra) != pixels*pixels*4 {
			t.Errorf("valid limit %d: %d bytes, err=%v", pixels, len(bgra), err)
		}
	}
}

func TestTrayMenuIconDIBSection(t *testing.T) {
	const pixels = 24
	tint := color.NRGBA{R: 137, G: 47, B: 218, A: 193}
	want, err := rasterTrayMenuIcon(trayMenuIconLauncher, pixels, tint)
	if err != nil {
		t.Fatal(err)
	}
	h, err := makeTrayMenuIcon(trayMenuIconLauncher, pixels, tint)
	defer func() { freeTrayMenuIcon(h) }()
	if h == 0 || err != nil {
		t.Fatalf("makeTrayMenuIcon: got (%#x, %v)", h, err)
	}

	// Read the offscreen bitmap back without creating a window or screen DC.
	getObject := trayMenuIconGDI.NewProc("GetObjectW")
	var ds struct { // DIBSECTION: BITMAP followed by BITMAPINFOHEADER and section metadata.
		bitmap struct {
			kind, width, height, widthBytes int32
			planes, bitsPerPixel            uint16
			bits                            unsafe.Pointer
		}
		header    trayMenuIconBitmapInfoHeader
		bitfields [3]uint32
		section   uintptr
		offset    uint32
	}
	size := unsafe.Sizeof(ds)
	if n, _, err := getObject.Call(h, size, uintptr(unsafe.Pointer(&ds))); n != size {
		t.Fatalf("GetObjectW copied %d bytes, want %d: %v", n, size, err)
	}
	if b := ds.bitmap; b.width != pixels || b.height != pixels || b.widthBytes != pixels*4 || b.planes != 1 || b.bitsPerPixel != 32 || b.bits == nil {
		t.Fatalf("unexpected native BITMAP: %+v", b)
	}
	if head := ds.header; head.width != pixels || head.bitCount != 32 || head.compression != 0 {
		t.Fatalf("want 32-bit BI_RGB DIB: %+v", head)
	}
	if got := unsafe.Slice((*byte)(ds.bitmap.bits), len(want)); !bytes.Equal(got, want) {
		t.Fatal("native bitmap pixels differ from the premultiplied BGRA raster")
	}

	// GetObjectW can normalize the header height to positive. Verify the two
	// rows in an offscreen memory DC to prove GDI interprets the raster top-down.
	t.Run("top_down", func(t *testing.T) {
		runtime.LockOSThread() // A memory DC created with a null HDC is owned by its creating thread.
		defer runtime.UnlockOSThread()
		dc, _, err := trayMenuIconGDI.NewProc("CreateCompatibleDC").Call(0)
		if dc == 0 {
			t.Fatalf("CreateCompatibleDC: %v", err)
		}
		defer trayMenuIconGDI.NewProc("DeleteDC").Call(dc)
		selectObject := trayMenuIconGDI.NewProc("SelectObject")
		old, _, err := selectObject.Call(dc, h)
		if old == 0 || old == ^uintptr(0) {
			t.Fatalf("SelectObject: %v", err)
		}
		defer selectObject.Call(dc, old)

		const x, top, bottom = 14, 9, pixels - 1 - 9
		if want[(top*pixels+x)*4+3] != tint.A || want[(bottom*pixels+x)*4+3] != 0 {
			t.Fatal("orientation probes must be a fully painted stroke and its clear mirror")
		}
		getPixel := trayMenuIconGDI.NewProc("GetPixel")
		for _, y := range []int{top, bottom} {
			i := (y*pixels + x) * 4
			// A COLORREF is packed as 0x00BBGGRR, without alpha.
			rgb := uintptr(want[i])<<16 | uintptr(want[i+1])<<8 | uintptr(want[i+2])
			if got, _, err := getPixel.Call(dc, x, uintptr(y)); got != rgb {
				t.Errorf("GetPixel(%d,%d) = %#x, want %#x for top-down DIB (last error: %v)", x, y, got, rgb, err)
			}
		}
	})

	released := h
	freeTrayMenuIcon(h)
	h = 0
	if n, _, _ := getObject.Call(released, size, uintptr(unsafe.Pointer(&ds))); n != 0 {
		t.Fatalf("GetObjectW found a DIB after deletion (%d bytes)", n)
	}
}
