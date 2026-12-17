package clusterinit

import (
	"context"
	"strings"
	"testing"
)

func TestMissingClientIsReported(t *testing.T) {
	_, pc := testContext(t, "m1")
	p := &Phase{}
	if err := p.Run(context.Background(), pc); err == nil {
		t.Fatal("缺少客户端必须报错")
	} else if !strings.Contains(err.Error(), "admin kubeconfig") {
		t.Fatalf("错误信息应提示需要 admin kubeconfig: %v", err)
	}
	if _, err := p.Check(context.Background(), pc); err == nil {
		t.Fatal("Check 缺少客户端也必须报错")
	}
}
