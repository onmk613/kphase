package clusterops

import (
	"errors"
	"reflect"
	"strings"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apiequality "k8s.io/apimachinery/pkg/api/equality"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/onmk613/kphase/internal/render"
)

// ErrNoClient 表示调用方没有提供 apiserver 客户端。
var ErrNoClient = errors.New("no apiserver client available")

// Refs 返回一组对象的 ref（用于错误信息和日志）。
func Refs(objects []render.Object) []string {
	out := make([]string, 0, len(objects))
	for _, o := range objects {
		out = append(out, o.Ref())
	}
	return out
}

// JoinRefs 为错误信息渲染对象 ref。
func JoinRefs(objects []render.Object) string { return strings.Join(Refs(objects), ", ") }

// needsWrite 判断是否必须写入集群。
// 判据是内容比较：desired 与 live 在受管字段上一致就不写。没有比较器的类型
// 保守地写入（宁可多一次 Update，也不要把漂移当成已收敛）。
func needsWrite(cur, desired metav1.Object) bool {
	matched, comparable := liveContentMatches(cur, desired)
	return !comparable || !matched
}

// contentMatcher 比较同一 kind 的现行对象与期望对象。
// comparable=false 表示该类型没有可靠的内容比较，调用方保守地写入。
type contentMatcher func(cur, desired metav1.Object) (matched, comparable bool)

// typedContent 把 "同类型指针 + 内容相等函数" 收敛成 contentMatcher。
// 类型不匹配不算错误，只表示无法比较（例如 apiserver 返回了别的 kind）。
func typedContent[T any](equal func(cur, desired *T) bool) contentMatcher {
	return func(cur, desired metav1.Object) (bool, bool) {
		c, ok := any(cur).(*T)
		if !ok {
			return false, false
		}
		d, ok := any(desired).(*T)
		if !ok {
			return false, false
		}
		return equal(c, d), true
	}
}

// liveContentMatchers 是 kind → 比较器的唯一表。
// 新增对象类型只需要加一行，避免扩展 type-switch 时复制类型断言与返回值。
var liveContentMatchers = map[reflect.Type]contentMatcher{
	reflect.TypeFor[*corev1.ConfigMap](): typedContent(func(c, d *corev1.ConfigMap) bool {
		return reflect.DeepEqual(c.Data, d.Data) && reflect.DeepEqual(c.BinaryData, d.BinaryData) &&
			mapContainsAll(c.Labels, d.Labels)
	}),
	reflect.TypeFor[*corev1.ServiceAccount](): typedContent(func(c, d *corev1.ServiceAccount) bool {
		return reflect.DeepEqual(c.AutomountServiceAccountToken, d.AutomountServiceAccountToken) &&
			reflect.DeepEqual(c.ImagePullSecrets, d.ImagePullSecrets) &&
			mapContainsAll(c.Labels, d.Labels)
	}),
	reflect.TypeFor[*rbacv1.ClusterRole](): typedContent(func(c, d *rbacv1.ClusterRole) bool {
		return reflect.DeepEqual(c.Rules, d.Rules) && mapContainsAll(c.Labels, d.Labels)
	}),
	reflect.TypeFor[*rbacv1.ClusterRoleBinding](): typedContent(func(c, d *rbacv1.ClusterRoleBinding) bool {
		return reflect.DeepEqual(c.RoleRef, d.RoleRef) && reflect.DeepEqual(c.Subjects, d.Subjects) &&
			mapContainsAll(c.Labels, d.Labels)
	}),
	reflect.TypeFor[*appsv1.DaemonSet]():  typedContent(daemonSetContentMatches),
	reflect.TypeFor[*appsv1.Deployment](): typedContent(deploymentContentMatches),
	reflect.TypeFor[*corev1.Service]():    typedContent(serviceContentMatches),
	reflect.TypeFor[*rbacv1.Role](): typedContent(func(c, d *rbacv1.Role) bool {
		return reflect.DeepEqual(c.Rules, d.Rules) && mapContainsAll(c.Labels, d.Labels)
	}),
	reflect.TypeFor[*rbacv1.RoleBinding](): typedContent(func(c, d *rbacv1.RoleBinding) bool {
		return reflect.DeepEqual(c.RoleRef, d.RoleRef) && reflect.DeepEqual(c.Subjects, d.Subjects) &&
			mapContainsAll(c.Labels, d.Labels)
	}),
}

func liveContentMatches(cur, desired metav1.Object) (matched, comparable bool) {
	matcher, ok := liveContentMatchers[reflect.TypeOf(desired)]
	if !ok {
		return false, false
	}
	return matcher(cur, desired)
}

// deploymentContentMatches 比较 Deployment：副本、选择器与 Pod 模板按
// DeepDerivative（apiserver 补的默认值不算漂移），但容器的容器/端口/卷列表
// 要求长度相等——DeepDerivative 只比较 desired 里出现的前 N 个元素，
// live 多出来的 sidecar、额外端口或挂载会被当成“无关字段”而漏报。
func deploymentContentMatches(cur, desired *appsv1.Deployment) bool {
	if cur == nil || desired == nil {
		return false
	}
	if !podTemplateShapeEqual(cur.Spec.Template.Spec, desired.Spec.Template.Spec) {
		return false
	}
	for i := range desired.Spec.Template.Spec.Containers {
		if !containerShapeEqual(cur.Spec.Template.Spec.Containers[i], desired.Spec.Template.Spec.Containers[i]) {
			return false
		}
	}
	return apiequality.Semantic.DeepDerivative(desired.Spec, cur.Spec) && mapContainsAll(cur.Labels, desired.Labels)
}

// serviceContentMatches 比较 Service：DeepDerivative 之外要求端口列表长度相等，
// 带外多出的端口（例如手工暴露的 NodePort）算漂移。
func serviceContentMatches(cur, desired *corev1.Service) bool {
	if cur == nil || desired == nil {
		return false
	}
	if len(cur.Spec.Ports) != len(desired.Spec.Ports) {
		return false
	}
	return apiequality.Semantic.DeepDerivative(desired.Spec, cur.Spec) && mapContainsAll(cur.Labels, desired.Labels)
}

// podTemplateShapeEqual 报告两份 Pod 模板里“按位置比较”的列表长度是否一致：
// 容器、init 容器与卷。长度不等说明 live 被注入了 sidecar/卷，或 desired 删了
// 某一项；两者都是必须修复的漂移。
func podTemplateShapeEqual(cur, desired corev1.PodSpec) bool {
	return len(cur.Containers) == len(desired.Containers) &&
		len(cur.InitContainers) == len(desired.InitContainers) &&
		len(cur.Volumes) == len(desired.Volumes)
}

// containerShapeEqual 报告单个容器的端口与挂载数量是否一致（容器名先对齐）。
func containerShapeEqual(cur, desired corev1.Container) bool {
	if cur.Name != desired.Name {
		return false
	}
	return len(cur.Ports) == len(desired.Ports) && len(cur.VolumeMounts) == len(desired.VolumeMounts)
}

// daemonSetContentMatches 比较 kphase 实际管理的字段，忽略 apiserver 默认值
// （如 dnsPolicy/restartPolicy/imagePullPolicy）。这样能捕获 `kubectl edit` 改动
// 镜像/参数但 fingerprint 注解保持不变的情况。
func daemonSetContentMatches(cur, desired *appsv1.DaemonSet) bool {
	if cur == nil || desired == nil {
		return false
	}
	if !reflect.DeepEqual(cur.Spec.Selector, desired.Spec.Selector) {
		return false
	}
	if !mapContainsAll(cur.Labels, desired.Labels) {
		return false
	}
	if !mapContainsAll(cur.Spec.Template.Labels, desired.Spec.Template.Labels) {
		return false
	}
	// Pod 模板注解里带着 kphase.io/config-hash：它是"配置变了要滚动"的唯一触发点
	// （见 internal/network/daemonset.go）。漏掉它，改 KubeProxyConfiguration 之类
	// 只进 ConfigMap 的字段时，ConfigMap 更新了、DaemonSet 却判定"无变化"，
	// 既不滚动也不报错，phase 的 Check 还会报"已完成"。
	if !mapContainsAll(cur.Spec.Template.Annotations, desired.Spec.Template.Annotations) {
		return false
	}
	live, want := cur.Spec.Template.Spec, desired.Spec.Template.Spec
	if live.ServiceAccountName != want.ServiceAccountName {
		return false
	}
	if !apiequality.Semantic.DeepEqual(live.Tolerations, want.Tolerations) ||
		!apiequality.Semantic.DeepEqual(live.NodeSelector, want.NodeSelector) ||
		!apiequality.Semantic.DeepEqual(live.Affinity, want.Affinity) {
		return false
	}
	if !podTemplateShapeEqual(live, want) ||
		!apiequality.Semantic.DeepEqual(live.Volumes, want.Volumes) {
		return false
	}
	if !containersContentEqual(live.InitContainers, want.InitContainers) {
		return false
	}
	return containersContentEqual(live.Containers, want.Containers)
}

// containersContentEqual 按位置比较容器：名称、镜像、命令/参数、环境、挂载、
// 资源、端口、探针与安全上下文。探针与安全上下文用 DeepEqual（而不是
// DeepDerivative）：desired 里省略的字段就是“必须为空”，被 kubectl edit 加上的
// privileged 之类必须被识别为漂移。
func containersContentEqual(cur, desired []corev1.Container) bool {
	if len(cur) != len(desired) {
		return false
	}
	for i := range desired {
		if cur[i].Name != desired[i].Name || cur[i].Image != desired[i].Image {
			return false
		}
		if !stringSlicesEqual(cur[i].Command, desired[i].Command) ||
			!stringSlicesEqual(cur[i].Args, desired[i].Args) {
			return false
		}
		if !reflect.DeepEqual(cur[i].Env, desired[i].Env) ||
			!reflect.DeepEqual(cur[i].EnvFrom, desired[i].EnvFrom) ||
			!reflect.DeepEqual(cur[i].VolumeMounts, desired[i].VolumeMounts) ||
			!reflect.DeepEqual(cur[i].Resources, desired[i].Resources) {
			return false
		}
		if desired[i].ImagePullPolicy != "" && cur[i].ImagePullPolicy != desired[i].ImagePullPolicy {
			return false
		}
		if !reflect.DeepEqual(normalizeContainerPorts(cur[i].Ports), normalizeContainerPorts(desired[i].Ports)) {
			return false
		}
		if !probeEqual(cur[i].LivenessProbe, desired[i].LivenessProbe) ||
			!probeEqual(cur[i].ReadinessProbe, desired[i].ReadinessProbe) ||
			!probeEqual(cur[i].StartupProbe, desired[i].StartupProbe) ||
			!apiequality.Semantic.DeepEqual(cur[i].SecurityContext, desired[i].SecurityContext) {
			return false
		}
	}
	return true
}

// probeEqual 比较探针。apiserver 会给省略字段补默认值（scheme=HTTP、
// successThreshold=1、timeoutSeconds=1、periodSeconds=10、failureThreshold=3），
// 用 DeepEqual 会把“刚 Apply 完”的 DaemonSet 永远判成漂移（真机实测：每次 repair
// 都重新 apply kube-router/kube-proxy DaemonSet，Check 永远不收敛）。
// 这里先把两边都补成同一套默认值，再做严格比较：nil/非 nil、路径、端口、
// 周期等仍然必须一致，额外注入的探针也仍然会被识别为漂移。
func probeEqual(cur, desired *corev1.Probe) bool {
	a, b := normalizeProbe(cur), normalizeProbe(desired)
	if (a == nil) != (b == nil) {
		return false
	}
	if a == nil {
		return true
	}
	return apiequality.Semantic.DeepEqual(a, b)
}

// normalizeProbe 按 apiserver 的默认值补齐探针字段。
func normalizeProbe(p *corev1.Probe) *corev1.Probe {
	if p == nil {
		return nil
	}
	out := *p
	if out.TimeoutSeconds == 0 {
		out.TimeoutSeconds = 1
	}
	if out.PeriodSeconds == 0 {
		out.PeriodSeconds = 10
	}
	if out.SuccessThreshold == 0 {
		out.SuccessThreshold = 1
	}
	if out.FailureThreshold == 0 {
		out.FailureThreshold = 3
	}
	if out.HTTPGet != nil {
		httpGet := *out.HTTPGet
		if httpGet.Scheme == "" {
			httpGet.Scheme = corev1.URISchemeHTTP
		}
		out.HTTPGet = &httpGet
	}
	return &out
}

func stringSlicesEqual(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func normalizeContainerPorts(in []corev1.ContainerPort) []corev1.ContainerPort {
	out := make([]corev1.ContainerPort, len(in))
	copy(out, in)
	for i := range out {
		if out[i].Protocol == "" {
			out[i].Protocol = corev1.ProtocolTCP
		}
	}
	return out
}

// mapContainsAll 报告 desired 里的每个键值在 cur 中都存在。
// 标签与注解的比较都用"子集"语义：外部控制器注入的额外键不判为漂移。
func mapContainsAll(cur, desired map[string]string) bool {
	for k, v := range desired {
		if cur[k] != v {
			return false
		}
	}
	return true
}
