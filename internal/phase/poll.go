package phase

import (
	"context"

	"github.com/onmk613/kphase/internal/util/waitx"
)

// PollOptions 控制一次 phase 轮询等待。
// 零值语义与 waitx.Options 一致：Timeout/Interval<=0 取默认，
// 次数上限在 Timeout<=0 时由 waitx.DefaultMaxAttempts 兜底。
//
// 这是给 phase 实现使用的便利别名；不实现 phase 的组件（例如 etcdbackup）
// 应直接使用 internal/util/waitx，避免为轮询而依赖 phase 框架。
type PollOptions = waitx.Options

// Poll 反复执行 attempt，直到它报告完成、ctx 被取消、或超过 Timeout/次数上限。
// 唯一实现在 internal/util/waitx；phase 统一通过这一层调用。
func Poll(ctx context.Context, opts PollOptions, attempt func() (bool, error)) error {
	return waitx.Poll(ctx, opts, attempt)
}
