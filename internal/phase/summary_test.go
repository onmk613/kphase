package phase

import (
	"errors"
	"testing"
)

func TestSummaryAppliedAndUnchangedCounts(t *testing.T) {
	s := Summary{Results: []Result{
		{Name: "applied", Applies: true},
		{Name: "current", Applies: true, Done: true},
		{Name: "skipped", Applies: false, Done: true},
		{Name: "failed", Applies: true, Err: errors.New("boom")},
	}}
	if got := s.Applied(); len(got) != 1 || got[0] != "applied" {
		t.Fatalf("Applied() = %v，期望只包含真正执行的 phase", got)
	}
	if got := s.Unchanged(); got != 1 {
		t.Fatalf("Unchanged() = %d，期望只统计已收敛且适用的 phase", got)
	}
}
