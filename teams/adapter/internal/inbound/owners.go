//go:build unix

package inbound

import (
	"encoding/json"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"

	"golang.org/x/sys/unix"
)

func ownedByRoot(fi fs.FileInfo) bool {
	stat, ok := fi.Sys().(*syscall.Stat_t)
	return ok && stat.Uid == 0
}

// Match gchat's trust boundary. Pin the directory before opening its child,
// and check ownership and mode on the same descriptors we read.
func (r *Reader) owner(tenant, user string) bool {
	path := r.cfg.Owners
	if !filepath.IsAbs(path) || tenant == "" || user == "" {
		return false
	}
	flags := unix.O_RDONLY | unix.O_NOFOLLOW | unix.O_CLOEXEC
	dir := filepath.Dir(path)
	fd, err := unix.Open(dir, flags|unix.O_DIRECTORY, 0)
	if err != nil {
		return false
	}
	d := os.NewFile(uintptr(fd), dir)
	defer d.Close()
	info, err := d.Stat()
	if err != nil || !info.IsDir() || !r.isRoot(info) || info.Mode().Perm()&022 != 0 {
		return false
	}
	fd, err = unix.Openat(int(d.Fd()), filepath.Base(path), flags|unix.O_NONBLOCK, 0)
	if err != nil {
		return false
	}
	f := os.NewFile(uintptr(fd), path)
	defer f.Close()
	info, err = f.Stat()
	if err != nil || !info.Mode().IsRegular() || !r.isRoot(info) || info.Mode().Perm()&022 != 0 {
		return false
	}
	const limit = 64 << 10
	b, err := io.ReadAll(io.LimitReader(f, limit+1))
	var doc struct {
		Owners []struct{ TenantID, UserID string }
	}
	if err != nil || len(b) > limit || json.Unmarshal(b, &doc) != nil {
		return false
	}
	for _, o := range doc.Owners {
		if o.TenantID == tenant && o.UserID == user {
			return true
		}
	}
	return false
}
