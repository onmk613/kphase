package discovery

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/tools/clientcmd"
	clientcmdapi "k8s.io/client-go/tools/clientcmd/api"

	"github.com/onmk613/kphase/internal/bootstrap"
	"github.com/onmk613/kphase/internal/constants"
)

// fakeReader 按 endpoint 返回预置的 ConfigMap。
type fakeReader struct {
	byServer         map[string]*corev1.ConfigMap
	errs             map[string]error
	verifiedByServer map[string]*corev1.ConfigMap
	verifiedErrs     map[string]error
	calls            []string
	verifiedCalls    []verifiedCall
}

type verifiedCall struct {
	server string
	ca     []byte
	token  bootstrap.Token
}

func (f *fakeReader) ClusterInfo(_ context.Context, server string) (*corev1.ConfigMap, error) {
	f.calls = append(f.calls, server)
	if err := f.errs[server]; err != nil {
		return nil, err
	}
	if cm, ok := f.byServer[server]; ok {
		return cm, nil
	}
	return nil, errors.New("connection refused")
}

func (f *fakeReader) ClusterInfoAuthenticated(_ context.Context, server string, ca []byte, token bootstrap.Token) (*corev1.ConfigMap, error) {
	f.verifiedCalls = append(f.verifiedCalls, verifiedCall{server: server, ca: append([]byte(nil), ca...), token: token})
	if err := f.verifiedErrs[server]; err != nil {
		return nil, err
	}
	if cm, ok := f.verifiedByServer[server]; ok {
		return cm, nil
	}
	// 默认用同一份 map 模拟“首跳与认证复读内容一致”，方便与旧测试兼容。
	if cm, ok := f.byServer[server]; ok {
		return cm, nil
	}
	return nil, errors.New("connection refused")
}

// clusterInfo 为某个令牌构造带签名的 cluster-info ConfigMap。
func clusterInfo(t *testing.T, token bootstrap.Token, caPEM []byte, clusterID string) *corev1.ConfigMap {
	t.Helper()
	kubeconfigData := bootstrapKubeconfig(t, caPEM, "https://10.0.0.1:6443")
	sig, err := bootstrap.ComputeDetachedSignature(string(kubeconfigData), token)
	if err != nil {
		t.Fatal(err)
	}
	data := map[string]string{
		"kubeconfig":                 string(kubeconfigData),
		"jws-kubeconfig-" + token.ID: sig,
	}
	if clusterID != "" {
		idSig, err := bootstrap.ComputeDetachedSignature(clusterID, token)
		if err != nil {
			t.Fatal(err)
		}
		data[ClusterIDKey] = clusterID
		data[ClusterIDJWSPrefix+token.ID] = idSig
	}
	return &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Name: constants.ClusterInfoName, Namespace: constants.KubePublicNamespace},
		Data:       data,
	}
}

func bootstrapKubeconfig(t *testing.T, caPEM []byte, server string) []byte {
	t.Helper()
	cfg := clientcmdapi.Config{
		Clusters: map[string]*clientcmdapi.Cluster{
			"kubernetes": {Server: server, CertificateAuthorityData: caPEM},
		},
		AuthInfos: map[string]*clientcmdapi.AuthInfo{
			"kubelet-bootstrap": {Token: "aaaaaaaa.bbbbbbbbbbbbbbbb"},
		},
		Contexts: map[string]*clientcmdapi.Context{
			"kubernetes": {Cluster: "kubernetes", AuthInfo: "kubelet-bootstrap"},
		},
		CurrentContext: "kubernetes",
	}
	data, err := clientcmd.Write(cfg)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func testCA(t *testing.T) []byte {
	t.Helper()
	// 用 internal/bootstrap 的测试同样的办法生成一张自签 CA：这里只需要 DER→PEM。
	return pemCert(t)
}

func TestProbeVerifiesSignatureAndIdentity(t *testing.T) {
	token, err := bootstrap.NewToken()
	if err != nil {
		t.Fatal(err)
	}
	ca := testCA(t)
	reader := &fakeReader{byServer: map[string]*corev1.ConfigMap{
		"https://10.0.0.1:6443": clusterInfo(t, token, ca, "cid-1"),
	}}
	info, err := Probe(context.Background(), Options{
		Endpoints:         []string{"10.0.0.1"},
		Token:             token,
		Reader:            reader,
		ExpectedClusterID: "cid-1",
	})
	if err != nil {
		t.Fatalf("Probe: %v", err)
	}
	if info == nil {
		t.Fatal("应探测到集群")
	}
	if info.ClusterID != "cid-1" {
		t.Fatalf("探测结果不正确: %+v", info)
	}
	if len(info.CA) == 0 {
		t.Fatal("CA 应为空")
	}
	if len(reader.verifiedCalls) != 1 {
		t.Fatalf("验签后应通过 CA 验证的认证通道复读一次，实际 %v", reader.verifiedCalls)
	}
	if got := reader.verifiedCalls[0]; got.server != "https://10.0.0.1:6443" || string(got.ca) != string(ca) || got.token != token {
		t.Fatalf("认证复读的参数不正确: %+v", got)
	}
}

func TestProbeSkipsUntrustedResponses(t *testing.T) {
	token, _ := bootstrap.NewToken()
	other, _ := bootstrap.NewToken()
	ca := testCA(t)

	// 第一台返回的 cluster-info 是用别的令牌签的 → 不可信；第二台合法。
	reader := &fakeReader{byServer: map[string]*corev1.ConfigMap{
		"https://10.0.0.1:6443": clusterInfo(t, other, ca, "cid-1"),
		"https://10.0.0.2:6443": clusterInfo(t, token, ca, "cid-1"),
	}}
	info, err := Probe(context.Background(), Options{
		Endpoints: []string{"10.0.0.1", "10.0.0.2"},
		Token:     token,
		Reader:    reader,
	})
	if err != nil {
		t.Fatalf("Probe: %v", err)
	}
	if info == nil || info.Endpoint != "https://10.0.0.2:6443" {
		t.Fatalf("应回退到可信的 master: %+v", info)
	}
	if len(reader.calls) != 2 {
		t.Fatalf("应尝试两个 endpoint: %v", reader.calls)
	}
}

func TestProbeRejectsUnsignedClusterIdentity(t *testing.T) {
	token, _ := bootstrap.NewToken()
	ca := testCA(t)
	cm := clusterInfo(t, token, ca, "")
	// 有 clusterID 但没有签名：必须拒绝。
	cm.Data[ClusterIDKey] = "cid-1"
	reader := &fakeReader{byServer: map[string]*corev1.ConfigMap{"https://10.0.0.1:6443": cm}}
	if _, err := Probe(context.Background(), Options{
		Endpoints: []string{"10.0.0.1"}, Token: token, Reader: reader,
	}); err == nil {
		t.Fatal("未签名的集群身份必须被拒绝")
	}
}

func TestProbeRejectsMissingClusterIdentity(t *testing.T) {
	token, _ := bootstrap.NewToken()
	ca := testCA(t)
	cm := clusterInfo(t, token, ca, "")
	reader := &fakeReader{byServer: map[string]*corev1.ConfigMap{"https://10.0.0.1:6443": cm}}
	if _, err := Probe(context.Background(), Options{
		Endpoints: []string{"10.0.0.1"}, Token: token, Reader: reader,
	}); err == nil || !strings.Contains(err.Error(), "clusterID") {
		t.Fatalf("缺少集群身份必须被拒绝，实际 %v", err)
	}
}

func TestProbeRejectsWrongClusterID(t *testing.T) {
	token, _ := bootstrap.NewToken()
	ca := testCA(t)
	reader := &fakeReader{byServer: map[string]*corev1.ConfigMap{
		"https://10.0.0.1:6443": clusterInfo(t, token, ca, "cid-1"),
	}}
	if _, err := Probe(context.Background(), Options{
		Endpoints: []string{"10.0.0.1"}, Token: token, Reader: reader,
		ExpectedClusterID: "other",
	}); err == nil {
		t.Fatal("clusterID 不一致必须拒绝")
	}
}

func TestProbeHonoursCACertPins(t *testing.T) {
	token, _ := bootstrap.NewToken()
	ca := testCA(t)
	reader := &fakeReader{byServer: map[string]*corev1.ConfigMap{
		"https://10.0.0.1:6443": clusterInfo(t, token, ca, "cid-1"),
	}}
	if _, err := Probe(context.Background(), Options{
		Endpoints: []string{"10.0.0.1"}, Token: token, Reader: reader,
		CACertHashes: []string{"sha256:0000000000000000000000000000000000000000000000000000000000000000"},
	}); err == nil {
		t.Fatal("CA pin 不匹配必须拒绝")
	}
	// 正确的 pin 可以通过。
	hashes, err := bootstrap.CACertHashes(ca)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Probe(context.Background(), Options{
		Endpoints: []string{"10.0.0.1"}, Token: token, Reader: reader, CACertHashes: hashes,
	}); err != nil {
		t.Fatalf("正确的 pin 应通过: %v", err)
	}
}

// TestProbeTamperedFirstHopDigestDoesNotBypassConfigGate 固定配置漂移闸门
// 的数据来源：首跳的摘要不在任何 JWS 覆盖范围内，中间人保留合法 JWS 后可以
// 随意改写；只有 CA 已验证的认证复读返回的摘要才能进入 Info。
func TestProbeTamperedFirstHopDigestDoesNotBypassConfigGate(t *testing.T) {
	token, _ := bootstrap.NewToken()
	ca := testCA(t)
	first := clusterInfo(t, token, ca, "cid-1")
	first.Data[SharedConfigDigestKey] = "tampered-shared"
	first.Data[MasterConfigDigestKey] = "tampered-master"
	verified := clusterInfo(t, token, ca, "cid-1")
	verified.Data[SharedConfigDigestKey] = "trusted-shared"
	verified.Data[MasterConfigDigestKey] = "trusted-master"

	reader := &fakeReader{
		byServer:         map[string]*corev1.ConfigMap{"https://10.0.0.1:6443": first},
		verifiedByServer: map[string]*corev1.ConfigMap{"https://10.0.0.1:6443": verified},
	}
	info, err := Probe(context.Background(), Options{
		Endpoints: []string{"10.0.0.1"}, Token: token, Reader: reader,
	})
	if err != nil {
		t.Fatalf("Probe: %v", err)
	}
	if info.SharedConfigDigest != "trusted-shared" || info.MasterConfigDigest != "trusted-master" {
		t.Fatalf("Info 采用了未经认证的首跳摘要: shared=%q master=%q", info.SharedConfigDigest, info.MasterConfigDigest)
	}
	if len(reader.verifiedCalls) != 1 || reader.verifiedCalls[0].token != token {
		t.Fatalf("应使用同一 token 在 CA 验证的通道上复读: %+v", reader.verifiedCalls)
	}
}

// TestProbeDigestUpdateKeepsExistingTokenUsable 确认摘要变化不依赖重新签发
// token：JWS 只覆盖 kubeconfig 与 clusterID，认证复读会取到新的摘要，而同一
// 个 token 仍然有效，不需要新增签名生命周期。
func TestProbeDigestUpdateKeepsExistingTokenUsable(t *testing.T) {
	token, _ := bootstrap.NewToken()
	ca := testCA(t)
	first := clusterInfo(t, token, ca, "cid-1")
	first.Data[SharedConfigDigestKey] = "old-shared"
	first.Data[MasterConfigDigestKey] = "old-master"
	verified := clusterInfo(t, token, ca, "cid-1")
	verified.Data[SharedConfigDigestKey] = "new-shared"
	verified.Data[MasterConfigDigestKey] = "new-master"

	reader := &fakeReader{
		byServer:         map[string]*corev1.ConfigMap{"https://10.0.0.1:6443": first},
		verifiedByServer: map[string]*corev1.ConfigMap{"https://10.0.0.1:6443": verified},
	}
	info, err := Probe(context.Background(), Options{
		Endpoints: []string{"10.0.0.1"}, Token: token, Reader: reader,
	})
	if err != nil {
		t.Fatalf("Probe: %v", err)
	}
	if info.SharedConfigDigest != "new-shared" || info.MasterConfigDigest != "new-master" {
		t.Fatalf("摘要变化后应返回新摘要: shared=%q master=%q", info.SharedConfigDigest, info.MasterConfigDigest)
	}
}

// TestProbeFailsWhenAuthenticatedReadFails 确认认证通道失败时绝不会回退到
// 未认证首跳的摘要。
func TestProbeFailsWhenAuthenticatedReadFails(t *testing.T) {
	token, _ := bootstrap.NewToken()
	ca := testCA(t)
	reader := &fakeReader{
		byServer:     map[string]*corev1.ConfigMap{"https://10.0.0.1:6443": clusterInfo(t, token, ca, "cid-1")},
		verifiedErrs: map[string]error{"https://10.0.0.1:6443": errors.New("authenticated read denied")},
	}
	info, err := Probe(context.Background(), Options{
		Endpoints: []string{"10.0.0.1"}, Token: token, Reader: reader,
	})
	if err == nil || info != nil {
		t.Fatalf("认证复读失败时必须拒绝整个端点: info=%+v err=%v", info, err)
	}
	if errors.Is(err, ErrUnreachable) {
		t.Fatalf("认证失败是确定性错误，不能当成集群未就绪: %v", err)
	}
}

// TestProbeRejectsIdentityChangedOnAuthenticatedRead 确认已认证通道不能把首跳
// 已由 JWS 确认的集群身份换成另一个。
func TestProbeRejectsIdentityChangedOnAuthenticatedRead(t *testing.T) {
	token, _ := bootstrap.NewToken()
	ca := testCA(t)
	reader := &fakeReader{
		byServer:         map[string]*corev1.ConfigMap{"https://10.0.0.1:6443": clusterInfo(t, token, ca, "cid-1")},
		verifiedByServer: map[string]*corev1.ConfigMap{"https://10.0.0.1:6443": clusterInfo(t, token, ca, "cid-2")},
	}
	if _, err := Probe(context.Background(), Options{
		Endpoints: []string{"10.0.0.1"}, Token: token, Reader: reader,
	}); err == nil {
		t.Fatal("认证复读返回不同 clusterID 时必须拒绝")
	}
}

// TestProbeRejectsReaderWithoutAuthenticatedRead 确认自定义 reader 不能只提供
// 未认证首跳而绕过摘要来源要求。
func TestProbeRejectsReaderWithoutAuthenticatedRead(t *testing.T) {
	token, _ := bootstrap.NewToken()
	reader := &anonymousOnlyReader{cm: clusterInfo(t, token, testCA(t), "cid-1")}
	if _, err := Probe(context.Background(), Options{
		Endpoints: []string{"10.0.0.1"}, Token: token, Reader: reader,
	}); err == nil || !strings.Contains(err.Error(), "authenticated") {
		t.Fatalf("不支持认证复读的 reader 必须被拒绝: %v", err)
	}
	if len(reader.calls) != 0 {
		t.Fatalf("拒绝发生在首跳之前，不应发起未认证读取: %v", reader.calls)
	}
}

type anonymousOnlyReader struct {
	cm    *corev1.ConfigMap
	calls []string
}

func (r *anonymousOnlyReader) ClusterInfo(_ context.Context, server string) (*corev1.ConfigMap, error) {
	r.calls = append(r.calls, server)
	return r.cm, nil
}

func TestProbeWithoutTokenFails(t *testing.T) {
	if _, err := Probe(context.Background(), Options{Endpoints: []string{"10.0.0.1"}}); err == nil {
		t.Fatal("没有引导令牌无法校验签名，必须报错")
	}
}

func TestProbeReturnsErrorWhenNoEndpointAnswers(t *testing.T) {
	token, _ := bootstrap.NewToken()
	reader := &fakeReader{}
	_, err := Probe(context.Background(), Options{
		Endpoints: []string{"10.0.0.1", "10.0.0.2"}, Token: token, Reader: reader,
	})
	if err == nil {
		t.Fatal("全部 endpoint 失败时应返回错误（区别于“没有集群”）")
	}
}

func TestEndpointURL(t *testing.T) {
	cases := map[string]string{
		"10.0.0.1":              "https://10.0.0.1:6443",
		"10.0.0.1:7443":         "https://10.0.0.1:7443",
		"https://k8s.local":     "https://k8s.local",
		"https://k8s.local:443": "https://k8s.local:443",
	}
	for in, want := range cases {
		got, err := endpointURL(in, 6443)
		if err != nil || got != want {
			t.Errorf("endpointURL(%q) = %q, %v, want %q", in, got, err, want)
		}
	}
	// http:// 不再原样透传：引导令牌会明文传输。
	for _, in := range []string{"http://k8s.local", "http://10.0.0.1:6443/"} {
		if got, err := endpointURL(in, 6443); err == nil {
			t.Errorf("endpointURL(%q) = %q, want error", in, got)
		}
	}
}

var _ = time.Second

func TestUnreachableEndpointsAreRetryableButVerificationErrorsAreNot(t *testing.T) {
	token, _ := bootstrap.NewToken()
	unreachable := &fakeReader{errs: map[string]error{
		"https://10.0.0.1:6443": errors.New("dial tcp 10.0.0.1:6443: connect: connection refused"),
	}}
	_, err := Probe(context.Background(), Options{
		Endpoints: []string{"10.0.0.1"}, Token: token, Reader: unreachable,
	})
	if !errors.Is(err, ErrUnreachable) {
		t.Fatalf("Probe error = %v, want ErrUnreachable", err)
	}
	// 签名/身份失败不能被当成“集群还没起来”而无限重试。
	ca := testCA(t)
	other, _ := bootstrap.NewToken()
	verifyFailure := &fakeReader{byServer: map[string]*corev1.ConfigMap{
		"https://10.0.0.1:6443": clusterInfo(t, other, ca, "cid-1"),
	}}
	_, err = Probe(context.Background(), Options{
		Endpoints: []string{"10.0.0.1"}, Token: token, Reader: verifyFailure,
	})
	if err == nil || errors.Is(err, ErrUnreachable) {
		t.Fatalf("verification error = %v，不能返回 ErrUnreachable", err)
	}
}

// TestProbeRejectsPlaintextHTTP 固定：引导令牌会以 Bearer 头明文发送，http://
// 端点必须被拒绝，且作为配置错误（硬错误）返回，而不是可重试的 ErrUnreachable。
func TestProbeRejectsPlaintextHTTP(t *testing.T) {
	token, err := bootstrap.NewToken()
	if err != nil {
		t.Fatal(err)
	}
	reader := &fakeReader{}
	_, err = Probe(context.Background(), Options{
		Endpoints: []string{"http://10.0.0.1:6443", "http://10.0.0.2"},
		Token:     token, Reader: reader,
	})
	if err == nil {
		t.Fatal("http:// 端点必须被拒绝")
	}
	if errors.Is(err, ErrUnreachable) {
		t.Fatalf("明文端点是配置错误，不能当作不可达重试: %v", err)
	}
	if !strings.Contains(err.Error(), "http://") || !strings.Contains(err.Error(), "cleartext") {
		t.Fatalf("错误应说明拒绝了明文端点: %v", err)
	}
	if len(reader.calls) != 0 {
		t.Fatalf("拒绝的端点不应发起任何请求，实际请求 %v", reader.calls)
	}
	// 大小写不敏感的 scheme 也不能绕过。
	if _, err := endpointURL("HTTP://10.0.0.1", 6443); err == nil {
		t.Fatal("HTTP:// 大写 scheme 同样必须被拒绝")
	}
	// https 与裸地址保持原行为。
	if got, err := endpointURL("https://10.0.0.1:6443/", 6443); err != nil || got != "https://10.0.0.1:6443" {
		t.Fatalf("endpointURL(https) = %q %v", got, err)
	}
	if got, err := endpointURL("10.0.0.1", 6443); err != nil || got != "https://10.0.0.1:6443" {
		t.Fatalf("endpointURL(bare) = %q %v", got, err)
	}
}
