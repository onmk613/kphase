package clusterops

import (
	"context"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"
	"k8s.io/client-go/tools/clientcmd"
	tokenapi "k8s.io/cluster-bootstrap/token/api"

	clusterconfig "github.com/onmk613/kphase/internal/config"
	"github.com/onmk613/kphase/internal/constants"
	"github.com/onmk613/kphase/internal/discovery"
	"github.com/onmk613/kphase/internal/pki"
)

// pemCA 生成 PEM 形式的自签 CA 证书。
func pemCA(t *testing.T) []byte {
	t.Helper()
	ca, err := pki.NewCA("kubernetes-ca", "", 24*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	return pki.EncodeCertPEM(ca.Cert)
}

func testCluster() *clusterconfig.Cluster {
	c := &clusterconfig.Cluster{}
	c.Cluster.Hosts = []clusterconfig.Host{
		{Name: "m1", Address: "10.0.0.1", Roles: []clusterconfig.Role{clusterconfig.RoleMaster}},
		{Name: "w1", Address: "10.0.0.11", Roles: []clusterconfig.Role{clusterconfig.RoleWorker}},
	}
	c.ControlPlane.Endpoint = "https://10.0.0.100:6443"
	clusterconfig.SetDefaults(c)
	return c
}

func testOptions() Options {
	return Options{
		Cluster:   testCluster(),
		ClusterID: "cid-1234",
	}
}

// testOptionsWithCA 返回已经把集群 CA 落到临时 PKI 目录的选项：
// cluster-info 只从 Paths 指向的磁盘读取 CA，没有第二条注入路径。
func testOptionsWithCA(t *testing.T) Options {
	t.Helper()
	opts := testOptions()
	opts.Paths = constants.Paths{Root: t.TempDir()}
	if err := os.MkdirAll(opts.Paths.PKI(), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(opts.Paths.CertPath(constants.CACertName), pemCA(t), 0o644); err != nil {
		t.Fatal(err)
	}
	return opts
}

func TestBuildProducesEveryDocumentedResource(t *testing.T) {
	rs, err := Build(testOptions())
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	names := rs.Names()
	want := []string{
		"clusterrolebinding/kphase:bootstrap:worker",
		"clusterrolebinding/kphase:bootstrap:master",
		"clusterrolebinding/kphase:apiserver-kubelet-admin",
		"clusterrolebinding/kphase:cluster-admins",
		"clusterrole/kphase:kube-vip",
		"clusterrolebinding/kphase:kube-vip",
		"role/kube-system/kphase:bootstrap:certs",
		"rolebinding/kube-system/kphase:bootstrap:certs",
		"role/kube-public/kphase:bootstrap:cluster-info",
		"rolebinding/kube-public/kphase:bootstrap:cluster-info",
		"configmap/kube-system/kphase-cluster",
	}
	for _, w := range want {
		found := false
		for _, n := range names {
			if n == w {
				found = true
			}
		}
		if !found {
			t.Errorf("缺少资源 %s（现有：%v）", w, names)
		}
	}
	for _, n := range names {
		if strings.HasPrefix(n, "secret/") {
			t.Errorf("cluster-init 不应再创建 Secret（加入凭证由 token create 负责）: %s", n)
		}
	}
}

func TestClusterStateConfigMapCarriesIdentity(t *testing.T) {
	rs, err := Build(testOptions())
	if err != nil {
		t.Fatal(err)
	}
	cm := rs.ConfigMaps[0]
	if cm.Name != constants.ClusterStateName || cm.Namespace != constants.KubeSystemNamespace {
		t.Fatalf("集群状态对象位置不对: %s/%s", cm.Namespace, cm.Name)
	}
	if got := cm.Data["clusterID"]; got != "cid-1234" {
		t.Errorf("kphase-cluster.clusterID = %q, want cid-1234", got)
	}
	if len(cm.Data) != 1 {
		t.Errorf("kphase-cluster 只应保存 clusterID，实际 %v", cm.Data)
	}
}

func TestBuildRejectsMissingIdentity(t *testing.T) {
	opts := testOptions()
	opts.ClusterID = ""
	if _, err := Build(opts); err == nil {
		t.Fatal("缺少 clusterID 必须报错（它是集群身份）")
	}
	if _, err := Build(Options{}); err == nil {
		t.Fatal("缺少集群配置必须报错")
	}
}

func TestBootstrapApplyIsIdempotent(t *testing.T) {
	ctx := context.Background()
	client := fake.NewSimpleClientset()
	rs, err := Build(testOptions())
	if err != nil {
		t.Fatal(err)
	}
	done, err := rs.Check(ctx, client)
	if err != nil {
		t.Fatal(err)
	}
	if done {
		t.Fatal("空集群不应报告完成")
	}
	if err := rs.Apply(ctx, client, nil); err != nil {
		t.Fatalf("Apply: %v", err)
	}
	done, err = rs.Check(ctx, client)
	if err != nil || !done {
		t.Fatalf("Apply 后 Check(done=%v err=%v)", done, err)
	}
	// 再应用一次不应报错（对象已存在）。
	if err := rs.Apply(ctx, client, nil); err != nil {
		t.Fatalf("重复 Apply 必须幂等: %v", err)
	}

	// 校验关键对象真实落库。
	if _, err := client.RbacV1().ClusterRoleBindings().Get(ctx, "kphase:bootstrap:master", metav1.GetOptions{}); err != nil {
		t.Fatalf("master 引导绑定未创建: %v", err)
	}
}

func TestApplyPreservesClusterInfoIdentityAndSignatures(t *testing.T) {
	ctx := context.Background()
	existing := &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Name: constants.ClusterInfoName, Namespace: constants.KubePublicNamespace},
		Data: map[string]string{
			"kphase-cluster-id":            "cid-1234",
			"kphase-cluster-id-jws-abcdef": "id-sig",
			"jws-kubeconfig-abcdef":        "kc-sig",
		},
	}
	client := fake.NewSimpleClientset(existing)
	opts := testOptionsWithCA(t)
	rs, err := Build(opts)
	if err != nil {
		t.Fatal(err)
	}
	if err := rs.Apply(ctx, client, nil); err != nil {
		t.Fatalf("Apply: %v", err)
	}
	cm, err := client.CoreV1().ConfigMaps(constants.KubePublicNamespace).Get(ctx, constants.ClusterInfoName, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"kphase-cluster-id", "kphase-cluster-id-jws-abcdef", "jws-kubeconfig-abcdef"} {
		if cm.Data[key] == "" {
			t.Fatalf("cluster-info 的 %s 被覆盖丢失: %v", key, cm.Data)
		}
	}
}

// TestRepairCheckDetectsAndRestoresMissingClusterID 固定 repair 的 cluster-info
// 期望集合：clusterID 被删后 Check 必须失败，Apply 恢复它，并保留 token create
// 写入的逐令牌 JWS 等动态键。
func TestRepairCheckDetectsAndRestoresMissingClusterID(t *testing.T) {
	ctx := context.Background()
	opts := testOptionsWithCA(t)
	rs, err := Build(opts)
	if err != nil {
		t.Fatal(err)
	}
	client := fake.NewSimpleClientset()
	if err := rs.Apply(ctx, client, nil); err != nil {
		t.Fatalf("Apply: %v", err)
	}
	cm, err := client.CoreV1().ConfigMaps(constants.KubePublicNamespace).Get(ctx, constants.ClusterInfoName, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	cm.Data[discovery.ClusterIDJWSPrefix+"abcdef"] = "id-sig"
	cm.Data[tokenapi.JWSSignatureKeyPrefix+"abcdef"] = "kc-sig"
	delete(cm.Data, discovery.ClusterIDKey)
	if _, err := client.CoreV1().ConfigMaps(constants.KubePublicNamespace).Update(ctx, cm, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}

	done, err := rs.Check(ctx, client)
	if err != nil {
		t.Fatalf("Check: %v", err)
	}
	if done {
		t.Fatal("cluster-info.clusterID 缺失时 Check 不应报告完成")
	}
	if err := rs.Apply(ctx, client, nil); err != nil {
		t.Fatalf("Apply: %v", err)
	}
	restored, err := client.CoreV1().ConfigMaps(constants.KubePublicNamespace).Get(ctx, constants.ClusterInfoName, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if got := restored.Data[discovery.ClusterIDKey]; got != opts.ClusterID {
		t.Fatalf("Apply 未恢复 clusterID: got %q, want %q", got, opts.ClusterID)
	}
	for _, key := range []string{discovery.ClusterIDJWSPrefix + "abcdef", tokenapi.JWSSignatureKeyPrefix + "abcdef"} {
		if restored.Data[key] == "" {
			t.Fatalf("Apply 丢失了动态 JWS 键 %s: %v", key, restored.Data)
		}
	}
	done, err = rs.Check(ctx, client)
	if err != nil || !done {
		t.Fatalf("恢复后 Check(done=%v err=%v)", done, err)
	}
}

// TestRepairRejectsConflictingClusterID 固定不可变身份的冲突处理：live 公布了
// 另一个 clusterID 时不能用本机 node.yaml 的值静默覆盖，Check 与 Apply 都必须
// 报错且保持原值。
func TestRepairRejectsConflictingClusterID(t *testing.T) {
	ctx := context.Background()
	rs, err := Build(testOptionsWithCA(t))
	if err != nil {
		t.Fatal(err)
	}
	client := fake.NewSimpleClientset()
	if err := rs.Apply(ctx, client, nil); err != nil {
		t.Fatalf("Apply: %v", err)
	}
	cm, err := client.CoreV1().ConfigMaps(constants.KubePublicNamespace).Get(ctx, constants.ClusterInfoName, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	cm.Data[discovery.ClusterIDKey] = "cid-other"
	if _, err := client.CoreV1().ConfigMaps(constants.KubePublicNamespace).Update(ctx, cm, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}

	done, err := rs.Check(ctx, client)
	if err == nil || done {
		t.Fatalf("身份不一致时 Check 必须报错，实际 done=%v err=%v", done, err)
	}
	if err := rs.Apply(ctx, client, nil); err == nil {
		t.Fatal("身份不一致时 Apply 必须拒绝覆盖")
	}
	live, err := client.CoreV1().ConfigMaps(constants.KubePublicNamespace).Get(ctx, constants.ClusterInfoName, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if got := live.Data[discovery.ClusterIDKey]; got != "cid-other" {
		t.Fatalf("冲突身份被静默覆盖: got %q, want cid-other", got)
	}
}

// TestRepairUpdatesConfigDigestsAndPreservesTokenJWS 确认摘要变化仍由
// cluster-init 收敛：Check 能发现旧摘要，Apply 写入新摘要，同时保留 token
// create 的 JWS 键（因此不需要重新签发 token 或延长其生命周期）。
func TestRepairUpdatesConfigDigestsAndPreservesTokenJWS(t *testing.T) {
	ctx := context.Background()
	opts := testOptionsWithCA(t)
	rs, err := Build(opts)
	if err != nil {
		t.Fatal(err)
	}
	client := fake.NewSimpleClientset()
	if err := rs.Apply(ctx, client, nil); err != nil {
		t.Fatalf("Apply: %v", err)
	}
	cm, err := client.CoreV1().ConfigMaps(constants.KubePublicNamespace).Get(ctx, constants.ClusterInfoName, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	cm.Data[discovery.SharedConfigDigestKey] = "stale-shared"
	cm.Data[discovery.MasterConfigDigestKey] = "stale-master"
	cm.Data[discovery.ClusterIDJWSPrefix+"abcdef"] = "id-sig"
	cm.Data[tokenapi.JWSSignatureKeyPrefix+"abcdef"] = "kc-sig"
	if _, err := client.CoreV1().ConfigMaps(constants.KubePublicNamespace).Update(ctx, cm, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}

	done, err := rs.Check(ctx, client)
	if err != nil {
		t.Fatalf("Check: %v", err)
	}
	if done {
		t.Fatal("摘要不匹配时 Check 不应报告完成")
	}
	if err := rs.Apply(ctx, client, nil); err != nil {
		t.Fatalf("Apply: %v", err)
	}
	updated, err := client.CoreV1().ConfigMaps(constants.KubePublicNamespace).Get(ctx, constants.ClusterInfoName, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	shared, err := clusterconfig.SharedConfigDigest(opts.Cluster)
	if err != nil {
		t.Fatal(err)
	}
	master, err := clusterconfig.MasterConfigDigest(opts.Cluster)
	if err != nil {
		t.Fatal(err)
	}
	if got := updated.Data[discovery.SharedConfigDigestKey]; got != shared {
		t.Fatalf("shared digest = %q, want %q", got, shared)
	}
	if got := updated.Data[discovery.MasterConfigDigestKey]; got != master {
		t.Fatalf("master digest = %q, want %q", got, master)
	}
	for _, key := range []string{discovery.ClusterIDJWSPrefix + "abcdef", tokenapi.JWSSignatureKeyPrefix + "abcdef"} {
		if updated.Data[key] == "" {
			t.Fatalf("摘要更新丢失了 token JWS 键 %s: %v", key, updated.Data)
		}
	}
}

func TestApplyRejectsMissingClient(t *testing.T) {
	rs, err := Build(testOptions())
	if err != nil {
		t.Fatal(err)
	}
	if err := rs.Apply(context.Background(), nil, nil); err == nil {
		t.Fatal("缺少客户端必须报错")
	}
	if _, err := rs.Check(context.Background(), nil); err == nil {
		t.Fatal("缺少客户端必须报错")
	}
}

func TestSummaryAndNamesAreDeterministic(t *testing.T) {
	rs, err := Build(testOptions())
	if err != nil {
		t.Fatal(err)
	}
	first := rs.Names()
	second := rs.Names()
	for i := range first {
		if first[i] != second[i] {
			t.Fatalf("Names() 不确定: %v vs %v", first, second)
		}
	}
	// kube-vip 的 ClusterRole + 绑定是唯一自建 ClusterRole；其余仍绑定内置角色。
	if !strings.Contains(rs.Summary(), "clusterrole=1") ||
		!strings.Contains(rs.Summary(), "clusterrolebinding=8") ||
		!strings.Contains(rs.Summary(), "role=2") ||
		!strings.Contains(rs.Summary(), "rolebinding=2") ||
		strings.Contains(rs.Summary(), "namespace=") {
		t.Fatalf("Summary 不正确: %s", rs.Summary())
	}
}

// TestBindingsTargetBuiltInRoles 固定内置角色绑定不漂移，且 admin.conf 的组绑
// 内置 cluster-admin；唯一的自建 ClusterRole 是 kube-vip 专用最小权限角色。
func TestBindingsTargetBuiltInRoles(t *testing.T) {
	rs, err := Build(testOptions())
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	roleRef := map[string]string{}
	for _, b := range rs.ClusterRoleBindings {
		if b.RoleRef.Kind != "ClusterRole" || b.RoleRef.APIGroup != rbacv1.GroupName {
			t.Errorf("%s 的 RoleRef 不合法: %+v", b.Name, b.RoleRef)
		}
		roleRef[b.Name] = b.RoleRef.Name
	}
	if roleRef["kphase:cluster-admins"] != "cluster-admin" {
		t.Errorf("kphase:cluster-admins 应绑内置 cluster-admin，实际 %q", roleRef["kphase:cluster-admins"])
	}
	if roleRef["kphase:kube-vip"] != constants.ClusterRoleKubeVIP {
		t.Errorf("kube-vip 绑定应引用 %s，实际 %q", constants.ClusterRoleKubeVIP, roleRef["kphase:kube-vip"])
	}
	for name, role := range roleRef {
		if name != "kphase:kube-vip" && strings.HasPrefix(role, "kphase:") {
			t.Errorf("除 kube-vip 外不应引用自建 ClusterRole %q", role)
		}
	}
}

// TestKubeVIPRBAC 固定 kube-vip 专用身份的最小权限：Leader Election 所需的
// Lease、节点访问与 kube-vip 控制面使用的资源都在角色里，且只绑定到专用组。
func TestKubeVIPRBAC(t *testing.T) {
	rs, err := Build(testOptions())
	if err != nil {
		t.Fatal(err)
	}
	var role *rbacv1.ClusterRole
	for _, r := range rs.ClusterRoles {
		if r.Name == constants.ClusterRoleKubeVIP {
			role = r
		}
	}
	if role == nil {
		t.Fatalf("缺少 kube-vip ClusterRole: %v", rs.Names())
	}
	verbs := map[string]map[string]bool{}
	for _, rule := range role.Rules {
		for _, res := range rule.Resources {
			if verbs[res] == nil {
				verbs[res] = map[string]bool{}
			}
			for _, verb := range rule.Verbs {
				verbs[res][verb] = true
			}
		}
	}
	for _, want := range []struct{ resource, verb string }{
		{"leases", "create"},
		{"leases", "update"},
		{"nodes", "get"},
		{"services/status", "update"},
	} {
		if !verbs[want.resource][want.verb] {
			t.Errorf("kube-vip ClusterRole 缺少 %s %s: %+v", want.verb, want.resource, role.Rules)
		}
	}
	var found bool
	for _, b := range rs.ClusterRoleBindings {
		if b.Name != constants.ClusterRoleKubeVIP {
			continue
		}
		found = true
		if b.RoleRef.Name != constants.ClusterRoleKubeVIP {
			t.Errorf("kube-vip binding 引用了 %q", b.RoleRef.Name)
		}
		if len(b.Subjects) != 1 || b.Subjects[0].Kind != rbacv1.GroupKind ||
			b.Subjects[0].Name != constants.GroupKubeVIP {
			t.Errorf("kube-vip binding subjects = %+v", b.Subjects)
		}
	}
	if !found {
		t.Fatal("缺少 kube-vip ClusterRoleBinding")
	}
}

// TestClusterInfoIsPubliclyReadable 固定 join 的第一步权限：内置
// system:public-info-viewer 只有非资源 URL 规则（/version、/healthz…），
// 读不到 kube-public/cluster-info，必须由 kube-public 里的单资源 Role 授予。
// discovery 首跳不能携带 bootstrap token（TLS 尚未认证），所以必须允许匿名
// 读取；已认证节点也需要同一读取权限。
func TestClusterInfoIsPubliclyReadable(t *testing.T) {
	rs, err := Build(testOptions())
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	var role *rbacv1.Role
	for _, r := range rs.Roles {
		if r.Name == "kphase:bootstrap:cluster-info" && r.Namespace == constants.KubePublicNamespace {
			role = r
		}
	}
	if role == nil {
		t.Fatalf("缺少 kube-public 的 cluster-info Role（现有 %v）", rs.Names())
	}
	if len(role.Rules) != 1 {
		t.Fatalf("cluster-info Role 应只有一条规则: %+v", role.Rules)
	}
	rule := role.Rules[0]
	if !slices.Equal(rule.APIGroups, []string{""}) ||
		!slices.Equal(rule.Resources, []string{"configmaps"}) ||
		!slices.Equal(rule.ResourceNames, []string{constants.ClusterInfoName}) ||
		!slices.Equal(rule.Verbs, []string{"get"}) {
		t.Fatalf("cluster-info Role 应只允许 get configmaps/cluster-info，实际 %+v", rule)
	}
	var rb *rbacv1.RoleBinding
	for _, b := range rs.RoleBindings {
		if b.Name == role.Name && b.Namespace == role.Namespace {
			rb = b
		}
	}
	if rb == nil {
		t.Fatalf("缺少 cluster-info RoleBinding")
	}
	// RoleBinding 只能引用同命名空间的 Role；引用内置 ClusterRole 不会有权限。
	if rb.RoleRef.Kind != "Role" || rb.RoleRef.Name != role.Name || rb.RoleRef.APIGroup != rbacv1.GroupName {
		t.Fatalf("RoleBinding 的 RoleRef 不合法: %+v", rb.RoleRef)
	}
	subjects := map[string]bool{}
	for _, sub := range rb.Subjects {
		if sub.Kind != rbacv1.GroupKind || sub.APIGroup != rbacv1.GroupName {
			t.Errorf("subject 必须是组: %+v", sub)
		}
		subjects[sub.Name] = true
	}
	if !subjects["system:unauthenticated"] {
		t.Errorf("RoleBinding 必须允许 system:unauthenticated 读取 cluster-info: %+v", rb.Subjects)
	}
	if !subjects["system:authenticated"] {
		t.Errorf("RoleBinding 必须允许 system:authenticated 读取 cluster-info: %+v", rb.Subjects)
	}
}

// TestClusterInfoHasNoPerTokenSignatures 固定 init 的边界：cluster-info 发布
// kubeconfig 与 clusterID（不带签名）；每个令牌的 JWS 和集群身份 JWS
// 由 token create 在签发时写入。
func TestClusterInfoHasNoPerTokenSignatures(t *testing.T) {
	opts := testOptionsWithCA(t)

	rs, err := Build(opts)
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	var ci *corev1.ConfigMap
	for _, cm := range rs.ConfigMaps {
		if cm.Name == constants.ClusterInfoName {
			ci = cm
		}
	}
	if ci == nil {
		t.Fatal("缺少 cluster-info ConfigMap")
	}
	if ci.Namespace != constants.KubePublicNamespace {
		t.Fatalf("cluster-info 必须在 kube-public，实际 %s", ci.Namespace)
	}
	if ci.Data[tokenapi.KubeConfigKey] == "" {
		t.Fatal("cluster-info 缺少 kubeconfig")
	}
	if got := ci.Data[discovery.ClusterIDKey]; got != "cid-1234" {
		t.Fatalf("init 应发布 clusterID（不带签名），got %q", got)
	}
	for key := range ci.Data {
		if strings.HasPrefix(key, tokenapi.JWSSignatureKeyPrefix) {
			t.Errorf("init 不应写令牌 JWS: %s", key)
		}
		if strings.HasPrefix(key, discovery.ClusterIDJWSPrefix) {
			t.Errorf("init 不应写集群身份 JWS: %s", key)
		}
	}
	// kubeconfig 必须内嵌 CA 且指向可外部访问的地址（不能是 127.0.0.1）。
	blob, err := clientcmd.Load([]byte(ci.Data[tokenapi.KubeConfigKey]))
	if err != nil {
		t.Fatalf("kubeconfig 不可解析: %v", err)
	}
	cluster := blob.Clusters["kubernetes"]
	if cluster == nil || len(cluster.CertificateAuthorityData) == 0 {
		t.Fatal("kubeconfig 未内嵌 CA data")
	}
	if strings.Contains(cluster.Server, "127.0.0.1") {
		t.Fatalf("cluster-info 的 server 不能是回环地址: %s", cluster.Server)
	}
}

// TestClusterInfoUsesExternalEndpoint 优先公布 controlPlane.endpoint。
func TestClusterInfoUsesExternalEndpoint(t *testing.T) {
	opts := testOptionsWithCA(t)
	opts.Cluster.ControlPlane.Endpoint = "https://k8s.example.com:6443"
	cm, err := clusterInfoConfigMap(opts)
	if err != nil {
		t.Fatal(err)
	}
	blob, err := clientcmd.Load([]byte(cm.Data["kubeconfig"]))
	if err != nil {
		t.Fatal(err)
	}
	if got := blob.Clusters["kubernetes"].Server; got != "https://k8s.example.com:6443" {
		t.Fatalf("server = %s", got)
	}
}

// TestClusterInfoUsesConfiguredAPIServerPort 固定 cluster-info 原样公布
// controlPlane.endpoint 中的显式端口。
func TestClusterInfoUsesConfiguredAPIServerPort(t *testing.T) {
	opts := testOptionsWithCA(t)
	opts.Cluster.ControlPlane.APIServer.Port = 16443
	opts.Cluster.ControlPlane.Endpoint = "https://k8s.example.com:16443"
	cm, err := clusterInfoConfigMap(opts)
	if err != nil {
		t.Fatal(err)
	}
	blob, err := clientcmd.Load([]byte(cm.Data["kubeconfig"]))
	if err != nil {
		t.Fatal(err)
	}
	if got := blob.Clusters["kubernetes"].Server; got != "https://k8s.example.com:16443" {
		t.Fatalf("server = %s, want https://k8s.example.com:16443", got)
	}
}

// TestClusterInfoRequiresCA: 没有 CA 就不能生成 cluster-info（必须先跑 certs）。
func TestClusterInfoRequiresCA(t *testing.T) {
	opts := testOptions()
	opts.Paths = constants.Paths{Root: t.TempDir()}
	if _, err := clusterInfoConfigMap(opts); err == nil {
		t.Fatal("没有 CA 时必须报错")
	}
}

func TestApplyPolicyUpdateCarriesResourceVersion(t *testing.T) {
	ctx := context.Background()
	rs, err := Build(testOptions())
	if err != nil {
		t.Fatal(err)
	}
	client := fake.NewSimpleClientset()
	// fake clientset 不会像 apiserver 那样给对象分配 resourceVersion，
	// 而生产代码正是靠 Get 拿到的 RV 去 Update 的：这里先补上 create 赋 RV 的行为，
	// 再在 update 上强制要求它（否则测不出真实约束）。
	assign := func() k8stesting.ReactionFunc {
		return func(action k8stesting.Action) (bool, runtime.Object, error) {
			obj := action.(k8stesting.CreateAction).GetObject()
			accessor, err := meta.Accessor(obj)
			if err != nil {
				t.Fatalf("取 metadata 失败: %v", err)
			}
			accessor.SetResourceVersion("1")
			return false, nil, nil
		}
	}
	client.PrependReactor("create", "validatingadmissionpolicies", assign())
	client.PrependReactor("create", "validatingadmissionpolicybindings", assign())
	client.PrependReactor("update", "validatingadmissionpolicies", checkRVOnUpdate(t, "validatingadmissionpolicies"))
	client.PrependReactor("update", "validatingadmissionpolicybindings", checkRVOnUpdate(t, "validatingadmissionpolicybindings"))

	if err := rs.Apply(ctx, client, nil); err != nil {
		t.Fatalf("首次 Apply: %v", err)
	}
	if err := rs.Apply(ctx, client, nil); err != nil {
		t.Fatalf("第二次 Apply 必须带 resourceVersion 才能成功: %v", err)
	}
}

// checkRVOnUpdate 模拟 apiserver 对 update 的 resourceVersion 校验。
func checkRVOnUpdate(t *testing.T, kind string) k8stesting.ReactionFunc {
	t.Helper()
	return func(action k8stesting.Action) (bool, runtime.Object, error) {
		obj := action.(k8stesting.UpdateAction).GetObject()
		accessor, err := meta.Accessor(obj)
		if err != nil {
			t.Fatalf("取 metadata 失败: %v", err)
		}
		if accessor.GetResourceVersion() == "" {
			return true, nil, fmt.Errorf("%s %q 的 update 缺少 resourceVersion（真实 apiserver 会拒绝）",
				kind, accessor.GetName())
		}
		return false, nil, nil
	}
}

// TestCheckDetectsDriftedObjects 锁定 cluster-init 的 Check 与 Apply 同源：
// 对象存在但内容被改过时必须返回 false，否则 node repair 会跳过收敛。
func TestCheckDetectsDriftedObjects(t *testing.T) {
	ctx := context.Background()
	client := fake.NewSimpleClientset()
	rs, err := Build(testOptions())
	if err != nil {
		t.Fatal(err)
	}
	if err := rs.Apply(ctx, client, nil); err != nil {
		t.Fatalf("Apply: %v", err)
	}
	cm, err := client.CoreV1().ConfigMaps(constants.KubeSystemNamespace).Get(ctx, constants.ClusterStateName, metav1.GetOptions{})
	if err != nil {
		t.Fatalf("读取 cluster-state ConfigMap: %v", err)
	}
	if cm.Data == nil {
		cm.Data = map[string]string{}
	}
	cm.Data["clusterID"] = "cid-drift"
	if _, err := client.CoreV1().ConfigMaps(constants.KubeSystemNamespace).Update(ctx, cm, metav1.UpdateOptions{}); err != nil {
		t.Fatalf("制造漂移: %v", err)
	}
	done, err := rs.Check(ctx, client)
	if err != nil {
		t.Fatalf("Check: %v", err)
	}
	if done {
		t.Fatal("内容漂移后 Check 不应报告完成")
	}
}

// TestCheckIgnoresTokenCreateKeys: cluster-info 里由 token create 写入的 JWS/clusterID
// 不属于 cluster-init 的受管字段；它们存在时 Check 仍应报告完成，避免 node repair
// 每次都重跑 cluster-init。
func TestCheckIgnoresTokenCreateKeys(t *testing.T) {
	ctx := context.Background()
	client := fake.NewSimpleClientset()
	opts := testOptionsWithCA(t)
	rs, err := Build(opts)
	if err != nil {
		t.Fatal(err)
	}
	if err := rs.Apply(ctx, client, nil); err != nil {
		t.Fatalf("Apply: %v", err)
	}
	cm, err := client.CoreV1().ConfigMaps(constants.KubePublicNamespace).Get(ctx, constants.ClusterInfoName, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	cm.Data[discovery.ClusterIDKey] = "cid-1234"
	cm.Data[discovery.ClusterIDJWSPrefix+"abcdef"] = "id-sig"
	cm.Data[tokenapi.JWSSignatureKeyPrefix+"abcdef"] = "kc-sig"
	if _, err := client.CoreV1().ConfigMaps(constants.KubePublicNamespace).Update(ctx, cm, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	done, err := rs.Check(ctx, client)
	if err != nil {
		t.Fatalf("Check: %v", err)
	}
	if !done {
		t.Fatal("token create 写入的动态键不应让 cluster-init 判定漂移")
	}

	// 受管字段（kubeconfig）被改坏时必须仍然能检测到。
	cm.Data[tokenapi.KubeConfigKey] = "tampered"
	if _, err := client.CoreV1().ConfigMaps(constants.KubePublicNamespace).Update(ctx, cm, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	done, err = rs.Check(ctx, client)
	if err != nil {
		t.Fatalf("Check: %v", err)
	}
	if done {
		t.Fatal("cluster-info 的 kubeconfig 漂移必须被检测到")
	}
}
