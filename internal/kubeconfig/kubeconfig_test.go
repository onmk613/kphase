package kubeconfig

import (
	"os"
	"path/filepath"
	"testing"

	"k8s.io/client-go/tools/clientcmd"
	clientcmdapi "k8s.io/client-go/tools/clientcmd/api"
)

func TestConfigUserNameAndContextName(t *testing.T) {
	tests := []struct {
		name        string
		user        string
		wantUser    string
		wantContext string
	}{
		{name: "显式用户", user: "kubernetes-admin", wantUser: "kubernetes-admin", wantContext: "kubernetes-admin@kubernetes"},
		{name: "默认用户", user: "", wantUser: DefaultUserName, wantContext: DefaultUserName + "@" + ClusterName},
		{name: "纯空格视为未指定", user: "   ", wantUser: DefaultUserName, wantContext: DefaultUserName + "@" + ClusterName},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := Config{User: tt.user}
			if got := cfg.UserName(); got != tt.wantUser {
				t.Fatalf("UserName() = %q, 期望 %q", got, tt.wantUser)
			}
			if got := cfg.ContextName(); got != tt.wantContext {
				t.Fatalf("ContextName() = %q, 期望 %q", got, tt.wantContext)
			}
		})
	}
}

func TestBuild(t *testing.T) {
	tests := []struct {
		name  string
		cfg   Config
		check func(t *testing.T, got clientcmdapi.Config)
	}{
		{
			name: "证书身份",
			cfg: Config{
				User:           "kubernetes-admin",
				Server:         "https://127.0.0.1:6443",
				CACertPath:     "/etc/kubernetes/pki/ca.crt",
				ClientCertPath: "/etc/kubernetes/pki/admin.crt",
				ClientKeyPath:  "/etc/kubernetes/pki/admin.key",
			},
			check: func(t *testing.T, got clientcmdapi.Config) {
				if got.CurrentContext != "kubernetes-admin@kubernetes" {
					t.Fatalf("current-context = %q", got.CurrentContext)
				}
				cluster := got.Clusters[ClusterName]
				if cluster == nil || cluster.Server != "https://127.0.0.1:6443" || cluster.CertificateAuthority != "/etc/kubernetes/pki/ca.crt" {
					t.Fatalf("cluster = %+v", cluster)
				}
				user := got.AuthInfos["kubernetes-admin"]
				if user == nil || user.ClientCertificate != "/etc/kubernetes/pki/admin.crt" || user.ClientKey != "/etc/kubernetes/pki/admin.key" {
					t.Fatalf("user = %+v", user)
				}
				ctx := got.Contexts[got.CurrentContext]
				if ctx == nil || ctx.Cluster != ClusterName || ctx.AuthInfo != "kubernetes-admin" {
					t.Fatalf("context = %+v", ctx)
				}
			},
		},
		{
			name: "token 身份且未指定用户",
			cfg:  Config{Server: "https://127.0.0.1:6443", Token: "abcdef.0123456789abcdef"},
			check: func(t *testing.T, got clientcmdapi.Config) {
				if got.CurrentContext != DefaultUserName+"@"+ClusterName {
					t.Fatalf("current-context = %q", got.CurrentContext)
				}
				user := got.AuthInfos[DefaultUserName]
				if user == nil || user.Token != "abcdef.0123456789abcdef" {
					t.Fatalf("user = %+v", user)
				}
				if user.ClientCertificate != "" || user.ClientKey != "" {
					t.Fatal("token 身份不应带客户端证书")
				}
			},
		},
		{
			name: "最小配置",
			cfg:  Config{Server: "https://10.0.0.1:6443"},
			check: func(t *testing.T, got clientcmdapi.Config) {
				if len(got.Clusters) != 1 || len(got.AuthInfos) != 1 || len(got.Contexts) != 1 {
					t.Fatalf("条目数 = %d/%d/%d", len(got.Clusters), len(got.AuthInfos), len(got.Contexts))
				}
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := Build(tt.cfg)
			tt.check(t, got)
		})
	}
}

// TestDeterministicOutput 保证同一份配置反复渲染得到完全相同的字节，
// 否则 desired 校验和会每次都变化。
func TestDeterministicOutput(t *testing.T) {
	cfg := Build(Config{
		User:           "kubernetes-admin",
		Server:         "https://127.0.0.1:6443",
		CACertPath:     "/etc/kubernetes/pki/ca.crt",
		ClientCertPath: "/etc/kubernetes/pki/admin.crt",
		ClientKeyPath:  "/etc/kubernetes/pki/admin.key",
	})
	multi := clientcmdapi.Config{
		Preferences: clientcmdapi.Preferences{},
		Clusters: map[string]*clientcmdapi.Cluster{
			"z": {Server: "https://z:6443"},
			"a": {Server: "https://a:6443"},
			"m": {Server: "https://m:6443"},
		},
		AuthInfos: map[string]*clientcmdapi.AuthInfo{
			"z": {Token: "z"},
			"a": {Token: "a"},
			"m": {Token: "m"},
		},
		Contexts: map[string]*clientcmdapi.Context{
			"z": {Cluster: "z", AuthInfo: "z"},
			"a": {Cluster: "a", AuthInfo: "a"},
			"m": {Cluster: "m", AuthInfo: "m"},
		},
		CurrentContext: "a",
	}
	dir := t.TempDir()
	for name, config := range map[string]clientcmdapi.Config{"single": cfg, "multi": multi} {
		t.Run(name, func(t *testing.T) {
			first, err := clientcmd.Write(config)
			if err != nil {
				t.Fatal(err)
			}
			second, err := clientcmd.Write(config)
			if err != nil {
				t.Fatal(err)
			}
			if string(first) != string(second) {
				t.Fatalf("两次序列化结果不同:\n%s\n---\n%s", first, second)
			}
			pathA := filepath.Join(dir, name+"-a.conf")
			pathB := filepath.Join(dir, name+"-b.conf")
			if err := WriteToFile(pathA, config); err != nil {
				t.Fatal(err)
			}
			if err := WriteToFile(pathB, config); err != nil {
				t.Fatal(err)
			}
			dataA, err := os.ReadFile(pathA)
			if err != nil {
				t.Fatal(err)
			}
			dataB, err := os.ReadFile(pathB)
			if err != nil {
				t.Fatal(err)
			}
			if string(dataA) != string(dataB) {
				t.Fatalf("两次写盘结果不同:\n%s\n---\n%s", dataA, dataB)
			}
		})
	}
}
