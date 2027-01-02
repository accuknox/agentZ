//go:build !linux

package filesystem

import (
	"fmt"
	"io/fs"
)

func identity(info fs.FileInfo) string {
	return fmt.Sprintf(`"%x-%x"`, info.ModTime().UnixNano(), info.Size())
}
