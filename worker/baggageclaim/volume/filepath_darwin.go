package volume

import (
	"os"
	"unsafe"

	"golang.org/x/sys/unix"
)

func openForPath(root *os.Root, name string) (*os.File, error) {
	return root.OpenFile(name, os.O_RDONLY|unix.O_NONBLOCK, 0)
}

func getFilePath(file *os.File) (string, error) {
	var buf [unix.PathMax]byte

	err := unix.FcntlFlock(
		file.Fd(),
		unix.F_GETPATH,
		(*unix.Flock_t)(unsafe.Pointer(&buf[0])),
	)
	if err != nil {
		return "", err
	}

	return unix.ByteSliceToString(buf[:]), nil
}
