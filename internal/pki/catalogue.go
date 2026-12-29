package pki

import (
	"crypto"
	"crypto/x509"
	"fmt"
	"io/fs"
	"strings"
	"time"

	"github.com/onmk613/kphase/internal/constants"
	"github.com/onmk613/kphase/internal/util/fsutil"
)

// CertID 是叶子证书的稳定标识。
type CertID string

// 叶子证书 ID。
const (
	CertAPIServer              CertID = "apiserver"
	CertAPIServerKubeletClient CertID = "apiserver-kubelet-client"
	CertAPIServerEtcdClient    CertID = "apiserver-etcd-client"
	CertFrontProxyClient       CertID = "front-proxy-client"
	CertControllerManager      CertID = "controller-manager"
	CertScheduler              CertID = "scheduler"
	CertAdmin                  CertID = "admin"
	CertSuperAdmin             CertID = "super-admin"
	CertKubeVIP                CertID = "kube-vip"
	CertKubeletClient          CertID = "kubelet-client"
	CertEtcdServer             CertID = "etcd-server"
	CertEtcdPeer               CertID = "etcd-peer"
	CertEtcdKphaseClient       CertID = "etcd-kphase-client"
)

// CAID 是证书颁发机构的稳定标识。
type CAID string

const (
	CAKubernetes CAID = "kubernetes-ca"
	CAFrontProxy CAID = "front-proxy-ca"
	CAEtcd       CAID = "etcd-ca"
)

// Store 选择证书所在的 PKI 目录。
type Store string

// PKI 目录。
const (
	storePKI     Store = "pki"
	storeEtcdPKI Store = "pki/etcd"
)

// Placement 描述哪些节点需要一张证书。
type Placement uint8

// Placement 取值。
const (
	onNode              Placement = iota // master 或 worker / master or worker
	onMaster                             // 仅 master / masters only
	onKubeVIPMaster                      // 启用了 kube-vip 的 master
	onMixedMaster                        // 同时是 master 和 worker / master that is also a worker
	onStackedEtcdMaster                  // 本机运行 stacked etcd / host runs stacked etcd
)

// Target 是判断 Placement 的节点属性。
type Target struct {
	IsMaster bool
	IsWorker bool
	RunsEtcd bool
	// KubeVIP 表示本机启用了 kube-vip，需要 kube-vip 专用客户端身份。
	KubeVIP bool
}

// Subject 描述证书的 CN/O。
// FromNodeName 为 true 时 CN = CommonName + NodeName（例如 system:node: + 节点名）；
// CommonName 为空时 CN 就是节点名。
type Subject struct {
	CommonName    string
	FromNodeName  bool
	Organizations []string
}

// For 返回节点对应的 CN 与 O。
func (s Subject) For(nodeName string) (string, []string) {
	cn := s.CommonName
	if s.FromNodeName {
		cn += nodeName
	}
	return cn, append([]string(nil), s.Organizations...)
}

// ShipSpec 描述一个证书文件是否进入 master join 证书包。
// Required 进入 requiredFiles；Optional 进入 optionalFiles（按存在性打包）；
// Conditional 只登记为已知文件，由签发方按集群形态决定是否加入 required
// （例如 stacked etcd 的 etcd CA）。
type ShipSpec struct {
	Required    bool
	Optional    bool
	Conditional bool
}

// Leaf 是一张叶子证书的唯一声明。
type Leaf struct {
	ID             CertID
	CertFile       string
	KeyFile        string
	Store          Store
	CA             CAID
	Usages         []x509.ExtKeyUsage
	Subject        Subject
	Placement      Placement
	Restart        []string
	KubeconfigFile string
	Ship           *ShipSpec
}

// Kubeconfig 表示该证书由 kubeconfig phase 生成。
func (l Leaf) Kubeconfig() bool { return l.KubeconfigFile != "" }

// Applies 报告该证书是否适用于目标节点。
func (l Leaf) Applies(t Target) bool {
	switch l.Placement {
	case onNode:
		return t.IsMaster || t.IsWorker
	case onMaster:
		return t.IsMaster
	case onKubeVIPMaster:
		return t.IsMaster && t.KubeVIP
	case onMixedMaster:
		return t.IsMaster && t.IsWorker
	case onStackedEtcdMaster:
		return t.RunsEtcd
	default:
		return false
	}
}

// Path 返回文件在 PKI 目录中的路径。
func (s Store) Path(paths constants.Paths, name string) string {
	if s == storeEtcdPKI {
		return paths.EtcdCertPath(name)
	}
	return paths.CertPath(name)
}

// FileKey 返回证书包中的规范键（相对 /etc/kubernetes）。
func (s Store) FileKey(name string) string {
	return string(s) + "/" + name
}

// Paths 返回叶子证书/私钥路径。
func (l Leaf) Paths(paths constants.Paths) (cert, key string) {
	return l.Store.Path(paths, l.CertFile), l.Store.Path(paths, l.KeyFile)
}

// SubjectFor 返回节点对应的 CN/O。
func (l Leaf) SubjectFor(nodeName string) (string, []string) { return l.Subject.For(nodeName) }

// CertConfig 返回该叶子证书的基础 CertConfig（SAN 由调用方补充）。
func (l Leaf) CertConfig(nodeName string, validity time.Duration) CertConfig {
	cn, orgs := l.SubjectFor(nodeName)
	return CertConfig{
		CommonName:    cn,
		Organizations: orgs,
		Usages:        append([]x509.ExtKeyUsage(nil), l.Usages...),
		Validity:      validity,
	}
}

// Authority 是一个证书颁发机构的唯一声明。
type Authority struct {
	ID       CAID
	CertFile string
	KeyFile  string
	Store    Store
	Ship     *ShipSpec
}

// Paths 返回 CA 证书/私钥路径。
func (a Authority) Paths(paths constants.Paths) (cert, key string) {
	return a.Store.Path(paths, a.CertFile), a.Store.Path(paths, a.KeyFile)
}

// CN 是创建 CA 时使用的名称（也是 Report 中的 key）。
func (a Authority) CN() string { return string(a.ID) }

// Catalogue 是证书身份的唯一表。
type Catalogue struct {
	Authorities []Authority
	Leaves      []Leaf
}

// 文件权限：证书 0644、私钥 0600。
const (
	CertFileMode fs.FileMode = 0o644
	KeyFileMode  fs.FileMode = 0o600
)

// DefaultCatalogue 是 kphase 的证书身份表。
var DefaultCatalogue = Catalogue{
	Authorities: []Authority{
		{ID: CAKubernetes, CertFile: constants.CACertName, KeyFile: constants.CAKeyName, Store: storePKI, Ship: &ShipSpec{Required: true}},
		{ID: CAFrontProxy, CertFile: constants.FrontProxyCACertName, KeyFile: constants.FrontProxyCAKeyName, Store: storePKI, Ship: &ShipSpec{Required: true}},
		{ID: CAEtcd, CertFile: constants.CACertName, KeyFile: constants.CAKeyName, Store: storeEtcdPKI, Ship: &ShipSpec{Conditional: true}},
	},
	Leaves: []Leaf{
		{ID: CertAPIServer, CertFile: constants.APIServerCertName, KeyFile: constants.APIServerKeyName, Store: storePKI, CA: CAKubernetes, Usages: UsageServer, Subject: Subject{CommonName: constants.APIServerCertCN}, Placement: onNode, Restart: []string{constants.ComponentAPIServer}},
		{ID: CertAPIServerKubeletClient, CertFile: constants.APIServerKubeletClientCertName, KeyFile: constants.APIServerKubeletClientKeyName, Store: storePKI, CA: CAKubernetes, Usages: UsageClient, Subject: Subject{CommonName: constants.UserAPIServerKubeletClient, Organizations: []string{"system:kubelet-api-admin"}}, Placement: onNode, Restart: []string{constants.ComponentAPIServer}},
		{ID: CertAPIServerEtcdClient, CertFile: constants.APIServerEtcdClientCertName, KeyFile: constants.APIServerEtcdClientKeyName, Store: storePKI, CA: CAEtcd, Usages: UsageClient, Subject: Subject{CommonName: "kube-apiserver-etcd-client"}, Placement: onStackedEtcdMaster, Restart: []string{constants.ComponentAPIServer}},
		{ID: CertFrontProxyClient, CertFile: constants.FrontProxyClientCertName, KeyFile: constants.FrontProxyClientKeyName, Store: storePKI, CA: CAFrontProxy, Usages: UsageClient, Subject: Subject{CommonName: "front-proxy-client"}, Placement: onNode, Restart: []string{constants.ComponentAPIServer}},
		{ID: CertControllerManager, CertFile: constants.ControllerManagerClientCertName, KeyFile: constants.ControllerManagerClientKeyName, Store: storePKI, CA: CAKubernetes, Usages: UsageClient, Subject: Subject{CommonName: constants.UserControllerManager}, Placement: onMaster, Restart: []string{constants.ComponentControllerManager}, KubeconfigFile: constants.ControllerManagerKubeconfigName},
		{ID: CertScheduler, CertFile: constants.SchedulerClientCertName, KeyFile: constants.SchedulerClientKeyName, Store: storePKI, CA: CAKubernetes, Usages: UsageClient, Subject: Subject{CommonName: constants.UserScheduler}, Placement: onMaster, Restart: []string{constants.ComponentScheduler}, KubeconfigFile: constants.SchedulerKubeconfigName},
		{ID: CertAdmin, CertFile: constants.AdminClientCertName, KeyFile: constants.AdminClientKeyName, Store: storePKI, CA: CAKubernetes, Usages: UsageClient, Subject: Subject{CommonName: constants.UserAdmin, Organizations: []string{constants.GroupClusterAdmins}}, Placement: onMaster, KubeconfigFile: constants.AdminKubeconfigName},
		{ID: CertSuperAdmin, CertFile: constants.SuperAdminClientCertName, KeyFile: constants.SuperAdminClientKeyName, Store: storePKI, CA: CAKubernetes, Usages: UsageClient, Subject: Subject{CommonName: constants.UserSuperAdmin, Organizations: []string{constants.GroupSystemMasters}}, Placement: onMaster, KubeconfigFile: constants.SuperAdminKubeconfigName},
		{ID: CertKubeVIP, CertFile: constants.KubeVIPClientCertName, KeyFile: constants.KubeVIPClientKeyName, Store: storePKI, CA: CAKubernetes, Usages: UsageClient, Subject: Subject{CommonName: constants.UserKubeVIP, Organizations: []string{constants.GroupKubeVIP}}, Placement: onKubeVIPMaster, Restart: []string{constants.ComponentKubeVIP}, KubeconfigFile: constants.KubeVIPKubeconfigName},
		{ID: CertKubeletClient, CertFile: constants.KubeletClientCertName, KeyFile: constants.KubeletClientKeyName, Store: storePKI, CA: CAKubernetes, Usages: UsageClient, Subject: Subject{CommonName: "system:node:", FromNodeName: true, Organizations: []string{constants.GroupSystemNodes}}, Placement: onMixedMaster, Restart: []string{constants.ComponentKubelet}, KubeconfigFile: constants.KubeletKubeconfigName},
		{ID: CertEtcdServer, CertFile: constants.EtcdServerCertName, KeyFile: constants.EtcdServerKeyName, Store: storeEtcdPKI, CA: CAEtcd, Usages: UsageServerClient, Subject: Subject{FromNodeName: true}, Placement: onStackedEtcdMaster, Restart: []string{constants.ComponentEtcd}},
		{ID: CertEtcdPeer, CertFile: constants.EtcdPeerCertName, KeyFile: constants.EtcdPeerKeyName, Store: storeEtcdPKI, CA: CAEtcd, Usages: UsageServerClient, Subject: Subject{FromNodeName: true}, Placement: onStackedEtcdMaster, Restart: []string{constants.ComponentEtcd}},
		{ID: CertEtcdKphaseClient, CertFile: constants.EtcdKphaseClientCertName, KeyFile: constants.EtcdKphaseClientKeyName, Store: storeEtcdPKI, CA: CAEtcd, Usages: UsageClient, Subject: Subject{CommonName: constants.UserEtcdClient}, Placement: onStackedEtcdMaster, Ship: &ShipSpec{Optional: true}},
	},
}

// FindLeaf 按 ID、证书文件名或去掉 .crt 的名字查找叶子证书。
func (c Catalogue) FindLeaf(name string) (Leaf, bool) {
	for _, l := range c.Leaves {
		if string(l.ID) == name || l.CertFile == name || strings.TrimSuffix(l.CertFile, ".crt") == name {
			return l, true
		}
	}
	return Leaf{}, false
}

// Authority 按 ID 查找 CA。
func (c Catalogue) Authority(id CAID) (Authority, bool) {
	for _, a := range c.Authorities {
		if a.ID == id {
			return a, true
		}
	}
	return Authority{}, false
}

// MustAuthority 按 ID 查找 CA；不存在时 panic。
func (c Catalogue) MustAuthority(id CAID) Authority {
	a, ok := c.Authority(id)
	if !ok {
		panic("pki: catalogue is missing CA " + string(id))
	}
	return a
}

// AllLeaves 返回全部叶子证书（用于续期扫描）。
func (c Catalogue) AllLeaves() []Leaf { return append([]Leaf(nil), c.Leaves...) }

// CertsLeaves 返回 certs phase 负责、且适用于目标节点的叶子证书。
func (c Catalogue) CertsLeaves(t Target) []Leaf {
	var out []Leaf
	for _, l := range c.Leaves {
		if l.Kubeconfig() || !l.Applies(t) {
			continue
		}
		out = append(out, l)
	}
	return out
}

// KubeconfigLeaves 返回 kubeconfig phase 在目标节点上负责的叶子证书。
func (c Catalogue) KubeconfigLeaves(t Target) []Leaf {
	var out []Leaf
	for _, l := range c.Leaves {
		if l.Kubeconfig() && l.Applies(t) {
			out = append(out, l)
		}
	}
	return out
}

// ShippedFile 是进入 master join 证书包的一个文件。
// Key 已经包含文件名（相对 /etc/kubernetes），不再单独携带 Name。
type ShippedFile struct {
	Key         string
	Mode        fs.FileMode
	Required    bool
	Optional    bool
	Conditional bool
}

// ShippedFiles 返回 join 证书包中的证书文件集合（不含 SA/encryption）。
func (c Catalogue) ShippedFiles() []ShippedFile {
	var out []ShippedFile
	add := func(ship *ShipSpec, store Store, certFile, keyFile string) {
		if ship == nil {
			return
		}
		out = append(out,
			ShippedFile{Key: store.FileKey(certFile), Mode: CertFileMode, Required: ship.Required, Optional: ship.Optional, Conditional: ship.Conditional},
			ShippedFile{Key: store.FileKey(keyFile), Mode: KeyFileMode, Required: ship.Required, Optional: ship.Optional, Conditional: ship.Conditional},
		)
	}
	for _, a := range c.Authorities {
		add(a.Ship, a.Store, a.CertFile, a.KeyFile)
	}
	for _, l := range c.Leaves {
		add(l.Ship, l.Store, l.CertFile, l.KeyFile)
	}
	return out
}

// WriteCertAndKey 原子地写入一张证书及其私钥。
// 证书 0644、私钥 0600；两个文件先全部写成临时文件再依次 rename，任何一步
// 失败都不会触碰目标文件，因此不会出现"新证书 + 旧私钥"的半对状态。
// cert 为 nil（或没有 DER 内容）时直接拒绝，避免写出 0 字节的 .crt。
func WriteCertAndKey(certPath, keyPath string, cert *x509.Certificate, key crypto.Signer) error {
	if cert == nil || len(cert.Raw) == 0 {
		return fmt.Errorf("certificate is empty; refusing to write %s", certPath)
	}
	return writeCertsAndKey(certPath, keyPath, []*x509.Certificate{cert}, key)
}

// writeCertsAndKey 把一条证书链（或单张证书）与私钥作为一个单元落盘：
// WriteCertAndKey 与 CA.WriteToDisk 的共同实现，差异只在证书 PEM 是单张还是链。
func writeCertsAndKey(certPath, keyPath string, chain []*x509.Certificate, key crypto.Signer) error {
	if len(chain) == 0 {
		return fmt.Errorf("certificate is empty; refusing to write %s", certPath)
	}
	var certPEM []byte
	for _, cert := range chain {
		if cert == nil || len(cert.Raw) == 0 {
			return fmt.Errorf("certificate is empty; refusing to write %s", certPath)
		}
		certPEM = append(certPEM, EncodeCertPEM(cert)...)
	}
	// 先在内存里编码完两段 PEM 再落盘：私钥编码失败时什么都不会写。
	keyPEM, err := encodeKeyPEM(key)
	if err != nil {
		return err
	}
	if err := ensurePrivateDir(certPath); err != nil {
		return err
	}
	return fsutil.WriteFilesAtomic(map[string]fsutil.FileContent{
		certPath: {Data: certPEM, Mode: CertFileMode},
		keyPath:  {Data: keyPEM, Mode: KeyFileMode},
	})
}
