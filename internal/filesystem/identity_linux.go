package filesystem

import (
	"fmt"
	"io/fs"
	"syscall"
)

// identity is a strong validator for a file's content. A replacement has
// another inode, and any write in place moves the change time.
func identity(info fs.FileInfo) string {
	stat := info.Sys().(*syscall.Stat_t)
	return fmt.Sprintf(`"%x-%x-%x"`, stat.Ino, stat.Ctim.Nano(), info.Size())
}
