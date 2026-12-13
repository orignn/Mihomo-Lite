//go:build windows

package main

import (
	"errors"

	"golang.org/x/sys/windows"
)

func acquireLogRotationFile(path string) (func() error, error) {
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return nil, err
	}
	attributes, err := windows.GetFileAttributes(name)
	if err != nil {
		if errors.Is(err, windows.ERROR_FILE_NOT_FOUND) || errors.Is(err, windows.ERROR_PATH_NOT_FOUND) {
			return nil, nil
		}
		return nil, err
	}
	if attributes&windows.FILE_ATTRIBUTE_READONLY != 0 {
		return nil, errRotationDeferred
	}
	// Holding DELETE access with delete sharing prevents new incompatible opens
	// while the checked slots are being renamed, closing the preflight race.
	handle, err := windows.CreateFile(name, windows.DELETE,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
		nil, windows.OPEN_EXISTING, windows.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		if errors.Is(err, windows.ERROR_SHARING_VIOLATION) || errors.Is(err, windows.ERROR_LOCK_VIOLATION) || errors.Is(err, windows.ERROR_ACCESS_DENIED) {
			return nil, errRotationDeferred
		}
		return nil, err
	}
	return func() error { return windows.CloseHandle(handle) }, nil
}
