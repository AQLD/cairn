//go:build unix

package save

import (
	"os"
	"path"
	"time"

	"golang.org/x/sys/unix"
)

// Lchtimes sets the times of name, inside root, without following it if it is
// a symbolic link. os.Root has no such call, and a plain path would follow a
// parent folder that is itself a link, possibly out of root (an image or
// archive can make one): so the parent is opened through root, and the link's
// times set relative to that folder.
func Lchtimes(root *os.Root, name string, t time.Time) error {
	dir, err := root.Open(path.Dir(name))
	if err != nil {
		return err
	}
	defer dir.Close()
	ts := unix.NsecToTimespec(t.UnixNano())
	return unix.UtimesNanoAt(int(dir.Fd()), path.Base(name), []unix.Timespec{ts, ts}, unix.AT_SYMLINK_NOFOLLOW)
}
