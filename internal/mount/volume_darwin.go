package mount

import (
	"errors"
	"golang.org/x/sys/unix"
	"os"
)

// Avoid stat on unreachable network mounts: only inspect the kernel table.
func volumes() ([]volume, error) {
	n, err := unix.Getfsstat(nil, unix.MNT_NOWAIT)
	if err != nil {
		return nil, err
	}
	list := make([]unix.Statfs_t, n+16)
	n, err = unix.Getfsstat(list, unix.MNT_NOWAIT)
	if err != nil {
		return nil, err
	}
	if n >= len(list) {
		return nil, errors.New("mount table changed; retry")
	}
	var out []volume
	for _, fs := range list[:n] {
		if fs.Owner != uint32(os.Getuid()) {
			continue
		}
		out = append(out, volume{unix.ByteSliceToString(fs.Fstypename[:]), unix.ByteSliceToString(fs.Mntfromname[:]), unix.ByteSliceToString(fs.Mntonname[:]), fs.Fsid.Val})
	}
	return out, nil
}
