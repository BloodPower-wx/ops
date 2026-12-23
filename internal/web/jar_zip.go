package web

import (
	"archive/zip"
	"bufio"
	"context"
	"encoding/binary"
	"errors"
	"io"
	"os"
)

const (
	maxJarDirectoryBytes = 16 << 20
	maxJarEntries        = 128 << 10
	maxJarManifestBytes  = 8 << 20
)

var errJarZipBudget = errors.New("JAR directory exceeds validation budget")

func validateJar(ctx context.Context, file *os.File, size int64) error {
	invalid := jarError{422, "文件不是可读取的 JAR，请选择包含 META-INF/MANIFEST.MF 的 JAR"}
	var magic [4]byte
	if _, err := file.ReadAt(magic[:], 0); err != nil || string(magic[:]) != "PK\x03\x04" {
		return invalid
	}
	if err := checkJarDirectory(ctx, file, size); err != nil {
		if errors.Is(err, errJarZipBudget) {
			return jarError{422, "JAR 的 ZIP 中央目录超过 16 MiB 或包含超过 131072 个条目"}
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return invalid
	}
	archive, err := zip.NewReader(file, size)
	if err != nil {
		return invalid
	}
	for _, entry := range archive.File {
		if entry.Name != "META-INF/MANIFEST.MF" || entry.FileInfo().IsDir() {
			continue
		}
		manifest, err := entry.Open()
		if err != nil {
			return invalid
		}
		defer manifest.Close()
		n, err := io.Copy(io.Discard, io.LimitReader(jarContextReader{ctx, manifest}, maxJarManifestBytes+1))
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return invalid
		}
		if n > maxJarManifestBytes {
			return jarError{422, "JAR 的 META-INF/MANIFEST.MF 超过 8 MiB"}
		}
		return nil
	}
	return invalid
}

// archive/zip builds an in-memory index, so verify the size and actual
// number of directory records before calling it. JARs use a single ZIP volume.
func checkJarDirectory(ctx context.Context, file io.ReaderAt, size int64) error {
	const (
		endSize           = 22
		zip64LocatorSize  = 20
		zip64EndSize      = 56
		directoryHeadSize = 46
	)
	le := binary.LittleEndian
	tail := make([]byte, min(size, endSize+65535))
	if _, err := file.ReadAt(tail, size-int64(len(tail))); err != nil {
		return err
	}
	end := len(tail) - endSize
	for end >= 0 && string(tail[end:end+4]) != "PK\x05\x06" {
		end--
	}
	if end < 0 {
		return zip.ErrFormat
	}
	record := tail[end:]
	if int(le.Uint16(record[20:])) > len(record)-endSize || le.Uint32(record[4:]) != 0 {
		return zip.ErrFormat
	}
	endOffset := size - int64(len(tail)-end)
	countOnDisk := uint64(le.Uint16(record[8:]))
	count := uint64(le.Uint16(record[10:]))
	length := uint64(le.Uint32(record[12:]))
	offset := uint64(le.Uint32(record[16:]))
	if (count == 0xffff || length == 0xffffffff || offset == 0xffffffff) && endOffset >= zip64LocatorSize {
		var locator [zip64LocatorSize]byte
		if _, err := file.ReadAt(locator[:], endOffset-zip64LocatorSize); err != nil {
			return err
		}
		if string(locator[:4]) == "PK\x06\x07" {
			zip64Offset := le.Uint64(locator[8:])
			if le.Uint32(locator[4:]) != 0 || le.Uint32(locator[16:]) != 1 ||
				endOffset < zip64LocatorSize+zip64EndSize || zip64Offset > uint64(endOffset-zip64LocatorSize-zip64EndSize) {
				return zip.ErrFormat
			}
			var zip64 [zip64EndSize]byte
			if _, err := file.ReadAt(zip64[:], int64(zip64Offset)); err != nil {
				return err
			}
			if string(zip64[:4]) != "PK\x06\x06" || le.Uint64(zip64[16:]) != 0 {
				return zip.ErrFormat
			}
			countOnDisk = le.Uint64(zip64[24:])
			count = le.Uint64(zip64[32:])
			length = le.Uint64(zip64[40:])
			offset = le.Uint64(zip64[48:])
			endOffset = int64(zip64Offset)
		}
	}
	if count > maxJarEntries || length > maxJarDirectoryBytes {
		return errJarZipBudget
	}
	if countOnDisk != count || count == 0 || count > length/directoryHeadSize ||
		length > uint64(endOffset) || offset != uint64(endOffset)-length {
		return zip.ErrFormat
	}
	reader := bufio.NewReader(io.NewSectionReader(file, int64(offset), int64(length)))
	var header [directoryHeadSize]byte
	for range count {
		if err := ctx.Err(); err != nil {
			return err
		}
		if _, err := io.ReadFull(reader, header[:]); err != nil || string(header[:4]) != "PK\x01\x02" {
			return zip.ErrFormat
		}
		// Skip the filename, extra fields and comment without allocating them.
		variable := int(le.Uint16(header[28:])) + int(le.Uint16(header[30:])) + int(le.Uint16(header[32:]))
		if _, err := reader.Discard(variable); err != nil {
			return zip.ErrFormat
		}
	}
	if _, err := reader.ReadByte(); err != io.EOF {
		return zip.ErrFormat
	}
	return nil
}
