package main

import (
	"errors"
	"os"
	"strconv"
)

func acquireLogRotationHandles(path string, backups int) (func(), error) {
	closers := make([]func() error, 0, backups+1)
	release := func() {
		for i := len(closers) - 1; i >= 0; i-- {
			_ = closers[i]()
		}
	}
	for i := 0; i <= backups; i++ {
		candidate := path
		if i > 0 {
			candidate += "." + strconv.Itoa(i)
		}
		info, err := os.Lstat(candidate)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			release()
			return nil, err
		}
		if !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 {
			release()
			return nil, errors.New("log rotation target changed")
		}
		closeFile, err := acquireLogRotationFile(candidate)
		if err != nil {
			release()
			return nil, err
		}
		if closeFile != nil {
			if i == backups {
				// The oldest slot is removed first. Holding its handle would
				// keep the deleted name pending and block the following rename.
				// A new reader can only make that first removal fail harmlessly.
				if err := closeFile(); err != nil {
					release()
					return nil, err
				}
			} else {
				closers = append(closers, closeFile)
			}
		}
	}
	return release, nil
}
