package bodyobs

import (
	"bufio"
	"os"
	"path/filepath"
	"runtime/metrics"
	"strconv"
	"strings"
)

const heapObjectsMetric = "/memory/classes/heap/objects:bytes"

// HeapObjectsBytes 返回 Go 堆上存活对象与尚未清扫对象占用的字节数。
func HeapObjectsBytes() (int64, bool) {
	sample := []metrics.Sample{{Name: heapObjectsMetric}}
	metrics.Read(sample)
	if sample[0].Value.Kind() != metrics.KindUint64 {
		return 0, false
	}
	return int64(sample[0].Value.Uint64()), true
}

// CgroupMemory 返回本进程所在 cgroup 的内存用量与 cgroup 路径。读不到时 ok 为
// false；不回退到宿主机数值。
func CgroupMemory() (used int64, cgroupPath string, ok bool) {
	return readCgroupMemory("/proc/self/cgroup", "/sys/fs/cgroup")
}

func readCgroupMemory(procCgroupFile, sysRoot string) (int64, string, bool) {
	f, err := os.Open(procCgroupFile)
	if err != nil {
		return 0, "", false
	}
	defer func() { _ = f.Close() }()

	v2Path, v1Path := "", ""
	hasV2, hasV1 := false, false
	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		// 每行形如 hierarchy-ID:controller-list:cgroup-path
		parts := strings.SplitN(scanner.Text(), ":", 3)
		if len(parts) != 3 {
			continue
		}
		switch {
		case parts[0] == "0" && parts[1] == "":
			v2Path, hasV2 = parts[2], true
		case containsController(parts[1], "memory"):
			v1Path, hasV1 = parts[2], true
		}
	}

	if hasV2 {
		// 容器内 cgroup 命名空间通常把自身目录映射为挂载根，所以两处都试。
		for _, dir := range []string{filepath.Join(sysRoot, v2Path), sysRoot} {
			if v, ok := readInt64File(filepath.Join(dir, "memory.current")); ok {
				return v, v2Path, true
			}
		}
	}
	if hasV1 {
		for _, dir := range []string{filepath.Join(sysRoot, "memory", v1Path), filepath.Join(sysRoot, "memory")} {
			if v, ok := readInt64File(filepath.Join(dir, "memory.usage_in_bytes")); ok {
				return v, v1Path, true
			}
		}
	}
	switch {
	case hasV2:
		return 0, v2Path, false
	case hasV1:
		return 0, v1Path, false
	}
	return 0, "", false
}

func containsController(list, name string) bool {
	for _, c := range strings.Split(list, ",") {
		if c == name {
			return true
		}
	}
	return false
}

func readInt64File(path string) (int64, bool) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return 0, false
	}
	v, err := strconv.ParseInt(strings.TrimSpace(string(raw)), 10, 64)
	if err != nil || v < 0 {
		return 0, false
	}
	return v, true
}
