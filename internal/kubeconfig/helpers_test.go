package kubeconfig

import (
	"os"
	"testing"

	clientcmdapi "k8s.io/client-go/tools/clientcmd/api"
)

// normalizeConfig 把 clientcmd 解码产生的空 map 归一化成 nil，便于比较。
func normalizeConfig(cfg clientcmdapi.Config) clientcmdapi.Config {
	for _, c := range cfg.Clusters {
		if c != nil && len(c.Extensions) == 0 {
			c.Extensions = nil
		}
	}
	for _, u := range cfg.AuthInfos {
		if u != nil && len(u.Extensions) == 0 {
			u.Extensions = nil
		}
	}
	for _, c := range cfg.Contexts {
		if c != nil && len(c.Extensions) == 0 {
			c.Extensions = nil
		}
	}
	if len(cfg.Preferences.Extensions) == 0 {
		cfg.Preferences.Extensions = nil
	}
	return cfg
}

const GroupClusterAdminsForTest = "kphase:cluster-admins"

func assertFileMode(t *testing.T, path string, want os.FileMode) {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat %s 失败: %v", path, err)
	}
	if got := info.Mode().Perm(); got != want {
		t.Fatalf("%s 权限 = %o, 期望 %o", path, got, want)
	}
}

func assertDirMode(t *testing.T, path string, want os.FileMode) {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat %s 失败: %v", path, err)
	}
	if !info.IsDir() {
		t.Fatalf("%s 不是目录", path)
	}
	if got := info.Mode().Perm(); got != want {
		t.Fatalf("%s 权限 = %o, 期望 %o", path, got, want)
	}
}
