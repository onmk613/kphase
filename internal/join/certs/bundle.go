package certs

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"

	clusterconfig "github.com/onmk613/kphase/internal/config"
	"github.com/onmk613/kphase/internal/constants"
	"github.com/onmk613/kphase/internal/pki"
	"github.com/onmk613/kphase/internal/util/fsutil"
)

// bundleVersion 是证书包的结构版本；文件集合或语义变化时必须递增。
const bundleVersion = 2

// 证书包中的规范文件键（相对 /etc/kubernetes）。
const (
	// FileCACert 是集群根 CA 证书。
	FileCACert = "pki/ca.crt"
	// FileServiceAccountPub 是 ServiceAccount 公钥。
	FileServiceAccountPub = "pki/sa.pub"
	// FileServiceAccountKey 是 ServiceAccount 私钥。
	FileServiceAccountKey = "pki/sa.key"
	// FileEncryptionConfig 是静态加密配置。
	FileEncryptionConfig = "encryption/config.yaml"
)

// bundleFile 是一张证书包文件的规范：键、权限、是否必需/可选。
type bundleFile struct {
	Key      string
	Mode     fs.FileMode
	Required bool
	Optional bool
}

// bundleFiles 是版本 2 的唯一文件表：证书部分来自 pki.Catalogue，
// SA/加密配置由本包补充。
func bundleFiles() []bundleFile {
	var out []bundleFile
	for _, f := range pki.DefaultCatalogue.ShippedFiles() {
		out = append(out, bundleFile{Key: f.Key, Mode: f.Mode, Required: f.Required, Optional: f.Optional})
	}
	out = append(out,
		bundleFile{FileServiceAccountPub, pki.CertFileMode, true, false},
		bundleFile{FileServiceAccountKey, pki.KeyFileMode, true, false},
		bundleFile{FileEncryptionConfig, 0o600, true, false},
	)
	return out
}

var (
	requiredFiles = []string{}
	optionalFiles = []string{}
	knownFiles    = map[string]bool{}
	fileModes     = map[string]fs.FileMode{}
)

func init() {
	for _, f := range bundleFiles() {
		knownFiles[f.Key] = true
		fileModes[f.Key] = f.Mode
		if f.Required {
			requiredFiles = append(requiredFiles, f.Key)
		}
		if f.Optional {
			optionalFiles = append(optionalFiles, f.Key)
		}
	}
}

// 错误。
var (
	// errMalformed 表示证书包结构非法（只在包内判定）。
	errMalformed = errors.New("join-certs: malformed certificate bundle")
	// ErrUnknownFile 表示证书包包含未知文件键。
	ErrUnknownFile = errors.New("join-certs: unknown file key")
	// ErrCAKeyConflict 表示本机已有不同的 CA 私钥且未加 --replace-pki。
	ErrCAKeyConflict = errors.New("join-certs: CA private key conflict")
)

// Bundle 是加密前/解密后的证书包。
type Bundle struct {
	// Version 是结构版本。
	Version int `json:"version"`
	// ClusterID 是集群身份，用于提示与排障（不参与鉴权）。
	ClusterID string `json:"clusterID,omitempty"`
	// Files 是规范文件键到内容的映射。
	Files map[string][]byte `json:"files"`
}

// New 返回一个空证书包。
func New(clusterID string) *Bundle {
	return &Bundle{Version: bundleVersion, ClusterID: clusterID, Files: map[string][]byte{}}
}

// Validate 校验版本、文件键与必需文件集合。
func (b *Bundle) Validate() error {
	if b == nil {
		return fmt.Errorf("%w: certificate bundle is nil", errMalformed)
	}
	if b.Version != bundleVersion {
		return fmt.Errorf("%w: version %d, expected %d", errMalformed, b.Version, bundleVersion)
	}
	if len(b.Files) == 0 {
		return fmt.Errorf("%w: no files", errMalformed)
	}
	for key := range b.Files {
		if !knownFiles[key] {
			return fmt.Errorf("%w: %s", ErrUnknownFile, key)
		}
	}
	for _, key := range requiredFiles {
		if _, ok := b.Files[key]; !ok {
			return fmt.Errorf("%w: missing required file %s", errMalformed, key)
		}
	}
	return nil
}

// TargetPath 把规范文件键映射到本机路径。
func TargetPath(paths constants.Paths, key string) (string, error) {
	switch {
	case key == FileEncryptionConfig:
		return filepath.Join(paths.EncryptionConfig(), constants.EncryptionConfigName), nil
	case strings.HasPrefix(key, "pki/etcd/"):
		name := strings.TrimPrefix(key, "pki/etcd/")
		if name == "" {
			return "", fmt.Errorf("%w: %s is missing a file name", ErrUnknownFile, key)
		}
		return paths.EtcdCertPath(name), nil
	case strings.HasPrefix(key, "pki/"):
		name := strings.TrimPrefix(key, "pki/")
		if name == "" {
			return "", fmt.Errorf("%w: %s is missing a file name", ErrUnknownFile, key)
		}
		return paths.CertPath(name), nil
	default:
		return "", fmt.Errorf("%w: %s is not a canonical path under pki/ or encryption/", ErrUnknownFile, key)
	}
}

// fileModeFor 返回规范文件键的落盘权限。
func fileModeFor(key string) (fs.FileMode, bool) {
	mode, ok := fileModes[key]
	return mode, ok
}

// Build 从签发节点本机读取密钥物料，按集群拓扑组装证书包。
// 文件集合与 pki.DefaultCatalogue 的 ShipSpec 对齐：
//   - 恒定打包（Required）：kubernetes-ca 与 front-proxy-ca 的证书/私钥、
//     ServiceAccount 密钥对，以及 encryption/config.yaml（静态加密配置恒为必需，
//     与是否启用无关——apiserver 只要有该文件就会用它）；
//   - 堆叠 etcd：再加上 etcd CA 的证书/私钥（Build 在这里显式追加）；
//   - external etcd：不带 etcd CA，只按存在性带上可选的 kphase etcd 客户端
//     证书对（pki/etcd/kphase-client.{crt,key}，Optional）；
//   - apiserver-etcd-client 证书对由加入者的 certs phase 在本机生成，从不进入证书包。
func Build(paths constants.Paths, cluster *clusterconfig.Cluster, clusterID string) (*Bundle, error) {
	if cluster == nil {
		return nil, fmt.Errorf("join-certs: cluster configuration is empty")
	}
	bundle := New(clusterID)
	required := append([]string(nil), requiredFiles...)
	if cluster.ControlPlane.Etcd.IsExternal() {
		for _, key := range optionalFiles {
			if err := bundle.addFromDisk(paths, key, false); err != nil {
				return nil, err
			}
		}
	} else {
		etcdCA := pki.DefaultCatalogue.MustAuthority(pki.CAEtcd)
		required = append(required, etcdCA.Store.FileKey(etcdCA.CertFile), etcdCA.Store.FileKey(etcdCA.KeyFile))
	}
	// encryption/config.yaml 恒为必需：缺失意味着签发节点还没完成 init。
	required = append(required, FileEncryptionConfig)
	for _, key := range required {
		if err := bundle.addFromDisk(paths, key, true); err != nil {
			return nil, err
		}
	}
	if err := bundle.Validate(); err != nil {
		return nil, err
	}
	return bundle, nil
}

// addFromDisk 读取一个文件键到证书包；required=false 时允许不存在。
func (b *Bundle) addFromDisk(paths constants.Paths, key string, required bool) error {
	target, err := TargetPath(paths, key)
	if err != nil {
		return err
	}
	data, err := os.ReadFile(target)
	if err != nil {
		if !required && errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("failed to read %s: %w", target, err)
	}
	if len(data) == 0 {
		return fmt.Errorf("%s is empty", target)
	}
	b.Files[key] = data
	return nil
}

// WriteTo 把证书包写入本机；CA 私钥冲突时要求 force。
func (b *Bundle) WriteTo(paths constants.Paths, force bool, report func(string, ...any)) error {
	if err := b.Validate(); err != nil {
		return err
	}
	if report == nil {
		report = func(string, ...any) {}
	}
	keys := make([]string, 0, len(b.Files))
	for key := range b.Files {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	if !force {
		if err := checkCAConflicts(paths, b, keys); err != nil {
			return err
		}
	}
	for _, key := range keys {
		if err := writeBundleFile(paths, b, key, force, report); err != nil {
			return err
		}
	}
	return nil
}

// checkCAConflicts 写盘前先做全量冲突预检。
// 证书包按 key 排序写盘，encryption/config.yaml、ca.crt、sa.key 都排在
// ca.key 之前；如果只在处理 ca.key 时才报冲突，用户看到的是一条“失败”
// 命令，但本机密钥材料已经被不可逆改写了。
func checkCAConflicts(paths constants.Paths, b *Bundle, keys []string) error {
	for _, key := range keys {
		if !conflictSensitive(key) {
			continue
		}
		target, err := TargetPath(paths, key)
		if err != nil {
			return err
		}
		existing, err := os.ReadFile(target)
		switch {
		case err == nil && string(existing) == string(b.Files[key]):
			continue
		case err == nil:
			return fmt.Errorf("%w: %s already exists and differs from the cluster material; overwriting would invalidate issued certificates or encrypted Secrets. "+
				"Add --replace-pki if you intend to rebuild this host's PKI/encryption keys, or run kphase reset first", ErrCAKeyConflict, target)
		case errors.Is(err, fs.ErrNotExist):
			continue
		default:
			return fmt.Errorf("failed to check existing file %s: %w", target, err)
		}
	}
	return nil
}

// writeBundleFile 写出证书包里的一个文件；CA 私钥被替换时让它签发的叶子失效。
func writeBundleFile(paths constants.Paths, b *Bundle, key string, force bool, report func(string, ...any)) error {
	content := b.Files[key]
	mode, ok := fileModeFor(key)
	if !ok {
		return fmt.Errorf("%w: %s has no defined file mode", ErrUnknownFile, key)
	}
	target, err := TargetPath(paths, key)
	if err != nil {
		return err
	}
	// replaceCA 记录本次是否真的用 --replace-pki 替换了一个已存在且内容不同的
	// CA 私钥；只有这种情况才需要让旧 CA 签发的叶子证书失效。
	replaceCA, skip, err := caReplaceAction(key, target, content, force, report)
	if err != nil {
		return err
	}
	if skip {
		return nil
	}
	changed, err := fsutil.WriteFileIfChanged(target, content, mode)
	if err != nil {
		return fmt.Errorf("failed to write %s: %w", target, err)
	}
	if changed {
		report("wrote %s", target)
	}
	if replaceCA != nil && changed {
		invalidateLeavesOf(paths, *replaceCA, report)
	}
	return nil
}

// caReplaceAction 判断一个 CA 私钥键是否需要写盘：内容相同则跳过，不同则
// 在 force 下替换并返回 CA ID，否则报冲突。
func caReplaceAction(key, target string, content []byte, force bool, report func(string, ...any)) (*pki.CAID, bool, error) {
	caID, isCA := caIDForPrivateKey(key)
	if !isCA {
		return nil, false, nil
	}
	existing, err := os.ReadFile(target)
	switch {
	case err == nil && string(existing) == string(content):
		report("identical CA private key already exists; skipping %s", target)
		return nil, true, nil
	case err == nil && !force:
		// 预检已经拦过；保留这里作为防御（调用方可能绕过预检）。
		return nil, false, fmt.Errorf("%w: %s already exists and differs from the cluster CA; overwriting would invalidate issued certificates. "+
			"Add --replace-pki if you intend to rebuild this host's PKI, or run kphase reset first", ErrCAKeyConflict, target)
	case err != nil && !errors.Is(err, fs.ErrNotExist):
		return nil, false, fmt.Errorf("failed to check existing CA private key %s: %w", target, err)
	case err == nil:
		return &caID, false, nil
	default:
		return nil, false, nil
	}
}

// invalidateLeavesOf 删除由 caID 签发的本机叶子证书/私钥，以及引用它们的
// kubeconfig。CA 私钥已经被 --replace-pki 换掉，这些叶子证书对集群不再有效；
// 留着它们，certs/kubeconfig phase 就会把“文件存在、SAN 一致”误判为已完成。
// 删除后两个 phase 的 Check 都会返回 false，由它们用新 CA 重签。
// 删除失败只报告、不中断：重签本身会覆盖这些文件。
func invalidateLeavesOf(paths constants.Paths, caID pki.CAID, report func(string, ...any)) {
	remove := func(path string) bool {
		if !fsutil.IsRegularFile(path) {
			return false
		}
		if err := os.Remove(path); err != nil {
			report("failed to remove %s signed by the old CA (the phase will overwrite it when it reissues): %v", path, err)
			return false
		}
		return true
	}
	var removed []string
	for _, leaf := range pki.DefaultCatalogue.Leaves {
		if leaf.CA != caID {
			continue
		}
		certPath, keyPath := leaf.Paths(paths)
		for _, path := range []string{certPath, keyPath} {
			if remove(path) {
				removed = append(removed, path)
			}
		}
		// kubeconfig 只是这张证书的载体：证书没了它就是一份坏凭据，而且它的
		// 存在会让 kubeconfig phase 的 Check 误报完成。一并删除，让 phase 重建。
		if leaf.KubeconfigFile != "" {
			if path := paths.KubeconfigPath(leaf.KubeconfigFile); remove(path) {
				removed = append(removed, path)
			}
		}
	}
	if len(removed) == 0 {
		report("replaced the CA private key (%s); this host has no leaf certificates signed by it", caID)
		return
	}
	report("replaced the CA private key (%s) and invalidated leaf certificates signed by the old CA (%s); the certs/kubeconfig phase will reissue them",
		caID, strings.Join(removed, ", "))
}

// conflictSensitive 列出“内容不同就不能静默覆盖”的文件：
// CA 私钥、ServiceAccount 密钥对、静态加密配置。它们一旦被替换，
// 已签发证书或已加密 Secret 会不可逆失效。
func conflictSensitive(key string) bool {
	if isCAPrivateKey(key) {
		return true
	}
	switch key {
	case FileServiceAccountKey, FileServiceAccountPub, FileEncryptionConfig:
		return true
	default:
		return false
	}
}

// caIDForPrivateKey 返回 CA 私钥文件键对应的 CA；不是 CA 私钥时返回 false。
func caIDForPrivateKey(key string) (pki.CAID, bool) {
	for _, a := range pki.DefaultCatalogue.Authorities {
		if key == a.Store.FileKey(a.KeyFile) {
			return a.ID, true
		}
	}
	return "", false
}

func isCAPrivateKey(key string) bool {
	_, ok := caIDForPrivateKey(key)
	return ok
}
