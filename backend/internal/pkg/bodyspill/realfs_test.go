//go:build unit && linux

package bodyspill

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func realConfig(dir string) Config {
	cfg := testConfig()
	cfg.Dir = dir
	cfg.MinFreeBytes = 1
	cfg.MaxBodyBytes = 128 << 20
	return cfg
}

func openReal(t *testing.T, dir string) *Store {
	t.Helper()
	s, err := Open(realConfig(dir))
	require.NoError(t, err)
	t.Cleanup(s.Close)
	return s
}

func storeIdle(t *testing.T, s *Store) {
	t.Helper()
	eventually(t, func() bool {
		st := s.State()
		return st.Writing == 0 && st.Files == 0 && st.DiskBytes == 0
	}, "store returns every resource")
}

func dirNames(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		names = append(names, e.Name())
	}
	return names
}

// 真实文件系统：落盘期间目录里没有任何条目，读回一致。
func TestRealFS_NoDirectoryEntry(t *testing.T) {
	for _, fallback := range []bool{false, true} {
		name := "anonymous file"
		if fallback {
			name = "create then unlink"
		}
		t.Run(name, func(t *testing.T) {
			forceFallbackCreate = fallback
			t.Cleanup(func() { forceFallbackCreate = false })
			dir := filepath.Join(t.TempDir(), "spill")
			s := openReal(t, dir)

			if fallback {
				// 删名之前文件必须是空的：没有任何字节先于删名写入。
				hookAfterFallbackCreate = func() {
					for _, entry := range dirNames(t, dir) {
						info, err := os.Stat(filepath.Join(dir, entry))
						require.NoError(t, err)
						require.Zero(t, info.Size())
					}
				}
				t.Cleanup(func() { hookAfterFallbackCreate = nil })
			}

			plain := pattern(3<<20 + 123)
			h, reject := s.Spill(SpillRequest{UserID: 1, Plain: plain})
			require.Equal(t, RejectNone, reject)
			waitDone(t, h)
			require.NoError(t, h.Err())
			require.Empty(t, dirNames(t, dir), "nothing on disk carries a name")

			lease, err := h.Read(context.Background(), (&budget{}).acquire)
			require.NoError(t, err)
			require.True(t, bytes.Equal(plain, lease.Bytes()))
			lease.Release()
			h.Close(Result{Outcome: OutcomeSucceeded})
			storeIdle(t, s)
		})
	}
}

// 退回路径删名失败：一个字节都不写，本次落盘失败。
func TestRealFS_UnlinkFailureWritesNothing(t *testing.T) {
	forceFallbackCreate = true
	removeFile = func(string) error { return errInjected }
	t.Cleanup(func() { forceFallbackCreate = false; removeFile = os.Remove })
	dir := filepath.Join(t.TempDir(), "spill")
	s := openReal(t, dir)

	h, reject := s.Spill(SpillRequest{UserID: 1, Plain: pattern(1 << 20)})
	require.Equal(t, RejectNone, reject)
	waitDone(t, h)
	require.ErrorIs(t, h.Err(), ErrWriteFailed)
	require.ErrorIs(t, h.Err(), errInjected)
	names := dirNames(t, dir)
	require.Len(t, names, 1, "the name could not be removed")
	info, err := os.Stat(filepath.Join(dir, names[0]))
	require.NoError(t, err)
	require.Zero(t, info.Size(), "no byte was written to a file that still has a name")
	storeIdle(t, s)
}

// 启动清理只删组件自己命名的普通文件。
func TestRealFS_StartupCleanup(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "spill")
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "spill-dir.tmp"), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "spill-123.tmp"), nil, 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "spill-456.tmp"), []byte("x"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "keep.txt"), []byte("keep"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "spill-nope.dat"), nil, 0o600))
	outside := filepath.Join(t.TempDir(), "outside")
	require.NoError(t, os.WriteFile(outside, []byte("outside"), 0o600))
	require.NoError(t, os.Symlink(outside, filepath.Join(dir, "spill-link.tmp")))

	openReal(t, dir)
	require.ElementsMatch(t, []string{"spill-dir.tmp", "keep.txt", "spill-nope.dat", "spill-link.tmp"}, dirNames(t, dir))
	got, err := os.ReadFile(outside)
	require.NoError(t, err)
	require.Equal(t, "outside", string(got), "links are not followed")

	info, err := os.Stat(dir)
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0o700), info.Mode().Perm())
}

func TestRealFS_RefusesSymlinkedDir(t *testing.T) {
	base := t.TempDir()
	target := filepath.Join(base, "target")
	require.NoError(t, os.Mkdir(target, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(target, "spill-1.tmp"), nil, 0o600))
	link := filepath.Join(base, "link")
	require.NoError(t, os.Symlink(target, link))

	// 末尾的斜杠会让系统调用穿过链接；规范化之后同样被拒绝。
	for _, dir := range []string{link, link + "/", link + "//", link + "/."} {
		_, err := Open(realConfig(dir))
		require.Error(t, err, dir)
		require.Equal(t, []string{"spill-1.tmp"}, dirNames(t, target), "nothing behind the link was touched (%s)", dir)
	}
}

// ---- 子进程：强杀后不留残留 ----

const (
	helperEnv     = "BODYSPILL_HELPER"
	helperDirEnv  = "BODYSPILL_HELPER_DIR"
	helperReady   = "READY"
	helperBigSize = 64 << 20
)

// TestHelperProcess 不是测试：它是被父测试重新执行的子进程。
func TestHelperProcess(t *testing.T) {
	mode := os.Getenv(helperEnv)
	if mode == "" {
		t.Skip("helper process only")
	}
	dir := os.Getenv(helperDirEnv)
	ready := func() {
		_, _ = os.Stdout.WriteString(helperReady + "\n")
		select {}
	}
	if mode == "fallback" {
		forceFallbackCreate = true
		hookAfterFallbackCreate = ready
	}
	s, err := Open(realConfig(dir))
	if err != nil {
		os.Exit(3)
	}
	h, reject := s.Spill(SpillRequest{UserID: 1, Plain: pattern(helperBigSize)})
	if reject != RejectNone {
		os.Exit(4)
	}
	<-h.Done()
	if h.Err() != nil {
		os.Exit(5)
	}
	for s.State().Writing != 0 {
		time.Sleep(time.Millisecond)
	}
	ready()
}

func startHelper(t *testing.T, mode, dir string) *exec.Cmd {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=^TestHelperProcess$")
	cmd.Env = append(os.Environ(), helperEnv+"="+mode, helperDirEnv+"="+dir)
	stdout, err := cmd.StdoutPipe()
	require.NoError(t, err)
	require.NoError(t, cmd.Start())
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })

	lines := make(chan string, 1)
	go func() {
		scanner := bufio.NewScanner(stdout)
		for scanner.Scan() {
			if strings.TrimSpace(scanner.Text()) == helperReady {
				lines <- helperReady
				return
			}
		}
		close(lines)
	}()
	select {
	case line, ok := <-lines:
		require.True(t, ok && line == helperReady, "helper exited before it was ready")
	case <-time.After(60 * time.Second):
		t.Fatal("helper never became ready")
	}
	return cmd
}

func kill(t *testing.T, cmd *exec.Cmd) {
	t.Helper()
	require.NoError(t, cmd.Process.Signal(syscall.SIGKILL))
	err := cmd.Wait()
	var exit *exec.ExitError
	require.True(t, errors.As(err, &exit), "the helper was killed, not exited: %v", err)
}

// 子进程落盘 64MiB 并刷盘后被强杀：目录为空，磁盘占用回落。
func TestRealFS_KilledProcessLeavesNothing(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "spill")
	require.NoError(t, os.MkdirAll(dir, 0o700))
	const margin = 48 << 20
	free := func() int64 {
		n, err := realFS{}.statfs(dir)
		require.NoError(t, err)
		return n
	}

	before := free()
	cmd := startHelper(t, "anon", dir)
	during := free()
	require.Empty(t, dirNames(t, dir))
	require.LessOrEqual(t, during, before-margin, "the spilled body occupies disk space while the process lives")

	kill(t, cmd)
	require.Empty(t, dirNames(t, dir))
	eventually(t, func() bool { return free() >= during+margin }, "disk space comes back after the kill")
}

// 退回路径在「已创建、未删名」处被强杀：下次启动把残留的空文件清掉。
func TestRealFS_KilledBeforeUnlinkIsCleanedOnNextOpen(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "spill")
	cmd := startHelper(t, "fallback", dir)
	names := dirNames(t, dir)
	require.Len(t, names, 1)
	info, err := os.Stat(filepath.Join(dir, names[0]))
	require.NoError(t, err)
	require.Zero(t, info.Size())
	kill(t, cmd)
	require.Len(t, dirNames(t, dir), 1, "the kill leaves the empty named file behind")

	openReal(t, dir)
	require.Empty(t, dirNames(t, dir))
}

// 路径里的 ".." 会在解析符号链接之前被折叠成另一个目录：一律拒绝，两边都不碰。
func TestRealFS_RefusesDotDot(t *testing.T) {
	base := t.TempDir()
	volume := filepath.Join(t.TempDir(), "volume")
	require.NoError(t, os.MkdirAll(filepath.Join(volume, "version"), 0o700))
	require.NoError(t, os.MkdirAll(filepath.Join(volume, "spill"), 0o700))
	require.NoError(t, os.MkdirAll(filepath.Join(base, "spill"), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(volume, "spill", "spill-real.tmp"), nil, 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(base, "spill", "spill-other.tmp"), nil, 0o600))
	require.NoError(t, os.Symlink(filepath.Join(volume, "version"), filepath.Join(base, "link")))

	// 系统把它解析到 volume/spill，Clean 会把它折叠成 base/spill。
	_, err := Open(realConfig(filepath.Join(base, "link") + "/../spill"))
	require.Error(t, err)
	require.Equal(t, []string{"spill-real.tmp"}, dirNames(t, filepath.Join(volume, "spill")))
	require.Equal(t, []string{"spill-other.tmp"}, dirNames(t, filepath.Join(base, "spill")))

	_, err = Open(realConfig(base + "/spill/../spill"))
	require.Error(t, err)
	require.Equal(t, []string{"spill-other.tmp"}, dirNames(t, filepath.Join(base, "spill")))
}
