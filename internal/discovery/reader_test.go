package discovery

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/onmk613/kphase/internal/constants"
)

// TestClientReaderDoesNotSendBootstrapToken 固定首跳不携带 bootstrap token：
// TLS 尚未认证时发 Bearer token 会被 MITM 直接偷走，CA pin/JWS 都追不回来。
func TestClientReaderDoesNotSendBootstrapToken(t *testing.T) {
	var gotAuth string
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"kind":"ConfigMap","apiVersion":"v1","metadata":{"name":%q,"namespace":%q},"data":{"kubeconfig":"x"}}`,
			constants.ClusterInfoName, constants.KubePublicNamespace)
	}))
	defer srv.Close()

	reader := newClientReader(5 * time.Second)
	if _, err := reader.ClusterInfo(context.Background(), srv.URL); err != nil {
		t.Fatalf("ClusterInfo: %v", err)
	}
	if gotAuth != "" {
		t.Fatalf("首跳 cluster-info 不应发送 Authorization，实际 %q", gotAuth)
	}
}

// TestNewClientReaderTimeout 确认匿名 reader 的超时仍被保留。
func TestNewClientReaderTimeout(t *testing.T) {
	r := newClientReader(3 * time.Second)
	if r.Timeout != 3*time.Second {
		t.Fatalf("超时未设置: %v", r.Timeout)
	}
}
