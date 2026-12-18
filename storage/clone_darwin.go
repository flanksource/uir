package storage

import "golang.org/x/sys/unix"

func reflinkDatabase(source, destination string) (string, error) {
	return "clonefile", unix.Clonefile(source, destination, 0)
}
