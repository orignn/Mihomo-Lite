package main

const (
	trayCardWidth  = 300
	trayCardHeight = 390
)

type trayPoint struct{ X, Y int32 }
type trayRect struct{ Left, Top, Right, Bottom int32 }

func (r trayRect) width() int32  { return r.Right - r.Left }
func (r trayRect) height() int32 { return r.Bottom - r.Top }
func (r trayRect) center() trayPoint {
	return trayPoint{r.Left + r.width()/2, r.Top + r.height()/2}
}
func (r trayRect) contains(pt trayPoint) bool {
	return pt.X >= r.Left && pt.X < r.Right && pt.Y >= r.Top && pt.Y < r.Bottom
}

func trayPixels(dip int32, dpi uint32) int32 {
	if dpi == 0 || dpi > 960 {
		dpi = 96
	}
	return (dip*int32(dpi) + 48) / 96
}

// Locate against the edge occupied by the taskbar, not just the primary screen
// bottom. Auto-hide taskbars and overflow flyouts use the nearest screen edge
// when there is no reserved work-area inset.
func trayCardBounds(anchor trayPoint, monitor, work trayRect, dpi uint32, height int32) trayRect {
	margin := max(int32(0), min(trayPixels(10, dpi), (work.width()-1)/2, (work.height()-1)/2))
	w := max(int32(1), min(trayPixels(trayCardWidth, dpi), work.width()-2*margin))
	h := max(int32(1), min(trayPixels(height, dpi), work.height()-2*margin))
	inset := [4]int32{monitor.Bottom - work.Bottom, work.Top - monitor.Top, work.Left - monitor.Left, monitor.Right - work.Right}
	distance := [4]int32{monitor.Bottom - 1 - anchor.Y, anchor.Y - monitor.Top, anchor.X - monitor.Left, monitor.Right - 1 - anchor.X}
	edge := 0
	for i := 1; i < len(inset); i++ {
		if inset[i] > inset[edge] || inset[i] == inset[edge] && distance[i] < distance[edge] {
			edge = i
		}
	}
	x, y := anchor.X-w/2, anchor.Y-h/2
	switch edge {
	case 0:
		y = work.Bottom - margin - h
	case 1:
		y = work.Top + margin
	case 2:
		x = work.Left + margin
	case 3:
		x = work.Right - margin - w
	}
	x = max(work.Left+margin, min(x, work.Right-margin-w))
	y = max(work.Top+margin, min(y, work.Bottom-margin-h))
	return trayRect{x, y, x + w, y + h}
}
