package main

import "testing"

func TestTrayCardBoundsAgainstWorkAreas(t *testing.T) {
	monitor := trayRect{0, 0, 1920, 1080}
	secondary := trayRect{-1920, -360, 0, 720}
	for _, tc := range []struct {
		name    string
		anchor  trayPoint
		monitor trayRect
		work    trayRect
		dpi     uint32
		want    trayRect
	}{
		{"bottom 100% on right edge", trayPoint{1910, 1060}, monitor, trayRect{0, 0, 1920, 1030}, 96, trayRect{1610, 630, 1910, 1020}},
		{"top 125%", trayPoint{960, 20}, monitor, trayRect{0, 40, 1920, 1080}, 120, trayRect{773, 53, 1148, 541}},
		{"left 150% on negative secondary", trayPoint{-1900, 640}, secondary, trayRect{-1880, -360, 0, 720}, 144, trayRect{-1865, 120, -1415, 705}},
		{"right 200%", trayPoint{1910, 200}, monitor, trayRect{0, 0, 1880, 1080}, 192, trayRect{1260, 20, 1860, 800}},
		{"auto-hide top", trayPoint{950, 2}, monitor, monitor, 96, trayRect{800, 10, 1100, 400}},
		{"small secondary at 200%", trayPoint{-11, -1}, trayRect{-200, -200, 0, 0}, trayRect{-200, -200, 0, -10}, 192, trayRect{-180, -180, -20, -30}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := trayCardBounds(tc.anchor, tc.monitor, tc.work, tc.dpi, trayCardHeight); got != tc.want {
				t.Fatalf("bounds = %+v; want %+v", got, tc.want)
			}
		})
	}
}
