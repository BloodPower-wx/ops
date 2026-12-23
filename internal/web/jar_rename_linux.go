package web

import "golang.org/x/sys/unix"

func renameJarExclusive(parent int, from, to string) error {
	return unix.Renameat2(parent, from, parent, to, unix.RENAME_NOREPLACE)
}

func swapJarBackupDirs(parent int, from, to string) error {
	return unix.Renameat2(parent, from, parent, to, unix.RENAME_EXCHANGE)
}
