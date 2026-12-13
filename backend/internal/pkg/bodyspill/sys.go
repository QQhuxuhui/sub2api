package bodyspill

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

// spillFile 是组件对一个落盘文件的全部操作。
type spillFile interface {
	Write(p []byte) (int, error)
	ReadAt(p []byte, off int64) (int, error)
	// Sync 把数据刷到盘上；DropCache 建议内核丢弃这个文件的页缓存。
	Sync() error
	DropCache() error
	Close() error
}

// fileSystem 是组件用到的文件系统能力，测试里换成可控的实现。
type fileSystem interface {
	// createAnon 在 dir 下建一个没有目录项的文件。
	createAnon(dir string) (spillFile, error)
	// statfs 返回 dir 所在挂载点对非特权用户可用的字节数。
	statfs(dir string) (int64, error)
	// cleanup 准备专用目录并清掉上次进程留下的组件文件。
	cleanup(dir string) error
}

// clock 抽象时间与定时器。AfterFunc 返回的 stop 与 time.Timer.Stop 同义。
type clock interface {
	Now() time.Time
	AfterFunc(d time.Duration, f func()) (stop func() bool)
}

type realClock struct{}

func (realClock) Now() time.Time { return time.Now() }

func (realClock) AfterFunc(d time.Duration, f func()) func() bool {
	return time.AfterFunc(d, f).Stop
}

// fallbackPattern 是退回路径（创建后立即删名）使用的文件名模式；启动清理只认它。
const fallbackPattern = "spill-*.tmp"

// 以下两个变量只为测试而存在：在「已创建、未删名」处插入动作，以及替换删除。
var (
	hookAfterFallbackCreate func()
	removeFile              = os.Remove
)

// createUnlinked 是没有匿名临时文件时的退回路径：创建后立即删除目录项，删除
// 成功才把文件交出去，所以磁盘上不会出现带名字的密文。
func createUnlinked(dir string) (*os.File, error) {
	f, err := os.CreateTemp(dir, fallbackPattern)
	if err != nil {
		return nil, err
	}
	if hookAfterFallbackCreate != nil {
		hookAfterFallbackCreate()
	}
	name := f.Name()
	if err := removeFile(name); err != nil {
		_ = f.Close()
		_ = removeFile(name)
		return nil, fmt.Errorf("unlink spill file before use: %w", err)
	}
	return f, nil
}

// prepareDir 建专用目录并删除上次进程在退回路径上可能留下的空文件。只删名字
// 匹配 fallbackPattern 的普通文件，不递归、不跟随链接，其它条目不动。
func prepareDir(dir string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	info, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return errors.New("bodyspill: spill dir must be a real directory, not a link")
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if matched, _ := filepath.Match(fallbackPattern, entry.Name()); !matched {
			continue
		}
		if !entry.Type().IsRegular() {
			continue
		}
		if err := os.Remove(filepath.Join(dir, entry.Name())); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	return nil
}
