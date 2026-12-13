//go:build unit

package bodyspill

import (
	"fmt"
	"io"
	"testing"
)

// discardFS 的文件丢弃写入的内容，这样基准量到的只有加密写入自身的分配。
type discardFS struct{}

type discardFile struct{}

func (discardFS) createAnon(string) (spillFile, error) { return discardFile{}, nil }
func (discardFS) statfs(string) (int64, error)         { return 1 << 40, nil }
func (discardFS) cleanup(string) error                 { return nil }

func (discardFile) Write(p []byte) (int, error)       { return len(p), nil }
func (discardFile) ReadAt([]byte, int64) (int, error) { return 0, io.EOF }
func (discardFile) Sync() error                       { return nil }
func (discardFile) DropCache() error                  { return nil }
func (discardFile) Close() error                      { return nil }

// 加密写入的额外内存不随正文大小增长：1MiB 与 16MiB 的 B/op 应当相近（都约为
// 一个 1MiB 分段缓冲）。运行：
//
//	go test -tags=unit -run '^$' -bench SpillWrite -benchmem ./internal/pkg/bodyspill
func BenchmarkSpillWrite(b *testing.B) {
	for _, size := range []int{1 << 20, 16 << 20} {
		b.Run(fmt.Sprintf("%dMiB", size>>20), func(b *testing.B) {
			s, err := open(testConfig(), discardFS{}, realClock{})
			if err != nil {
				b.Fatal(err)
			}
			plain := pattern(size)
			b.SetBytes(int64(size))
			b.ReportAllocs()
			for b.Loop() {
				h, reject := s.Spill(SpillRequest{UserID: 1, Plain: plain})
				if reject != RejectNone {
					b.Fatal(reject)
				}
				<-h.Done()
				if h.Err() != nil {
					b.Fatal(h.Err())
				}
				h.Close(Result{Outcome: OutcomeSucceeded})
				for s.State().Files != 0 || s.State().Writing != 0 {
				}
			}
		})
	}
}
