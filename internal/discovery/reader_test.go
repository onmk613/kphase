package discovery

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/fake"
	"k8s.io/client-go/rest"

	"github.com/onmk613/kphase/internal/bootstrap"
	"github.com/onmk613/kphase/internal/constants"
	"github.com/onmk613/kphase/internal/pki"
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

// TestClientReaderAuthenticatedConfigUsesCAAndToken 固定认证复读的 rest.Config：
// 必须带 CA data 做 TLS 验证，token 只作为 Bearer 凭据，且绝不能 Insecure。
func TestClientReaderAuthenticatedConfigUsesCAAndToken(t *testing.T) {
	cm := &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Name: constants.ClusterInfoName, Namespace: constants.KubePublicNamespace},
		Data:       map[string]string{"kubeconfig": "x"},
	}
	var got *rest.Config
	reader := newClientReader(5 * time.Second)
	reader.NewClient = func(cfg *rest.Config) (kubernetes.Interface, error) {
		got = cfg
		return fake.NewSimpleClientset(cm), nil
	}
	ca := []byte("verified-ca")
	token := bootstrap.Token{ID: "abcdef", Secret: "0123456789abcdef"}
	if _, err := reader.ClusterInfoAuthenticated(context.Background(), "https://10.0.0.1:6443", ca, token); err != nil {
		t.Fatalf("ClusterInfoAuthenticated: %v", err)
	}
	if got == nil {
		t.Fatal("没有构造认证客户端")
	}
	if got.Insecure {
		t.Fatal("认证复读绝不能跳过 TLS 验证")
	}
	if !bytes.Equal(got.CAData, ca) {
		t.Fatalf("认证复读没有使用经 JWS 验明的 CA: %q", got.CAData)
	}
	if got.BearerToken != token.String() {
		t.Fatalf("认证复读没有携带 bootstrap token: %q", got.BearerToken)
	}
	if got.Host != "https://10.0.0.1:6443" {
		t.Fatalf("认证复读的 server 不对: %q", got.Host)
	}
}

// TestClientReaderAuthenticatedRequiresCA 确认没有 CA 时根本不构造会发送
// token 的客户端。
func TestClientReaderAuthenticatedRequiresCA(t *testing.T) {
	called := false
	reader := newClientReader(5 * time.Second)
	reader.NewClient = func(*rest.Config) (kubernetes.Interface, error) {
		called = true
		return fake.NewSimpleClientset(), nil
	}
	if _, err := reader.ClusterInfoAuthenticated(context.Background(), "https://10.0.0.1:6443", nil,
		bootstrap.Token{ID: "abcdef", Secret: "0123456789abcdef"}); err == nil {
		t.Fatal("缺少 CA 时必须拒绝")
	}
	if called {
		t.Fatal("缺少 CA 时不应构造任何客户端")
	}
}

// TestClientReaderAuthenticatedVerifiesCAAndOnlyThenSendsToken 用真实 TLS 服务
// 固定顺序：CA 不匹配时握手失败、请求不会到达服务端，也就不会泄出 token。
func TestClientReaderAuthenticatedVerifiesCAAndOnlyThenSendsToken(t *testing.T) {
	ca, err := pki.NewCA("kubernetes-ca", "", 24*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	issued, err := ca.Issue(pki.CertConfig{
		CommonName:  "kube-apiserver",
		IPAddresses: []net.IP{net.ParseIP("127.0.0.1")},
		Usages:      pki.UsageServer,
		Validity:    time.Hour,
	})
	if err != nil {
		t.Fatal(err)
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(issued.Key)
	if err != nil {
		t.Fatal(err)
	}
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER})
	tlsCert, err := tls.X509KeyPair(pki.EncodeCertPEM(issued.Cert), keyPEM)
	if err != nil {
		t.Fatal(err)
	}

	var requests int
	var gotAuth string
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		gotAuth = r.Header.Get("Authorization")
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"kind":"ConfigMap","apiVersion":"v1","metadata":{"name":%q,"namespace":%q},"data":{"kubeconfig":"x"}}`,
			constants.ClusterInfoName, constants.KubePublicNamespace)
	}))
	srv.TLS = &tls.Config{Certificates: []tls.Certificate{tlsCert}}
	srv.StartTLS()
	defer srv.Close()

	reader := newClientReader(5 * time.Second)
	token := bootstrap.Token{ID: "abcdef", Secret: "0123456789abcdef"}

	// 用不相关的 CA：TLS 必须验证失败，且服务端不能收到带 token 的请求。
	if _, err := reader.ClusterInfoAuthenticated(context.Background(), srv.URL, pemCert(t), token); err == nil {
		t.Fatal("CA 不匹配时认证复读必须失败")
	}
	if requests != 0 {
		t.Fatalf("TLS 验证失败时不应发出 HTTP 请求（更不应发送 token），实际 %d 次", requests)
	}

	if _, err := reader.ClusterInfoAuthenticated(context.Background(), srv.URL, pki.EncodeCertPEM(ca.Cert), token); err != nil {
		t.Fatalf("CA 匹配时认证复读应成功: %v", err)
	}
	if requests != 1 || gotAuth != "Bearer "+token.String() {
		t.Fatalf("认证复读应在 CA 验证通过后携带 Bearer token: requests=%d auth=%q", requests, gotAuth)
	}
}
