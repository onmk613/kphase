package etcdhealth

import (
	"context"
	"strings"
	"testing"
)

func TestRunFailsFastWhenCredentialsMissing(t *testing.T) {
	p := &Phase{}
	err := p.Run(context.Background(), testContext(t, true))
	if err == nil || !strings.Contains(err.Error(), "无法建立客户端") {
		t.Fatalf("缺少外部 etcd 凭据时必须直接失败，got %v", err)
	}
}
