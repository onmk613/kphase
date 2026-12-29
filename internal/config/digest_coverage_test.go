package config

import (
	"reflect"
	"strings"
	"testing"
)

// TestDigestFieldClassificationIsExhaustive 提醒新增字段必须明确归入
// shared / master / local 三类。摘要视图目前是手写白名单：如果只在 Cluster
// 或 ClusterSpec/WorkerSpec 加字段却忘了分类，字段变化会静默绕过
// sharedConfigDigest/masterConfigDigest。
func TestDigestFieldClassificationIsExhaustive(t *testing.T) {
	cases := []struct {
		name    string
		typ     reflect.Type
		allowed map[string]bool
	}{
		{
			name: "Cluster",
			typ:  reflect.TypeOf(Cluster{}),
			allowed: map[string]bool{
				"kubernetesVersion": true, "cluster": true, "node": true,
				"controlPlane": true, "worker": true, "addons": true,
			},
		},
		{
			name: "ClusterSpec",
			typ:  reflect.TypeOf(ClusterSpec{}),
			allowed: map[string]bool{
				"hosts": true, "network": true,
			},
		},
		{
			name: "WorkerSpec",
			typ:  reflect.TypeOf(WorkerSpec{}),
			allowed: map[string]bool{
				"runtime": true, "kubelet": true,
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			for i := 0; i < tc.typ.NumField(); i++ {
				f := tc.typ.Field(i)
				name := strings.Split(f.Tag.Get("json"), ",")[0]
				if name == "-" || name == "" {
					continue
				}
				if !tc.allowed[name] {
					t.Errorf("字段 %s.%s 未分类：请明确它属于 shared、master-only 还是 local，并更新摘要测试/视图", tc.name, f.Name)
				}
			}
		})
	}
}
