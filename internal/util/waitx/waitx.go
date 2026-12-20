package waitx

import (
	"context"
	"errors"
	"fmt"
	"time"
)

// ErrTimeout 表示等待在给定超时/次数内没有就绪。
// 用 errors.Is 判断，调用方再补面向用户的建议文案。
var ErrTimeout = errors.New("wait timed out")

// DefaultMaxAttempts 是 Timeout<=0 时的兜底次数上限。
// 没有它，Timeout<=0 + 不推进时钟的 Sleep 会死循环到 ctx 取消。
const DefaultMaxAttempts = 10000

// Options 控制一次轮询等待。
type Options struct {
	// Timeout 是总时长上限；<=0 表示只受 MaxAttempts 与 ctx 约束。
	Timeout time.Duration
	// Interval 是两次尝试之间的等待；<=0 时取 1s。
	Interval time.Duration
	// MaxAttempts 是次数上限；<=0 时按 Timeout 推算（至少 1 次），
	// Timeout 也为 0 时取 DefaultMaxAttempts。
	MaxAttempts int
	// Clock 可注入（假时钟）；nil 时用 time.Now。
	Clock func() time.Time
	// Sleep 可注入（通常不真正阻塞）；nil 时用 time.Sleep。
	Sleep func(time.Duration)
}

// Poll 反复执行 attempt，直到它报告完成、ctx 被取消、或超过 Timeout/次数上限。
func Poll(ctx context.Context, opts Options, attempt func() (bool, error)) error {
	clock := opts.Clock
	if clock == nil {
		clock = time.Now
	}
	sleep := opts.Sleep
	if sleep == nil {
		sleep = time.Sleep
	}
	interval := opts.Interval
	if interval <= 0 {
		interval = time.Second
	}
	var deadline time.Time
	maxAttempts := opts.MaxAttempts
	if maxAttempts <= 0 {
		maxAttempts = DefaultMaxAttempts
		if opts.Timeout > 0 {
			deadline = clock().Add(opts.Timeout)
			if maxAttempts = int(opts.Timeout/interval) + 1; maxAttempts < 1 {
				maxAttempts = 1
			}
		}
	}

	var lastErr error
	for attempts := 1; ; attempts++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		done, err := attempt()
		if done {
			return nil
		}
		if err != nil {
			lastErr = err
		}
		if attempts >= maxAttempts {
			break
		}
		if !deadline.IsZero() && !clock().Before(deadline) {
			break
		}
		sleep(interval)
	}
	return fmt.Errorf("%w (last error: %v)", ErrTimeout, lastErr)
}
