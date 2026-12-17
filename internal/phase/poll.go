package phase

import (
	"context"
	"time"

	"github.com/onmk613/kphase/internal/util/waitx"
)

// PollOptions 控制一次 phase 轮询等待。
// 零值语义与 waitx.Options 一致：Timeout/Interval<=0 取默认，
// 次数上限在 Timeout<=0 时由 waitx.DefaultMaxAttempts 兜底。
type PollOptions = waitx.Options

// Poll 反复执行 attempt，直到它报告完成、ctx 被取消、或超过 Timeout/次数上限。
// 唯一实现在 internal/util/waitx；这里保留名字是为了不改 4 个 phase 的调用点。
func Poll(ctx context.Context, opts PollOptions, attempt func() (bool, error)) error {
	if opts.Interval <= 0 {
		opts.Interval = time.Second
	}
	return waitx.Poll(ctx, opts, attempt)
}
