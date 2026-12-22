//go:build unix

package storage

import (
	"fmt"
	"os"
	"syscall"
)

func open(p string) (*os.File, error) {
	fp, err := os.OpenFile(p, os.O_RDONLY|syscall.O_NONBLOCK|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return nil, err
	}

	fi, err := fp.Stat()
	if err != nil {
		_ = fp.Close()
		return nil, err
	}

	if !fi.Mode().IsRegular() && !fi.IsDir() {
		_ = fp.Close()
		return nil, fmt.Errorf("%s: not a regular file (%s)", p, fi.Mode())
	}

	return fp, nil
}
