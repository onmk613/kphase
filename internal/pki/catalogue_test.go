package pki

import (
	"reflect"
	"slices"
	"testing"

	"github.com/onmk613/kphase/internal/constants"
)

// TestCatalogueInvariants 固定证书表的结构不变量：唯一 ID/文件名、CA 存在、
// kubeconfig 与 certs phase 的归属不重叠。
func TestCatalogueInvariants(t *testing.T) {
	c := DefaultCatalogue
	if len(c.Authorities) != 3 {
		t.Fatalf("authorities = %d，期望 3", len(c.Authorities))
	}
	if len(c.Leaves) != 13 {
		t.Fatalf("leaves = %d，期望 13", len(c.Leaves))
	}
	ids := map[CertID]bool{}
	certFiles := map[string]bool{}
	keyFiles := map[string]bool{}
	for _, l := range c.Leaves {
		if ids[l.ID] {
			t.Errorf("重复 CertID %q", l.ID)
		}
		ids[l.ID] = true
		if l.CertFile == "" || l.KeyFile == "" {
			t.Errorf("%s 缺少文件名", l.ID)
		}
		if certFiles[l.CertFile] {
			t.Errorf("重复证书文件名 %q", l.CertFile)
		}
		certFiles[l.CertFile] = true
		if keyFiles[l.KeyFile] {
			t.Errorf("重复私钥文件名 %q", l.KeyFile)
		}
		keyFiles[l.KeyFile] = true
		if _, ok := c.Authority(l.CA); !ok {
			t.Errorf("%s 引用了不存在的 CA %q", l.ID, l.CA)
		}
		if len(l.Usages) == 0 {
			t.Errorf("%s 没有 EKU", l.ID)
		}
	}
	for _, a := range c.Authorities {
		if a.CertFile == "" || a.KeyFile == "" {
			t.Errorf("CA %s 缺少文件名", a.ID)
		}
	}
	if got := len(c.KubeconfigLeaves(Target{IsMaster: true, IsWorker: true, KubeVIP: true})); got != 6 {
		t.Fatalf("kubeconfig leaves = %d，期望 6", got)
	}
	if got := len(c.KubeconfigLeaves(Target{IsMaster: true, IsWorker: true})); got != 5 {
		t.Fatalf("未启用 kube-vip 时 kubeconfig leaves = %d，期望 5", got)
	}
}

// TestCataloguePlacement 固定各角色的证书集合。
func TestCataloguePlacement(t *testing.T) {
	cases := []struct {
		name string
		tg   Target
		want []CertID
	}{
		{"master", Target{IsMaster: true}, []CertID{CertAPIServer, CertAPIServerKubeletClient, CertFrontProxyClient}},
		{"mixed master", Target{IsMaster: true, IsWorker: true}, []CertID{CertAPIServer, CertAPIServerKubeletClient, CertFrontProxyClient}},
		{"worker", Target{IsWorker: true}, []CertID{CertAPIServer, CertAPIServerKubeletClient, CertFrontProxyClient}},
		{"etcd master", Target{IsMaster: true, RunsEtcd: true}, []CertID{CertAPIServer, CertAPIServerKubeletClient, CertAPIServerEtcdClient, CertFrontProxyClient, CertEtcdServer, CertEtcdPeer, CertEtcdKphaseClient}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var got []CertID
			for _, l := range DefaultCatalogue.CertsLeaves(tc.tg) {
				got = append(got, l.ID)
			}
			slices.Sort(got)
			slices.Sort(tc.want)
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("leaves = %v，期望 %v", got, tc.want)
			}
		})
	}
}

// TestLeafSubjects 固定动态 CN/O。
func TestLeafSubjects(t *testing.T) {
	cn, orgs := mustLeaf(t, CertKubeletClient).SubjectFor("m1")
	if cn != "system:node:m1" || !reflect.DeepEqual(orgs, []string{constants.GroupSystemNodes}) {
		t.Fatalf("kubelet subject = %q/%v", cn, orgs)
	}
}

func TestKubeVIPLeafPlacementAndRestart(t *testing.T) {
	leaf := mustLeaf(t, CertKubeVIP)
	if leaf.KubeconfigFile != constants.KubeVIPKubeconfigName || !slices.Contains(leaf.Restart, constants.ComponentKubeVIP) {
		t.Fatalf("kube-vip 叶子证书定义不正确: %+v", leaf)
	}
	cn, orgs := leaf.SubjectFor("m1")
	if cn != constants.UserKubeVIP || !reflect.DeepEqual(orgs, []string{constants.GroupKubeVIP}) {
		t.Fatalf("kube-vip subject = %q/%v", cn, orgs)
	}
	with := leafIDs(DefaultCatalogue.KubeconfigLeaves(Target{IsMaster: true, KubeVIP: true}))
	without := leafIDs(DefaultCatalogue.KubeconfigLeaves(Target{IsMaster: true}))
	if !slices.Contains(with, CertKubeVIP) || slices.Contains(without, CertKubeVIP) {
		t.Fatalf("kube-vip kubeconfig 只应在启用的 master 上出现: with=%v without=%v", with, without)
	}
}

func leafIDs(leaves []Leaf) []CertID {
	out := make([]CertID, 0, len(leaves))
	for _, l := range leaves {
		out = append(out, l.ID)
	}
	return out
}

// TestShippedFiles 固定 join 证书包的证书文件集合。
func TestShippedFiles(t *testing.T) {
	files := DefaultCatalogue.ShippedFiles()
	if len(files) != 8 {
		t.Fatalf("shipped cert files = %d，期望 8", len(files))
	}
	byKey := map[string]ShippedFile{}
	for _, f := range files {
		byKey[f.Key] = f
		if f.Mode != CertFileMode && f.Mode != KeyFileMode {
			t.Errorf("%s 权限 = %04o", f.Key, f.Mode)
		}
	}
	for _, key := range []string{
		"pki/ca.crt", "pki/ca.key", "pki/front-proxy-ca.crt", "pki/front-proxy-ca.key",
		"pki/etcd/ca.crt", "pki/etcd/ca.key",
		"pki/etcd/kphase-client.crt", "pki/etcd/kphase-client.key",
	} {
		if _, ok := byKey[key]; !ok {
			t.Errorf("缺少 %s", key)
		}
	}
	if _, ok := byKey["pki/apiserver-etcd-client.crt"]; ok {
		t.Error("apiserver-etcd-client 不应进入证书包文件表")
	}
	if f := byKey["pki/ca.crt"]; !f.Required || f.Optional {
		t.Errorf("ca.crt 应为 required: %+v", f)
	}
	if f := byKey["pki/etcd/ca.crt"]; f.Required || f.Optional || !f.Conditional {
		t.Errorf("etcd ca 应为 conditional: %+v", f)
	}
	if f := byKey["pki/etcd/kphase-client.crt"]; f.Required || !f.Optional {
		t.Errorf("kphase-client 应为 optional: %+v", f)
	}
}

// mustLeaf 按 ID 查找叶子证书；测试内缺失直接失败。
func mustLeaf(t *testing.T, id CertID) Leaf {
	t.Helper()
	for _, l := range DefaultCatalogue.Leaves {
		if l.ID == id {
			return l
		}
	}
	t.Fatalf("catalogue 缺少 %s", id)
	return Leaf{}
}
