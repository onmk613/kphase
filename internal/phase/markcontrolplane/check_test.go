package markcontrolplane

import (
	"context"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/onmk613/kphase/internal/constants"
)

// TestCheckReportsMissingLabel 断言 Check 在标签缺失时报"未完成"。
func TestCheckReportsMissingLabel(t *testing.T) {
	p, pc, client := testPhase(t)
	if done, err := p.Check(context.Background(), pc); err != nil || done {
		t.Fatalf("缺标签时 Check 应为 false，实际 done=%v err=%v", done, err)
	}
	node, err := client.CoreV1().Nodes().Get(context.Background(), "m1", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if node.Labels == nil {
		node.Labels = map[string]string{}
	}
	node.Labels[constants.LabelControlPlane] = ""
	if _, err := client.CoreV1().Nodes().Update(context.Background(), node, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	if done, err := p.Check(context.Background(), pc); err != nil || !done {
		t.Fatalf("标签就位后 Check 应为 true，实际 done=%v err=%v", done, err)
	}
}
