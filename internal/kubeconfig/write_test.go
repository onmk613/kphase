package kubeconfig

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestWriteLoadRoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "admin.conf")
	original := Build(Config{
		User:           "kubernetes-admin",
		Server:         "https://127.0.0.1:6443",
		CACertPath:     "/etc/kubernetes/pki/ca.crt",
		ClientCertPath: "/etc/kubernetes/pki/admin.crt",
		ClientKeyPath:  "/etc/kubernetes/pki/admin.key",
	})
	if err := WriteToFile(path, original); err != nil {
		t.Fatalf("WriteToFile() 失败: %v", err)
	}
	loaded, err := Load(path)
	if err != nil {
		t.Fatalf("Load() 失败: %v", err)
	}
	if loaded.CurrentContext != original.CurrentContext {
		t.Fatalf("current-context = %q, 期望 %q", loaded.CurrentContext, original.CurrentContext)
	}
	// clientcmd 解码后会把空的 Extensions 变成空 map，比较前先归一化。
	if !reflect.DeepEqual(normalizeConfig(loaded).Clusters, normalizeConfig(original).Clusters) {
		t.Fatalf("clusters = %+v", loaded.Clusters)
	}
	if !reflect.DeepEqual(normalizeConfig(loaded).AuthInfos, normalizeConfig(original).AuthInfos) {
		t.Fatalf("users = %+v", loaded.AuthInfos)
	}
	if !reflect.DeepEqual(normalizeConfig(loaded).Contexts, normalizeConfig(original).Contexts) {
		t.Fatalf("contexts = %+v", loaded.Contexts)
	}

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"apiVersion: v1", "kind: Config", "server: https://127.0.0.1:6443", "name: kubernetes-admin"} {
		if !strings.Contains(string(data), want) {
			t.Fatalf("文件内容缺少 %q:\n%s", want, data)
		}
	}
}

func TestWriteToFileModeAndDirs(t *testing.T) {
	path := filepath.Join(t.TempDir(), "pki", "kubeconfig", "kubelet.conf")
	if err := WriteToFile(path, Build(Config{User: "system:node:n1", Server: "https://127.0.0.1:6443"})); err != nil {
		t.Fatal(err)
	}
	assertFileMode(t, path, 0o600)
	assertDirMode(t, filepath.Dir(path), 0o755)

	// 覆盖一个权限过宽的文件后仍然必须是 0600（rename 语义）。
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := WriteToFile(path, Build(Config{User: "system:node:n1", Server: "https://127.0.0.1:6443"})); err != nil {
		t.Fatal(err)
	}
	assertFileMode(t, path, 0o600)

	entries, err := os.ReadDir(filepath.Dir(path))
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.Contains(e.Name(), ".tmp-") {
			t.Fatalf("残留临时文件 %s", e.Name())
		}
	}
}

func TestLoadErrors(t *testing.T) {
	dir := t.TempDir()
	empty := filepath.Join(dir, "empty.conf")
	if err := os.WriteFile(empty, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	garbage := filepath.Join(dir, "garbage.conf")
	if err := os.WriteFile(garbage, []byte("这不是 kubeconfig: ["), 0o600); err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name    string
		path    string
		wantErr string
	}{
		{name: "文件不存在", path: filepath.Join(dir, "missing.conf"), wantErr: "read"},
		{name: "空文件", path: empty, wantErr: "parse"},
		{name: "非法内容", path: garbage, wantErr: "parse"},
		{name: "目录", path: dir, wantErr: "read"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if _, err := Load(tt.path); err == nil {
				t.Fatal("期望错误")
			} else if !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("错误信息 %q 应包含 %q", err, tt.wantErr)
			}
		})
	}
}
