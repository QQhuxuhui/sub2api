//go:build !linux

package bodyspill

import (
	"errors"
	"os"
)

type realFS struct{}

type osFile struct{ *os.File }

func (f osFile) DropCache() error { return nil }

func (realFS) createAnon(dir string) (spillFile, error) {
	f, err := createUnlinked(dir)
	if err != nil {
		return nil, err
	}
	return osFile{f}, nil
}

// 非 Linux 平台不提供挂载点剩余空间，准入因此一律得到 disk_unknown：组件可以
// 编译，但不会落盘。
func (realFS) statfs(string) (int64, error) {
	return 0, errors.New("bodyspill: free space sampling is only implemented on linux")
}

func (realFS) cleanup(dir string) error { return prepareDir(dir) }
