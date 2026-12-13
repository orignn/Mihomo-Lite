package main

import "testing"

func TestTunPanelFrame(t *testing.T) {
	secret, err := randomSecret()
	if err != nil {
		t.Fatal(err)
	}
	frame := encodeTunPanelFrame(19090, secret)
	port, got, ok := decodeTunPanelFrame(frame)
	if !ok || port != 19090 || got != secret {
		t.Fatal("panel frame roundtrip failed")
	}
	for _, index := range []int{0, 3, tunPanelFrameSize - 1} {
		bad := frame
		bad[index] = '!'
		if _, _, ok := decodeTunPanelFrame(bad); ok {
			t.Fatalf("accepted corrupt field %d", index)
		}
	}
	frame[1], frame[2] = 0, 0
	if _, _, ok := decodeTunPanelFrame(frame); ok {
		t.Fatal("accepted zero port")
	}
}
