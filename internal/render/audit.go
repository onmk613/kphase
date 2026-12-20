package render

// auditPolicyYAML 是 apiserver 审计策略的默认内容；cluster.yaml 的
// controlPlane.audit.policy 可以覆盖它，空值保持这份安全默认。
// 策略的两条硬要求：
// 1. 修改或删除准入策略属于审计重点事件，单独记录；
// 2. 其余请求只记录元数据：审计日志不应该成为集群数据的一个副本。
// kphase 的集群级对象（cluster-info、kphase-cluster、kphase-certs）都在
// kube-system/kube-public，凭据类读取由下面的 Metadata 规则统一覆盖。
const auditPolicyYAML = `apiVersion: audit.k8s.io/v1
kind: Policy
# Known read-only requests that do not need to be audited.
omitStages:
  - RequestReceived
rules:
  # 1. Changes to admission policies are high-priority events.
  - level: Request
    verbs: [create, update, patch, delete]
    resources:
      - group: admissionregistration.k8s.io
        resources: ["validatingadmissionpolicies", "validatingadmissionpolicybindings", "validatingwebhookconfigurations", "mutatingwebhookconfigurations"]
  # 2. Changes to cluster configuration and RBAC.
  - level: Request
    verbs: [create, update, patch, delete]
    resources:
      - group: rbac.authorization.k8s.io
        resources: ["clusterroles", "clusterrolebindings", "roles", "rolebindings"]
  # 3. Reads of credential resources: record metadata only (who read which object).
  - level: Metadata
    resources:
      - group: ""
        resources: [secrets, serviceaccounts, "serviceaccounts/token"]
      - group: certificates.k8s.io
        resources: ["certificatesigningrequests"]
  # 4. All other requests omit the body so the audit log does not become a copy of cluster data.
  - level: Metadata
`
