package token

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	tokenapi "k8s.io/cluster-bootstrap/token/api"

	"github.com/onmk613/kphase/internal/bootstrap"
	clusterconfig "github.com/onmk613/kphase/internal/config"
	"github.com/onmk613/kphase/internal/constants"
	"github.com/onmk613/kphase/internal/discovery"
	joincerts "github.com/onmk613/kphase/internal/join/certs"
)

// 集群级资源在 token 签发期间可能被 kube-controller-manager 并发更新
// （bootstrap-signer 会写同一个 cluster-info）。冲突时重读并重试。
const (
	clusterInfoAttempts = 5
	tokenCreateAttempts = 3
)

// Request 是一次 join 凭证签发所需的输入。
type Request struct {
	// Cluster 是集群配置，用于 master 构建证书包（etcd 拓扑等）。
	Cluster *clusterconfig.Cluster
	// Paths 解析本机 PKI 与配置文件路径。
	Paths constants.Paths
	// Client 是管理集群所需的客户端（master 上的 admin kubeconfig）。
	Client kubernetes.Interface
	// Role 是要签发的加入角色；空值等价于 worker。
	Role clusterconfig.Role
	// TTL 是 bootstrap token 的有效期；0 表示默认 2h。
	TTL time.Duration
}

// Material 是一次签发的产物，只对应一个角色、一个 token。
type Material struct {
	Role           clusterconfig.Role
	Token          bootstrap.Token
	ExpiresAt      time.Time
	CertificateKey []byte
	CACertHashes   []string
	// Reused 表示复用了集群里尚未过期的同角色 token，而不是新签发。
	Reused bool
}

// clusterMeta 是 token create 需要从集群读取的元数据。
type clusterMeta struct {
	ClusterID string
	CAPEM     []byte
	InfoData  map[string]string
}

// Issue 签发一个角色的 join 凭证并写入集群。
func Issue(ctx context.Context, req Request) (*Material, error) {
	role, ttl, err := validateIssueRequest(req)
	if err != nil {
		return nil, err
	}

	meta, err := readCluster(ctx, req.Client)
	if err != nil {
		return nil, err
	}
	// 本机有 CA 时校验它与 cluster-info 一致：token create 会为 cluster-info 签名，
	// 签名前必须确认自己签的是这台集群的信任根，而不是一份漂移的 ConfigMap。
	if err := verifyLocalCA(req.Paths, meta.CAPEM); err != nil {
		return nil, err
	}

	reusable, err := findReusableToken(ctx, req.Client, meta.InfoData, role, ttl, time.Now())
	if err != nil {
		return nil, err
	}

	// master 的证书包必须在创建任何集群对象之前构建好：本机缺文件时不应该
	// 留下一个已经注册、却无法解密的 token。
	certificateKey, bundle, err := masterBundleMaterial(req, role, meta.ClusterID)
	if err != nil {
		return nil, err
	}

	// master 轮换 certificateKey 之前先记下旧证书包（含 resourceVersion）：
	// 后续任何一步失败都要把它原样恢复，否则之前的 master join 命令全部失效，
	// 而新命令又没有发出去——集群会处于“没人能加入 master”的状态。
	previous, err := previousMasterBundle(ctx, req.Client, role)
	if err != nil {
		return nil, err
	}

	token, secret, reused, err := acquireToken(ctx, req.Client, role, ttl, reusable)
	if err != nil {
		return nil, err
	}
	issued := &issued{
		client:   req.Client,
		role:     role,
		token:    token,
		secret:   secret,
		reused:   reused,
		previous: previous,
	}

	if role == clusterconfig.RoleMaster {
		if err := issued.uploadMasterBundle(ctx, certificateKey, bundle); err != nil {
			return nil, err
		}
	}

	hashes, err := publishSignatures(ctx, req.Client, token, meta.ClusterID, meta.CAPEM)
	if err != nil {
		return nil, issued.fail(ctx, err)
	}

	return &Material{
		Role:           role,
		Token:          token,
		ExpiresAt:      expirationOf(secret, ttl),
		CertificateKey: certificateKey,
		CACertHashes:   hashes,
		Reused:         reused,
	}, nil
}

// validateIssueRequest 校验请求并补齐 role/ttl 默认值。
func validateIssueRequest(req Request) (clusterconfig.Role, time.Duration, error) {
	if req.Client == nil {
		return "", 0, fmt.Errorf("join-token: missing Kubernetes client (requires admin kubeconfig on a master)")
	}
	if req.Cluster == nil {
		return "", 0, fmt.Errorf("join-token: cluster configuration is missing")
	}
	role, err := normalizeRole(req.Role)
	if err != nil {
		return "", 0, err
	}
	ttl, err := bootstrap.ValidateTTL(req.TTL)
	if err != nil {
		return "", 0, err
	}
	return role, ttl, nil
}

// verifyLocalCA 校验本机 CA（如果存在）与 cluster-info 公布的 CA 一致。
// 在堡垒机上只签 worker token 时本机可以没有 CA，此时信任 cluster-info
// （admin kubeconfig 已经能读整个集群，cluster-info 不是额外的信任边界）。
func verifyLocalCA(paths constants.Paths, caPEM []byte) error {
	localCA, err := readOptionalLocalCA(paths)
	if err != nil {
		return err
	}
	if len(localCA) > 0 && !bytes.Equal(bytes.TrimSpace(localCA), bytes.TrimSpace(caPEM)) {
		return fmt.Errorf("local CA does not match the CA in %s/%s: refusing to issue join credentials for an unknown trust root",
			constants.KubePublicNamespace, constants.ClusterInfoName)
	}
	return nil
}

// masterBundleMaterial 为 master 角色现场生成 certificateKey 与证书包；
// 其他角色返回空值。
func masterBundleMaterial(req Request, role clusterconfig.Role, clusterID string) ([]byte, *joincerts.Bundle, error) {
	if role != clusterconfig.RoleMaster {
		return nil, nil, nil
	}
	certificateKey, _, err := joincerts.GenerateKey()
	if err != nil {
		return nil, nil, err
	}
	bundle, err := joincerts.Build(req.Paths, req.Cluster, clusterID)
	if err != nil {
		return nil, nil, fmt.Errorf("failed to assemble master certificate bundle: %w", err)
	}
	return certificateKey, bundle, nil
}

// previousMasterBundle 读取 master 轮换前的证书包（含 resourceVersion）。
func previousMasterBundle(ctx context.Context, client kubernetes.Interface, role clusterconfig.Role) (*corev1.Secret, error) {
	if role != clusterconfig.RoleMaster {
		return nil, nil
	}
	return currentBundle(ctx, client)
}

// acquireToken 复用未过期的同角色 token，否则注册一个新 token。
func acquireToken(ctx context.Context, client kubernetes.Interface, role clusterconfig.Role, ttl time.Duration, reusable *reusableToken) (bootstrap.Token, *corev1.Secret, bool, error) {
	if reusable != nil {
		return reusable.token, reusable.secret, true, nil
	}
	token, secret, err := createTokenSecret(ctx, client, role, ttl)
	if err != nil {
		return bootstrap.Token{}, nil, false, err
	}
	return token, secret, false, nil
}

// issued 记录一次签发中已经写入集群的对象，用于失败时回滚。
type issued struct {
	client                kubernetes.Interface
	role                  clusterconfig.Role
	token                 bootstrap.Token
	secret                *corev1.Secret
	reused                bool
	previous              *corev1.Secret
	createdBundle         *corev1.Secret
	bundleUploadAttempted bool
}

// rollback 清掉刚注册的 token 并把证书包恢复成 previous。
// 回滚必须用 WithoutCancel——走到这里时调用方的 ctx 往往已经超时/被取消，
// 而回滚恰恰需要能到达 apiserver。回滚失败不吞：它意味着集群里留下了失效
// 凭证或无法解密的证书包，由 fail 与主错误一起聚合返回。
func (i *issued) rollback(ctx context.Context) []error {
	rollbackCtx := context.WithoutCancel(ctx)
	var failures []error
	// previous 为 nil 时，只有这次调用创建了 kphase-certs；回滚删除必须
	// 带 UID/resourceVersion 前置条件，避免删掉并发签发者刚写入的证书包。
	if !i.reused {
		if err := i.client.CoreV1().Secrets(i.secret.Namespace).Delete(rollbackCtx, i.secret.Name, metav1.DeleteOptions{}); err != nil && !apierrors.IsNotFound(err) {
			failures = append(failures, fmt.Errorf(
				"rollback: failed to delete bootstrap token %s; manually run kphase token revoke %s: %w", i.secret.Name, i.token.ID, err))
		}
	}
	if i.role == clusterconfig.RoleMaster && i.bundleUploadAttempted {
		if err := restoreBundle(rollbackCtx, i.client, i.previous, i.createdBundle); err != nil {
			failures = append(failures, fmt.Errorf(
				"rollback: failed to restore %s/%s; previously issued master join commands may no longer work: %w",
				constants.KubeSystemNamespace, joincerts.SecretName, err))
		}
	}
	return failures
}

// fail 执行回滚，并把主错误与回滚失败聚合返回。
func (i *issued) fail(ctx context.Context, err error) error {
	failures := i.rollback(ctx)
	if len(failures) > 0 {
		return errors.Join(append([]error{err}, failures...)...)
	}
	return err
}

// uploadMasterBundle 上传 master 证书包并做写后校验，失败时回滚。
func (i *issued) uploadMasterBundle(ctx context.Context, certificateKey []byte, bundle *joincerts.Bundle) error {
	i.bundleUploadAttempted = true
	if err := joincerts.Upload(ctx, i.client, bundle, certificateKey); err != nil {
		return i.fail(ctx, fmt.Errorf("failed to upload master certificate bundle: %w", err))
	}
	// 写后校验：避免 Upload 返回成功但 Secret 实际没有更新。
	upToDate, err := joincerts.Uploaded(ctx, i.client, certificateKey)
	if err != nil {
		return i.fail(ctx, fmt.Errorf("failed to verify master certificate bundle: %w", err))
	}
	if !upToDate {
		return i.fail(ctx, fmt.Errorf("master certificate bundle verification failed after write: %s/%s does not match this certificateKey",
			constants.KubeSystemNamespace, joincerts.SecretName))
	}
	if i.previous == nil {
		current, err := currentBundle(ctx, i.client)
		if err != nil {
			return i.fail(ctx, fmt.Errorf("failed to read pre-rollback state: %w", err))
		}
		if current == nil || current.Annotations[joincerts.AnnotationKeyHash] != joincerts.KeyFingerprint(certificateKey) {
			return i.fail(ctx, fmt.Errorf("master certificate bundle was modified concurrently after write; cannot confirm the object created by this run, so rollback will not delete it"))
		}
		i.createdBundle = current
	}
	return nil
}

// currentBundle 读取当前的 kube-system/kphase-certs（含 resourceVersion）；
// 不存在时返回 (nil, nil)。master 签发失败时用它恢复旧证书包。
func currentBundle(ctx context.Context, client kubernetes.Interface) (*corev1.Secret, error) {
	secret, err := client.CoreV1().Secrets(constants.KubeSystemNamespace).Get(ctx, joincerts.SecretName, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("failed to read %s/%s: %w", constants.KubeSystemNamespace, joincerts.SecretName, err)
	}
	return secret, nil
}

// restoreBundle 把证书包恢复为 previous：previous 为 nil 表示之前不存在，
// 删除本次创建的 Secret。Update 带 resourceVersion，删除带 UID+resourceVersion
// 前置条件，若有人并发改过会以冲突失败，而不是静默覆盖/误删。
func restoreBundle(ctx context.Context, client kubernetes.Interface, previous, created *corev1.Secret) error {
	secrets := client.CoreV1().Secrets(constants.KubeSystemNamespace)
	if previous == nil {
		if created == nil {
			return fmt.Errorf("no object identity for the certificate bundle created by this run; skipping delete to avoid deleting a concurrently issued bundle")
		}
		deleteOpts := metav1.DeleteOptions{}
		var preconditions metav1.Preconditions
		if created.UID != "" {
			uid := created.UID
			preconditions.UID = &uid
		}
		if created.ResourceVersion != "" {
			rv := created.ResourceVersion
			preconditions.ResourceVersion = &rv
		}
		if preconditions.UID != nil || preconditions.ResourceVersion != nil {
			deleteOpts.Preconditions = &preconditions
		}
		err := secrets.Delete(ctx, joincerts.SecretName, deleteOpts)
		if apierrors.IsNotFound(err) {
			return nil
		}
		return err
	}
	_, err := secrets.Update(ctx, previous, metav1.UpdateOptions{})
	return err
}

// normalizeRole 把空值当成 worker；其他未知角色直接拒绝。
func normalizeRole(role clusterconfig.Role) (clusterconfig.Role, error) {
	switch role {
	case "":
		return clusterconfig.RoleWorker, nil
	case clusterconfig.RoleWorker, clusterconfig.RoleMaster:
		return role, nil
	default:
		return "", fmt.Errorf("unknown join role %q (supported: worker, master)", role)
	}
}

// readCluster 读取集群身份与 cluster-info 里公布的 CA。
func readCluster(ctx context.Context, client kubernetes.Interface) (*clusterMeta, error) {
	state, err := client.CoreV1().ConfigMaps(constants.KubeSystemNamespace).
		Get(ctx, constants.ClusterStateName, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return nil, fmt.Errorf("cluster is not initialized: %s/%s is missing; run kphase init first",
			constants.KubeSystemNamespace, constants.ClusterStateName)
	}
	if err != nil {
		return nil, fmt.Errorf("failed to read %s/%s: %w", constants.KubeSystemNamespace, constants.ClusterStateName, err)
	}
	clusterID := strings.TrimSpace(state.Data["clusterID"])
	if clusterID == "" {
		return nil, fmt.Errorf("%s/%s is missing clusterID; complete kphase init first",
			constants.KubeSystemNamespace, constants.ClusterStateName)
	}
	cm, err := client.CoreV1().ConfigMaps(constants.KubePublicNamespace).
		Get(ctx, constants.ClusterInfoName, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return nil, fmt.Errorf("%s/%s is missing; complete kphase init first",
			constants.KubePublicNamespace, constants.ClusterInfoName)
	}
	if err != nil {
		return nil, fmt.Errorf("failed to read %s/%s: %w", constants.KubePublicNamespace, constants.ClusterInfoName, err)
	}
	blob := cm.Data[tokenapi.KubeConfigKey]
	if strings.TrimSpace(blob) == "" {
		return nil, fmt.Errorf("%s/%s is missing %s", constants.KubePublicNamespace, constants.ClusterInfoName, tokenapi.KubeConfigKey)
	}
	info, err := bootstrap.ParseClusterInfoKubeconfig([]byte(blob))
	if err != nil {
		return nil, fmt.Errorf("failed to parse %s/%s: %w", constants.KubePublicNamespace, constants.ClusterInfoName, err)
	}
	if len(info.CA) == 0 {
		return nil, fmt.Errorf("%s/%s has no embedded cluster CA", constants.KubePublicNamespace, constants.ClusterInfoName)
	}
	return &clusterMeta{ClusterID: clusterID, CAPEM: info.CA, InfoData: maps.Clone(cm.Data)}, nil
}

// readOptionalLocalCA 读取本机 CA；不存在不是错误（堡垒机上可以只签 worker token）。
func readOptionalLocalCA(paths constants.Paths) ([]byte, error) {
	data, err := os.ReadFile(paths.CertPath(constants.CACertName))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, fmt.Errorf("failed to read local CA %s: %w", paths.CertPath(constants.CACertName), err)
	}
	return data, nil
}

// createTokenSecret 生成并注册一个 bootstrap token Secret。
// 极低概率的 token ID 冲突会换一个 token 重试，而不是把冲突暴露给操作者。
func createTokenSecret(ctx context.Context, client kubernetes.Interface, role clusterconfig.Role, ttl time.Duration) (bootstrap.Token, *corev1.Secret, error) {
	for attempt := 0; attempt < tokenCreateAttempts; attempt++ {
		token, err := bootstrap.NewToken()
		if err != nil {
			return bootstrap.Token{}, nil, err
		}
		secret, err := bootstrap.NewSecret(bootstrap.SecretConfig{
			Token:       token,
			Role:        role,
			Description: "kphase join token for " + string(role),
			TTL:         ttl,
			// cluster-info 的 kubeconfig 既由本命令同步签名，也由 KCM 的
			// bootstrap-signer 逐令牌签名；只有带 usage-bootstrap-signing 的
			// 令牌才会被 KCM 处理。master 令牌也必须带上，否则 HA 拓扑下
			// 新 master 会在 JWS 校验处失败。
			Signing: true,
		})
		if err != nil {
			return bootstrap.Token{}, nil, err
		}
		if _, err := client.CoreV1().Secrets(secret.Namespace).Create(ctx, secret, metav1.CreateOptions{}); err != nil {
			if apierrors.IsAlreadyExists(err) {
				continue
			}
			return bootstrap.Token{}, nil, fmt.Errorf("failed to register bootstrap token %s: %w", secret.Name, err)
		}
		return token, secret, nil
	}
	return bootstrap.Token{}, nil, fmt.Errorf("all %d generated bootstrap token IDs already exist; retry", tokenCreateAttempts)
}

// publishSignatures 把令牌对应的两类 JWS 写入 cluster-info。
// 每次重试都重新读取当前 kubeconfig 并重新计算签名，避免覆盖 KCM 的并发写入
// 或对旧内容签名。
func publishSignatures(ctx context.Context, client kubernetes.Interface, token bootstrap.Token, clusterID string, expectedCA []byte) ([]string, error) {
	var lastErr error
	for i := 0; i < clusterInfoAttempts; i++ {
		cm, err := client.CoreV1().ConfigMaps(constants.KubePublicNamespace).
			Get(ctx, constants.ClusterInfoName, metav1.GetOptions{})
		if err != nil {
			return nil, fmt.Errorf("failed to read %s/%s: %w", constants.KubePublicNamespace, constants.ClusterInfoName, err)
		}
		blob := cm.Data[tokenapi.KubeConfigKey]
		if strings.TrimSpace(blob) == "" {
			return nil, fmt.Errorf("%s/%s is missing %s", constants.KubePublicNamespace, constants.ClusterInfoName, tokenapi.KubeConfigKey)
		}
		info, err := bootstrap.ParseClusterInfoKubeconfig([]byte(blob))
		if err != nil {
			return nil, fmt.Errorf("failed to parse %s/%s: %w", constants.KubePublicNamespace, constants.ClusterInfoName, err)
		}
		if len(expectedCA) > 0 && !bytes.Equal(bytes.TrimSpace(info.CA), bytes.TrimSpace(expectedCA)) {
			return nil, fmt.Errorf("%s/%s CA changed during issuance: refusing to sign for an unknown trust root",
				constants.KubePublicNamespace, constants.ClusterInfoName)
		}
		hashes, err := bootstrap.CACertHashes(info.CA)
		if err != nil {
			return nil, fmt.Errorf("failed to compute CA pin: %w", err)
		}
		if existing := strings.TrimSpace(cm.Data[discovery.ClusterIDKey]); existing != "" && existing != clusterID {
			return nil, fmt.Errorf("cluster identity mismatch: %s is %s, this host is %s",
				constants.ClusterInfoName, existing, clusterID)
		}
		kubeconfigSig, err := bootstrap.ComputeDetachedSignature(blob, token)
		if err != nil {
			return nil, fmt.Errorf("failed to sign kubeconfig for token %s: %w", token.ID, err)
		}
		clusterIDSig, err := bootstrap.ComputeDetachedSignature(clusterID, token)
		if err != nil {
			return nil, fmt.Errorf("failed to sign cluster identity for token %s: %w", token.ID, err)
		}
		if cm.Data == nil {
			cm.Data = map[string]string{}
		}
		cm.Data[discovery.ClusterIDKey] = clusterID
		cm.Data[discovery.ClusterIDJWSPrefix+token.ID] = clusterIDSig
		cm.Data[tokenapi.JWSSignatureKeyPrefix+token.ID] = kubeconfigSig
		if _, err := client.CoreV1().ConfigMaps(constants.KubePublicNamespace).Update(ctx, cm, metav1.UpdateOptions{}); err == nil {
			return hashes, nil
		} else if !apierrors.IsConflict(err) {
			return nil, fmt.Errorf("failed to update %s: %w", constants.ClusterInfoName, err)
		} else {
			lastErr = err
		}
		time.Sleep(time.Duration(i+1) * 200 * time.Millisecond)
	}
	return nil, fmt.Errorf("failed to update %s (repeated conflicts with kube-controller-manager): %w", constants.ClusterInfoName, lastErr)
}

// expirationOf 读取 token Secret 里已经写下的精确过期时间；解析失败时回退到 TTL。
func expirationOf(secret *corev1.Secret, ttl time.Duration) time.Time {
	if secret != nil {
		raw := strings.TrimSpace(string(secret.Data[tokenapi.BootstrapTokenExpirationKey]))
		if parsed, err := time.Parse(time.RFC3339, raw); err == nil {
			return parsed
		}
	}
	return time.Now().UTC().Add(ttl)
}
