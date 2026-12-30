package token

import (
	"context"
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	tokenapi "k8s.io/cluster-bootstrap/token/api"

	"github.com/onmk613/kphase/internal/constants"
)

// TestCreateDefaultsToWorkerAndPrintsSingleCommand 覆盖命令层的默认行为：
// 不带 --role 时只签 worker，stdout 只有一条命令，不能出现 master/certificate-key。
func TestCreateDefaultsToWorkerAndPrintsSingleCommand(t *testing.T) {
	opts, client := createFixture(t)
	configPath := opts.Paths().ClusterConfig()
	got := runCreate(t, opts, client)
	if strings.Count(got, "join command") != 1 {
		t.Fatalf("stdout 应只有一条 join 命令:\n%s", got)
	}
	if !strings.Contains(got, "Worker join command") {
		t.Fatalf("默认必须签发 worker:\n%s", got)
	}
	for _, want := range []string{"--token ", "--discovery-token-ca-cert-hash", "sha256:", "-f " + configPath} {
		if !strings.Contains(got, want) {
			t.Fatalf("join 命令缺少 %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "--control-plane") || strings.Contains(got, "--certificate-key") {
		t.Fatalf("默认 worker 不能输出 master 参数:\n%s", got)
	}

	secrets, err := client.CoreV1().Secrets(constants.KubeSystemNamespace).List(context.Background(), metav1.ListOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if len(secrets.Items) != 1 {
		t.Fatalf("应只注册 1 个 bootstrap token，实际 %d", len(secrets.Items))
	}
	if got := string(secrets.Items[0].Data[tokenapi.BootstrapTokenExtraGroupsKey]); got != constants.GroupBootstrappersWorker {
		t.Fatalf("令牌分组 = %q", got)
	}
}
