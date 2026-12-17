package waitx

import (
	"context"
	"errors"
	"testing"
	"time"
)

// TestPollBoundedWithoutTimeout：Timeout<=0 时也必须靠次数上限停下，
// 不能依赖 ctx（文档以前声称有次数上限，实现却没有）。
func TestPollBoundedWithoutTimeout(t *testing.T) {
	calls := 0
	err := Poll(context.Background(), Options{
		Interval:    time.Millisecond,
		MaxAttempts: 7,
		Sleep:       func(time.Duration) {},
	}, func() (bool, error) {
		calls++
		return false, nil
	})
	if !errors.Is(err, ErrTimeout) {
		t.Fatalf("err = %v，期望 ErrTimeout", err)
	}
	if calls != 7 {
		t.Fatalf("attempt 次数 = %d，期望恰好 7", calls)
	}
}

// TestPollMaxAttemptsApplies：显式 MaxAttempts 生效，不会无限循环。
func TestPollMaxAttemptsApplies(t *testing.T) {
	calls := 0
	if err := Poll(context.Background(), Options{MaxAttempts: 3, Sleep: func(time.Duration) {}}, func() (bool, error) {
		calls++
		return false, nil
	}); !errors.Is(err, ErrTimeout) {
		t.Fatalf("err = %v，期望 ErrTimeout", err)
	}
	if calls != 3 {
		t.Fatalf("attempt 次数 = %d，期望 3", calls)
	}
}

// TestPollExplicitMaxAttemptsOverridesTimeout：显式次数上限优先于按超时推算。
func TestPollExplicitMaxAttemptsOverridesTimeout(t *testing.T) {
	calls := 0
	_ = Poll(context.Background(), Options{
		Timeout:     time.Hour,
		Interval:    time.Millisecond,
		MaxAttempts: 2,
		Sleep:       func(time.Duration) {},
	}, func() (bool, error) {
		calls++
		return false, nil
	})
	if calls != 2 {
		t.Fatalf("attempt 次数 = %d，期望 2", calls)
	}
}
