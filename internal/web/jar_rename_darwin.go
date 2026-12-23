package web

import "golang.org/x/sys/unix"

func renameJarExclusive(parent int, from, to string) error {
	return unix.RenameatxNp(parent, from, parent, to, unix.RENAME_EXCL)
}

func swapJarBackupDirs(parent int, from, to string) error {
	return unix.RenameatxNp(parent, from, parent, to, unix.RENAME_SWAP)
}
