package storage

import (
	"errors"
	"os"

	"golang.org/x/sys/unix"
)

func reflinkDatabase(source, destination string) (strategy string, err error) {
	in, err := os.Open(source)
	if err != nil {
		return "", err
	}
	defer func() { err = errors.Join(err, in.Close()) }()
	out, err := os.OpenFile(destination, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return "", err
	}
	defer func() { err = errors.Join(err, out.Close()) }()
	return "ficlone", unix.IoctlFileClone(int(out.Fd()), int(in.Fd()))
}
