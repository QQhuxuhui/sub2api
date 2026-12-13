//go:build linux

package bodyspill

import (
	"errors"
	"os"

	"golang.org/x/sys/unix"
)

type realFS struct{}

type osFile struct{ *os.File }

func (f osFile) Sync() error { return unix.Fdatasync(int(f.Fd())) }

func (f osFile) DropCache() error {
	return unix.Fadvise(int(f.Fd()), 0, 0, unix.FADV_DONTNEED)
}

// 只为测试而存在：强制走退回路径。
var forceFallbackCreate bool

func (realFS) createAnon(dir string) (spillFile, error) {
	if !forceFallbackCreate {
		fd, err := unix.Open(dir, unix.O_TMPFILE|unix.O_RDWR|unix.O_CLOEXEC, 0o600)
		if err == nil {
			return osFile{os.NewFile(uintptr(fd), "bodyspill")}, nil
		}
		// 只有「这个文件系统或内核不支持匿名临时文件」才退回；空间、权限、
		// 描述符耗尽等错误原样返回。
		if !errors.Is(err, unix.EOPNOTSUPP) && !errors.Is(err, unix.EISDIR) && !errors.Is(err, unix.EINVAL) {
			return nil, err
		}
	}
	f, err := createUnlinked(dir)
	if err != nil {
		return nil, err
	}
	return osFile{f}, nil
}

func (realFS) statfs(dir string) (int64, error) {
	var st unix.Statfs_t
	if err := unix.Statfs(dir, &st); err != nil {
		return 0, err
	}
	return int64(st.Bavail) * int64(st.Bsize), nil
}

func (realFS) cleanup(dir string) error { return prepareDir(dir) }
