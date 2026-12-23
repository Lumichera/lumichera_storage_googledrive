package googledrive

import (
	"context"
	"fmt"
	"sync"

	"lumichera_storage_googledrive/internal/sdk/core/storage"
)

// uploadMemoryBudget 对单实例内并发上传缓冲进行字节级计量与背压，
// 确保 sessionUpload 与并行的 UploadRange 共同遵守 upload_memory_mb 预算。
type uploadMemoryBudget struct {
	limit  int64
	mu     sync.Mutex
	used   int64
	notify chan struct{}
}

func newUploadMemoryBudget(limit int64) *uploadMemoryBudget {
	return &uploadMemoryBudget{
		limit:  limit,
		notify: make(chan struct{}),
	}
}

// Acquire 在分配 bytes 字节上传缓冲前预占预算；释放函数幂等且在完成或取消时立即归还预算。
func (b *uploadMemoryBudget) Acquire(ctx context.Context, bytes int64) (func(), error) {
	if b == nil || bytes <= 0 {
		return func() {}, nil
	}
	if b.limit > 0 && bytes > b.limit {
		return nil, storage.FieldError("fragment_size", fmt.Errorf(
			"%w: upload buffer %d bytes exceeds upload memory budget %d",
			storage.ErrInvalidRequest, bytes, b.limit))
	}
	for {
		b.mu.Lock()
		if err := ctx.Err(); err != nil {
			b.mu.Unlock()
			return nil, err
		}
		if b.limit <= 0 || b.used+bytes <= b.limit {
			b.used += bytes
			b.mu.Unlock()
			var once sync.Once
			return func() {
				once.Do(func() {
					b.mu.Lock()
					b.used -= bytes
					if b.used < 0 {
						b.used = 0
					}
					close(b.notify)
					b.notify = make(chan struct{})
					b.mu.Unlock()
				})
			}, nil
		}
		waitCh := b.notify
		b.mu.Unlock()

		select {
		case <-waitCh:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
}

// Used 返回当前已占用的上传缓冲字节数（供测试观测）。
func (b *uploadMemoryBudget) Used() int64 {
	if b == nil {
		return 0
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.used
}
