package volume

import (
	"os"
	"strings"

	"golang.org/x/sys/windows"
)

func openForPath(root *os.Root, name string) (*os.File, error) {
	return root.Open(name)
}

func getFilePath(file *os.File) (string, error) {
	handle := windows.Handle(file.Fd())
	buf := make([]uint16, 260)

	for {
		n, err := windows.GetFinalPathNameByHandle(
			handle,
			&buf[0],
			uint32(len(buf)),
			0,
		)
		if err != nil {
			return "", err
		}

		if n >= uint32(len(buf)) {
			buf = make([]uint16, n+1)
			continue
		}

		path := windows.UTF16ToString(buf[:n])

		// Normalize extended-length UNC paths.
		if strings.HasPrefix(path, `\\?\UNC\`) {
			return `\\` + path[8:], nil
		}

		// Normalize extended-length drive paths.
		return strings.TrimPrefix(path, `\\?\`), nil
	}
}
