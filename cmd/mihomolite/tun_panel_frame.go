package main

import (
	"encoding/base64"
	"encoding/binary"
)

// Credentials travel only over the authenticated launcher/helper pipe. They
// grant access to the restricted gateway, never the elevated core controller.
const tunPanelFrameSize = 46

func encodeTunPanelFrame(port int, secret string) (frame [tunPanelFrameSize]byte) {
	frame[0] = 0xa2
	binary.LittleEndian.PutUint16(frame[1:3], uint16(port))
	copy(frame[3:], secret)
	return frame
}

func decodeTunPanelFrame(frame [tunPanelFrameSize]byte) (port int, secret string, ok bool) {
	port = int(binary.LittleEndian.Uint16(frame[1:3]))
	secret = string(frame[3:])
	raw, err := base64.RawURLEncoding.DecodeString(secret)
	return port, secret, frame[0] == 0xa2 && port != 0 && err == nil && len(raw) == 32 && base64.RawURLEncoding.EncodeToString(raw) == secret
}
