package clusterops

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"

	clusterconfig "github.com/onmk613/kphase/internal/config"
	"github.com/onmk613/kphase/internal/constants"
	joincerts "github.com/onmk613/kphase/internal/join/certs"
	"github.com/onmk613/kphase/internal/render"
	"github.com/onmk613/kphase/internal/util/fsutil"
)

// Options 是资源集的输入。
type Options struct {
	// Cluster 是正在安装的配置 generation。
	Cluster *clusterconfig.Cluster
	// ClusterID 是不可变的集群身份。
	ClusterID string
	// PublishClusterID 表示本次渲染把 clusterID 写进 cluster-info。
	// 只有 init 节点为 true：repair 要保留 token create 写入的身份与签名；
	// 重新 init 则需要用新的 clusterID 覆盖旧身份。
	PublishClusterID bool
	// PublishTopology 表示本次渲染把集群拓扑写进 kube-system/kphase-cluster。
	// 只有 init 为 true；repair 保留已有 topology，master join 用 PublishTopology
	// 显式更新，避免旧配置把集群内拓扑缩回本地视图。
	PublishTopology bool
	// Paths 解析磁盘上的路径（读取 CA 用于 cluster-info）。
	Paths constants.Paths
}

// ResourceSet 是 cluster-init 创建的全部内容。
// 命名空间不由 kphase 创建：所有对象都落在 kube-system / kube-public。
type ResourceSet struct {
	ClusterRoles        []*rbacv1.ClusterRole
	ClusterRoleBindings []*rbacv1.ClusterRoleBinding
	Roles               []*rbacv1.Role
	RoleBindings        []*rbacv1.RoleBinding
	ConfigMaps          []*corev1.ConfigMap
}

// Build 渲染每一个集群级资源。
func Build(opts Options) (*ResourceSet, error) {
	if opts.Cluster == nil {
		return nil, fmt.Errorf("clusterinit: cluster configuration is empty")
	}
	if opts.ClusterID == "" {
		return nil, fmt.Errorf("clusterinit: clusterID must not be empty (it is the sole basis for cluster identity)")
	}
	rs := &ResourceSet{}
	rs.ClusterRoles = []*rbacv1.ClusterRole{kubeVIPClusterRole()}
	rs.ClusterRoleBindings = clusterRoleBindings()
	rs.ClusterRoleBindings = append(rs.ClusterRoleBindings,
		binding(constants.ClusterRoleKubeVIP, constants.ClusterRoleKubeVIP, rbacv1.GroupKind, constants.GroupKubeVIP))
	rs.Roles = []*rbacv1.Role{}
	rs.RoleBindings = []*rbacv1.RoleBinding{}
	// master 加入者用 bootstrap token 读取加密证书包；worker 令牌不授予该权限。
	certRole, certBinding := joinCertsRole()
	rs.Roles = append(rs.Roles, certRole)
	rs.RoleBindings = append(rs.RoleBindings, certBinding)
	// cluster-info 是公开信息：加入方在 TLS 还未认证的首跳必须匿名读取，
	// 然后用 bootstrap token 校验 JWS。
	infoRole, infoBinding := clusterInfoRole()
	rs.Roles = append(rs.Roles, infoRole)
	rs.RoleBindings = append(rs.RoleBindings, infoBinding)
	rs.ConfigMaps = []*corev1.ConfigMap{clusterStateConfigMap(opts)}
	// cluster-info 是加入方的信任起点：没有它，令牌就无法校验 CA。
	// 它要求集群 CA 已存在（certs phase 先跑）；CA 不可用时由调用方（phase）
	// 明确报错，而不是在这里失败。
	if fsutil.FileExists(opts.Paths.CertPath(constants.CACertName)) {
		ci, err := clusterInfoConfigMap(opts)
		if err != nil {
			return nil, err
		}
		rs.ConfigMaps = append(rs.ConfigMaps, ci)
	}
	return rs, nil
}

// kubeVIPClusterRole 授予 kube-vip 二进制所需的最小权限，规则与 kube-vip
// v1.3.3 的控制面 / 服务模式一致。只在显式启用 kube-vip 的集群上会签发
// GroupKubeVIP 的客户端证书，因此该角色可以预设而不扩大匿名用户面。
func kubeVIPClusterRole() *rbacv1.ClusterRole {
	return &rbacv1.ClusterRole{
		ObjectMeta: metav1.ObjectMeta{Name: constants.ClusterRoleKubeVIP},
		Rules: []rbacv1.PolicyRule{
			{
				APIGroups: []string{""},
				Resources: []string{"services/status"},
				Verbs:     []string{"update"},
			},
			{
				APIGroups: []string{""},
				Resources: []string{"services", "endpoints"},
				Verbs:     []string{"list", "get", "watch", "update"},
			},
			{
				APIGroups: []string{""},
				Resources: []string{"nodes"},
				Verbs:     []string{"list", "get", "watch", "update", "patch"},
			},
			{
				APIGroups: []string{"coordination.k8s.io"},
				Resources: []string{"leases"},
				Verbs:     []string{"list", "get", "watch", "update", "create"},
			},
			{
				APIGroups: []string{"discovery.k8s.io"},
				Resources: []string{"endpointslices"},
				Verbs:     []string{"list", "get", "watch", "update"},
			},
			{
				APIGroups: []string{""},
				Resources: []string{"pods"},
				Verbs:     []string{"list"},
			},
			{
				APIGroups: []string{"networking.k8s.io"},
				Resources: []string{"servicecidrs"},
				Verbs:     []string{"list", "get", "watch"},
			},
		},
	}
}

// RoleClusterAdmin 是内置的 cluster-admin。
const RoleClusterAdmin = "cluster-admin"

// clusterRoleBindings 返回引导分组、节点与 apiserver 到内置角色的绑定。
func clusterRoleBindings() []*rbacv1.ClusterRoleBinding {
	out := []*rbacv1.ClusterRoleBinding{
		// 引导令牌：只允许发起 TLS Bootstrap（两个分组都不含其它权限）。
		binding("kphase:bootstrap:worker", "system:node-bootstrapper", rbacv1.GroupKind, constants.GroupBootstrappersWorker),
		binding("kphase:bootstrap:master", "system:node-bootstrapper", rbacv1.GroupKind, constants.GroupBootstrappersMaster),
		// 客户端证书自动审批：system:nodes 只能为自己申请（selfnodeclient）。
		binding("kphase:nodeclient:autoapprove", "system:certificates.k8s.io:certificatesigningrequests:nodeclient",
			rbacv1.GroupKind, constants.GroupBootstrappersWorker),
		binding("kphase:nodeclient:autoapprove-master", "system:certificates.k8s.io:certificatesigningrequests:nodeclient",
			rbacv1.GroupKind, constants.GroupBootstrappersMaster),
		binding("kphase:selfnodeclient", "system:certificates.k8s.io:certificatesigningrequests:selfnodeclient",
			rbacv1.GroupKind, constants.GroupSystemNodes),
		// apiserver 访问 kubelet：把 apiserver-kubelet-client 绑到内置角色。
		binding("kphase:apiserver-kubelet-admin", "system:kubelet-api-admin",
			rbacv1.UserKind, constants.UserAPIServerKubeletClient),
		// kphase 管理员：admin.conf 的组绑内置 cluster-admin；撤销 admin.conf 的
		// 权限只需删掉这一条绑定。
		binding("kphase:cluster-admins", RoleClusterAdmin, rbacv1.GroupKind, constants.GroupClusterAdmins),
	}
	return out
}

// clusterInfoRole 允许匿名客户与 master/worker 引导分组读取 kube-public/cluster-info。
// 必须是命名空间级 Role + RoleBinding：内置 ClusterRole system:public-info-viewer
// 只有非资源 URL（/version、/healthz…）规则，没有任何 configmaps 权限，把它绑成
// ClusterRoleBinding 读不到 ConfigMap（真机实测：join 的 discovery 第一步 403）；
// RoleBinding 也只能授予"角色自身的权限"，引用它同样无效。
//
// 不能要求 bootstrap token 才能读：kphase 的 discovery 首跳还没有可信 CA，
// 带着 token 发 TLS 请求会让 MITM 直接窃取 token。cluster-info 只包含公开的
// CA/server、按 token 的 JWS 与共享配置摘要，不含 token secret；匿名可读与
// 上游 kubeadm 的公开 cluster-info 模型一致。
func clusterInfoRole() (*rbacv1.Role, *rbacv1.RoleBinding) {
	role := &rbacv1.Role{
		ObjectMeta: metav1.ObjectMeta{Name: "kphase:bootstrap:cluster-info", Namespace: constants.KubePublicNamespace},
		Rules: []rbacv1.PolicyRule{{
			APIGroups:     []string{""},
			Resources:     []string{"configmaps"},
			ResourceNames: []string{constants.ClusterInfoName},
			Verbs:         []string{"get"},
		}},
	}
	rb := &rbacv1.RoleBinding{
		ObjectMeta: metav1.ObjectMeta{Name: "kphase:bootstrap:cluster-info", Namespace: constants.KubePublicNamespace},
		RoleRef: rbacv1.RoleRef{
			APIGroup: rbacv1.GroupName,
			Kind:     "Role",
			Name:     role.Name,
		},
		Subjects: []rbacv1.Subject{
			{Kind: rbacv1.GroupKind, APIGroup: rbacv1.GroupName, Name: "system:unauthenticated"},
			// cluster-info 已经匿名可读；把已认证节点也纳入同一读取角色，
			// 让 worker 的 kubelet 客户端能比对 sharedConfigDigest。
			{Kind: rbacv1.GroupKind, APIGroup: rbacv1.GroupName, Name: "system:authenticated"},
		},
	}
	return role, rb
}

// joinCertsRole 允许 master 引导分组读取 kube-system/kphase-certs（只读、单资源）。
func joinCertsRole() (*rbacv1.Role, *rbacv1.RoleBinding) {
	role := &rbacv1.Role{
		ObjectMeta: metav1.ObjectMeta{Name: "kphase:bootstrap:certs", Namespace: constants.KubeSystemNamespace},
		Rules: []rbacv1.PolicyRule{{
			APIGroups:     []string{""},
			Resources:     []string{"secrets"},
			ResourceNames: []string{joincerts.SecretName},
			Verbs:         []string{"get"},
		}},
	}
	rb := &rbacv1.RoleBinding{
		ObjectMeta: metav1.ObjectMeta{Name: "kphase:bootstrap:certs", Namespace: constants.KubeSystemNamespace},
		RoleRef: rbacv1.RoleRef{
			APIGroup: rbacv1.GroupName,
			Kind:     "Role",
			Name:     role.Name,
		},
		Subjects: []rbacv1.Subject{
			{Kind: rbacv1.GroupKind, APIGroup: rbacv1.GroupName, Name: constants.GroupBootstrappersMaster},
		},
	}
	return role, rb
}

func binding(name, roleName, kind, subject string) *rbacv1.ClusterRoleBinding {
	return &rbacv1.ClusterRoleBinding{
		ObjectMeta: metav1.ObjectMeta{Name: name},
		RoleRef: rbacv1.RoleRef{
			APIGroup: rbacv1.GroupName,
			Kind:     "ClusterRole",
			Name:     roleName,
		},
		Subjects: []rbacv1.Subject{{
			Kind: kind, APIGroup: rbacv1.GroupName, Name: subject,
		}},
	}
}

// clusterStateConfigMap 渲染 kube-system/kphase-cluster。
func clusterStateConfigMap(opts Options) *corev1.ConfigMap {
	data := map[string]string{"clusterID": opts.ClusterID}
	if opts.PublishTopology && opts.Cluster != nil {
		if topo, err := opts.Cluster.Topology().Marshal(); err == nil {
			data["topology"] = topo
		}
	}
	return &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{
			Name:      constants.ClusterStateName,
			Namespace: constants.KubeSystemNamespace,
		},
		Data: data,
	}
}

// preserveConfigMapKeys 保留已有 ConfigMap 里期望没有的键。
// cluster-info：重新执行 cluster-init 时只渲染静态部分，不能把 token create
// 写入的 clusterID 及其 JWS、各令牌的 kubeconfig 签名抹掉，否则后续 join 会报
// "目标集群没有公布 clusterID"；kphase-cluster：repair 不渲染 topology，但
// Update 会用 desired 覆盖整个 Data，不保留会把 master join 合并的拓扑删掉。
func preserveConfigMapKeys(ctx context.Context, client kubernetes.Interface, cms []*corev1.ConfigMap, name string) error {
	for _, cm := range cms {
		if cm.Name != name {
			continue
		}
		existing, err := client.CoreV1().ConfigMaps(cm.Namespace).Get(ctx, cm.Name, metav1.GetOptions{})
		if apierrors.IsNotFound(err) {
			continue
		}
		if err != nil {
			return fmt.Errorf("failed to read %s/%s: %w", cm.Namespace, cm.Name, err)
		}
		for key, value := range existing.Data {
			if _, ok := cm.Data[key]; !ok {
				cm.Data[key] = value
			}
		}
	}
	return nil
}

// Names 返回集合里每个对象的名称（Check 与显式注入时使用）。
func (rs *ResourceSet) Names() []string {
	var out []string
	for _, r := range rs.ClusterRoles {
		out = append(out, "clusterrole/"+r.Name)
	}
	for _, b := range rs.ClusterRoleBindings {
		out = append(out, "clusterrolebinding/"+b.Name)
	}
	for _, r := range rs.Roles {
		out = append(out, "role/"+r.Namespace+"/"+r.Name)
	}
	for _, b := range rs.RoleBindings {
		out = append(out, "rolebinding/"+b.Namespace+"/"+b.Name)
	}
	for _, c := range rs.ConfigMaps {
		out = append(out, "configmap/"+c.Namespace+"/"+c.Name)
	}
	sort.Strings(out)
	return out
}

// objects 返回 Check/Apply 共用的对象列表。
func (rs *ResourceSet) objects() []render.Object {
	out := make([]render.Object, 0,
		len(rs.ClusterRoles)+len(rs.ClusterRoleBindings)+len(rs.Roles)+len(rs.RoleBindings)+len(rs.ConfigMaps))
	for _, role := range rs.ClusterRoles {
		out = append(out, render.NewClusterObject("ClusterRole", "", role.Name, role))
	}
	for _, b := range rs.ClusterRoleBindings {
		out = append(out, render.NewClusterObject("ClusterRoleBinding", "", b.Name, b))
	}
	for _, role := range rs.Roles {
		out = append(out, render.NewClusterObject("Role", role.Namespace, role.Name, role))
	}
	for _, b := range rs.RoleBindings {
		out = append(out, render.NewClusterObject("RoleBinding", b.Namespace, b.Name, b))
	}
	for _, cm := range rs.ConfigMaps {
		out = append(out, render.NewClusterObject("ConfigMap", cm.Namespace, cm.Name, cm))
	}
	return out
}

// Check 表示每个资源是否已与期望内容一致。
// 不能只判存在：Apply 承诺"已存在的对象会被更新到期望状态"，若 Check 只看
// 存在性，RBAC/ConfigMap 漂移后 Run 会被永远跳过，node repair 不收敛。
// 内容比较统一走 Matches（与 Apply 的写入判据同源，含准入策略
// 等受管字段）；NotFound 是预期的"未完成"（false,nil 供续跑），其它错误
// （如 Forbidden、网络问题）必须上抛，避免权限问题表现为"每次重跑且无诊断"。
func (rs *ResourceSet) Check(ctx context.Context, client kubernetes.Interface) (bool, error) {
	if client == nil {
		return false, fmt.Errorf("clusterinit: missing Kubernetes client")
	}
	var plain []render.Object
	for _, o := range rs.objects() {
		// cluster-info 里有 token create 动态写入的 JWS/clusterID 键；
		// kphase-cluster 的 topology 由 master join/repair 逐步合并。两者都只比较
		// 本包管理的键，否则每次 node repair 都会重跑 cluster-init 或把 topology
		// 缩回本地视图。
		if o.Kind() == "ConfigMap" && (o.Name() == constants.ClusterInfoName || o.Name() == constants.ClusterStateName) {
			matched, err := configMapKeysMatch(ctx, client, rs.configMapDesired(o.Name()))
			if err != nil {
				return false, fmt.Errorf("cluster-init: failed to check %s: %w", o.Ref(), err)
			}
			if !matched {
				return false, nil
			}
			continue
		}
		plain = append(plain, o)
	}
	drifted, err := CheckAll(ctx, client, plain)
	if err != nil {
		return false, fmt.Errorf("cluster-init: %w", err)
	}
	return len(drifted) == 0, nil
}

// configMapDesired 返回集合中指定名字的 ConfigMap。
func (rs *ResourceSet) configMapDesired(name string) *corev1.ConfigMap {
	for _, cm := range rs.ConfigMaps {
		if cm.Name == name {
			return cm
		}
	}
	return nil
}

// configMapKeysMatch 只比较 desired 里出现的键；live 多出的键不算漂移。
// cluster-info 的逐令牌 JWS 与 kphase-cluster 的 topology 由其他组件写入。
func configMapKeysMatch(ctx context.Context, client kubernetes.Interface, desired *corev1.ConfigMap) (bool, error) {
	if desired == nil {
		return true, nil
	}
	live, err := client.CoreV1().ConfigMaps(desired.Namespace).Get(ctx, desired.Name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	for key, value := range desired.Data {
		if live.Data[key] != value {
			return false, nil
		}
	}
	return true, nil
}

// PublishTopology 把本地 topology 与集群内已有 topology 合并后写回
// kube-system/kphase-cluster。master join 成功后调用：它只增加节点，不删除
// 已有节点；冲突时重读重试。
func PublishTopology(ctx context.Context, client kubernetes.Interface, cluster *clusterconfig.Cluster) error {
	if client == nil {
		return fmt.Errorf("clusterinit: missing Kubernetes client")
	}
	if cluster == nil {
		return fmt.Errorf("clusterinit: cluster configuration is empty")
	}
	for attempt := range 5 {
		cm, err := client.CoreV1().ConfigMaps(constants.KubeSystemNamespace).Get(ctx, constants.ClusterStateName, metav1.GetOptions{})
		if err != nil {
			return fmt.Errorf("failed to read %s/%s: %w", constants.KubeSystemNamespace, constants.ClusterStateName, err)
		}
		existing, err := clusterconfig.ParseTopology([]byte(cm.Data["topology"]))
		if err != nil {
			return fmt.Errorf("topology in %s/%s is unusable: %w", constants.KubeSystemNamespace, constants.ClusterStateName, err)
		}
		merged, err := clusterconfig.Clone(cluster)
		if err != nil {
			return err
		}
		if err := clusterconfig.MergeTopology(merged, existing); err != nil {
			return err
		}
		topo, err := merged.Topology().Marshal()
		if err != nil {
			return err
		}
		if cm.Data == nil {
			cm.Data = map[string]string{}
		}
		if cm.Data["topology"] == topo {
			return nil
		}
		cm.Data["topology"] = topo
		if _, err := client.CoreV1().ConfigMaps(constants.KubeSystemNamespace).Update(ctx, cm, metav1.UpdateOptions{}); err == nil {
			return nil
		} else if !apierrors.IsConflict(err) {
			return fmt.Errorf("failed to update topology in %s/%s: %w", constants.KubeSystemNamespace, constants.ClusterStateName, err)
		}
		time.Sleep(time.Duration(attempt+1) * 200 * time.Millisecond)
	}
	return fmt.Errorf("failed to update topology in %s/%s: persistent conflict", constants.KubeSystemNamespace, constants.ClusterStateName)
}

// Apply 幂等地创建或更新每一个资源。
// 幂等是硬要求：`install` 可以在任意时刻重复执行，集群初始化不能因为
// "对象已存在" 而失败。已存在对象会被更新到期望状态（人工改动会被纠正）。
func (rs *ResourceSet) Apply(ctx context.Context, client kubernetes.Interface, report func(string, ...any)) error {
	if client == nil {
		return fmt.Errorf("clusterinit: missing Kubernetes client (an admin kubeconfig is required)")
	}
	if report == nil {
		report = func(string, ...any) {}
	}
	if err := preserveConfigMapKeys(ctx, client, rs.ConfigMaps, constants.ClusterInfoName); err != nil {
		return err
	}
	if err := preserveConfigMapKeys(ctx, client, rs.ConfigMaps, constants.ClusterStateName); err != nil {
		return err
	}
	for _, o := range rs.objects() {
		changed, err := Apply(ctx, client, o)
		if err != nil {
			return fmt.Errorf("failed to apply %s %s: %w", o.Kind(), o.Name(), err)
		}
		if changed {
			report("applied %s %s", o.Kind(), o.Name())
		}
	}
	return nil
}

// Summary 渲染资源集的简短可读摘要。
func (rs *ResourceSet) Summary() string {
	kinds := map[string]int{}
	for _, name := range rs.Names() {
		kind, _, _ := strings.Cut(name, "/")
		kinds[kind]++
	}
	var parts []string
	for _, k := range []string{"clusterrole", "clusterrolebinding", "role", "rolebinding", "configmap"} {
		if n := kinds[k]; n > 0 {
			parts = append(parts, fmt.Sprintf("%s=%d", k, n))
		}
	}
	return strings.Join(parts, " ")
}
