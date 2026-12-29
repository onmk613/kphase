package etcdbackup

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	clusterconfig "github.com/onmk613/kphase/internal/config"
	"github.com/onmk613/kphase/internal/etcd"
	"github.com/onmk613/kphase/internal/jsonx"
)

// TestResolveLocalRejectsExternalEtcd：external etcd 不由 kphase 托管，必须在
// 解析身份时就被拒绝，并指向 etcdctl 自己的备份方式。
func TestResolveLocalRejectsExternalEtcd(t *testing.T) {
	dir := t.TempDir()
	paths := clusterConfigPaths(dir)
	yaml := `cluster:
  hosts:
    - {name: m1, address: 10.0.0.1, roles: [master]}
controlPlane:
  etcd:
    external:
      endpoints: [https://10.0.0.9:2379]
      caFile: /etc/kubernetes/pki/etcd/ca.crt
      certFile: /etc/kubernetes/pki/etcd/tls.crt
      keyFile: /etc/kubernetes/pki/etcd/tls.key
`
	cluster, err := clusterconfig.LoadCluster([]byte(yaml))
	if err != nil {
		t.Fatalf("解析 external 配置: %v", err)
	}
	_, err = ResolveLocal(cluster, paths)
	if !errors.Is(err, ErrExternalEtcd) {
		t.Fatalf("期望 ErrExternalEtcd，实际 %v", err)
	}
	for _, want := range []string{"external etcd", "etcdctl snapshot save"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("错误应包含 %q：%v", want, err)
		}
	}
}

// TestResolveLocalRequiresInstalledMaster：没有 node.yaml 的机器不是已安装的 master。
func TestResolveLocalRequiresInstalledMaster(t *testing.T) {
	dir := t.TempDir()
	paths := clusterConfigPaths(dir)
	cluster, err := clusterconfig.LoadCluster([]byte("cluster:\n  hosts:\n    - {name: m1, address: 10.0.0.1, roles: [master]}\n"))
	if err != nil {
		t.Fatal(err)
	}
	_, err = ResolveLocal(cluster, paths)
	if err == nil || !strings.Contains(err.Error(), "only an installed stacked etcd master") {
		t.Fatalf("缺少 node.yaml 应被拒绝，实际 %v", err)
	}
}

// TestResolveLocalRejectsWorker：cluster.yaml 里本机是 worker（没有 etcd 成员）时拒绝。
func TestResolveLocalRejectsWorker(t *testing.T) {
	dir := t.TempDir()
	yaml := `cluster:
  hosts:
    - {name: m1, address: 10.0.0.1, roles: [worker]}
    - {name: m2, address: 10.0.0.2, roles: [master]}
controlPlane:
  endpoint: "https://10.0.0.100:6443"
`
	cluster, err := clusterconfig.LoadCluster([]byte(yaml))
	if err != nil {
		t.Fatal(err)
	}
	node := &clusterconfig.NodeConfig{ClusterID: "cid-1", HostName: "m1", NodeName: "node-m1", Address: "10.0.0.1", Roles: []clusterconfig.Role{clusterconfig.RoleWorker}}
	if err := writeFileNode(dir, node); err != nil {
		t.Fatal(err)
	}
	_, err = ResolveLocal(cluster, clusterConfigPaths(dir))
	if err == nil || !strings.Contains(err.Error(), "is not a master") {
		t.Fatalf("worker 应被拒绝，实际 %v", err)
	}
}

// TestResolveLocalSingleMember：成员名、peer URL、--initial-cluster 与数据目录。
func TestResolveLocalSingleMember(t *testing.T) {
	f := newFixture(t, 1, "cid-1")
	l := f.local(t)
	if l.NodeName != "node-m1" {
		t.Errorf("成员名 = %q，期望 node.yaml 的 node-m1", l.NodeName)
	}
	if l.PeerURL != "https://10.0.0.1:2380" {
		t.Errorf("PeerURL = %q", l.PeerURL)
	}
	if got, want := l.InitialClusterString(), "node-m1=https://10.0.0.1:2380"; got != want {
		t.Errorf("InitialCluster = %q，期望 %q", got, want)
	}
	if l.DataDir != filepath.Join(f.dir, "var-lib-etcd") {
		t.Errorf("DataDir = %q", l.DataDir)
	}
	if l.ServiceName != etcd.ServiceName || l.MemberCount != 1 || l.ClusterID != "cid-1" {
		t.Errorf("Local = %+v", l)
	}
	cfg, err := l.ClientConfig()
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Endpoints) != 1 || cfg.Endpoints[0] != "https://127.0.0.1:2379" {
		t.Errorf("快照 endpoint = %v，期望只用 127.0.0.1", cfg.Endpoints)
	}
	if cfg.TLS.CertFile == "" || cfg.TLS.KeyFile == "" || cfg.TLS.CAFile == "" {
		t.Errorf("TLS 三件套应来自 Provider：%+v", cfg.TLS)
	}
}

// TestResolveLocalMultiMemberListsAllMasters：多成员时 --initial-cluster 必须列出全部 master。
func TestResolveLocalMultiMemberListsAllMasters(t *testing.T) {
	f := newFixture(t, 3, "cid-1")
	l := f.local(t)
	want := "node-m1=https://10.0.0.1:2380,m2=https://10.0.0.2:2380,m3=https://10.0.0.3:2380"
	if got := l.InitialClusterString(); got != want {
		t.Errorf("InitialCluster = %q，期望 %q", got, want)
	}
	if l.MemberCount != 3 {
		t.Errorf("MemberCount = %d", l.MemberCount)
	}
}

// TestCheckPKIReportsMissingFiles：缺证书时错误要列出全部缺失路径。
func TestCheckPKIReportsMissingFiles(t *testing.T) {
	dir := t.TempDir()
	ca := filepath.Join(dir, "ca.crt")
	if err := os.WriteFile(ca, []byte("ca"), 0o600); err != nil {
		t.Fatal(err)
	}
	files := etcd.TLSFiles{CAFile: ca, CertFile: filepath.Join(dir, "c.crt"), KeyFile: filepath.Join(dir, "c.key")}
	err := CheckPKI(files)
	if err == nil {
		t.Fatal("缺证书应报错")
	}
	for _, want := range []string{"c.crt", "c.key", "node repair"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("错误应包含 %q：%v", want, err)
		}
	}
	if strings.Contains(err.Error(), ca) {
		t.Errorf("存在的 %s 不应被列为缺失：%v", ca, err)
	}
}

// TestResolveEtcdUtlPrefersBinDirThenPath：优先物料目录，其次 PATH，都没有给出 bundle load 提示。
func TestResolveEtcdUtlPrefersBinDirThenPath(t *testing.T) {
	bin := t.TempDir()
	if _, err := ResolveEtcdUtl(bin); !errors.Is(err, ErrEtcdUtlNotFound) || !strings.Contains(err.Error(), "bundle load") {
		t.Fatalf("空目录应报 ErrEtcdUtlNotFound 并提示 bundle load，实际 %v", err)
	}
	p := filepath.Join(bin, EtcdUtlBinary)
	if err := os.WriteFile(p, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	got, err := ResolveEtcdUtl(bin)
	if err != nil || got != p {
		t.Fatalf("ResolveEtcdUtl = %q, %v，期望 %s", got, err, p)
	}
}

// TestEtcdUtlStatusParsesJSONAmongLogs：etcdutl 的 zap 日志与 JSON 混在同一输出里。
func TestEtcdUtlStatusParsesJSONAmongLogs(t *testing.T) {
	runner := newFakeRunner()
	runner.etcdutl(SnapshotStatus{Hash: 0xabc, Revision: 7, TotalKey: 3, TotalSize: 99, Version: "3.7.2"}, false)
	st, err := EtcdUtl{Path: "etcdutl", Runner: runner}.Status(context.Background(), "/x.db")
	if err != nil {
		t.Fatal(err)
	}
	if st.HashHex() != "abc" || st.Revision != 7 || st.TotalKey != 3 {
		t.Errorf("Status = %+v", st)
	}
	if !runner.contains("snapshot status /x.db -w json") {
		t.Errorf("应执行 etcdutl snapshot status /x.db -w json，实际 %v", runner.commands())
	}
}

// TestEtcdUtlVerifyTreatsUnknownCommandAsUnsupported：v3.7.2 的 etcdutl 没有 snapshot verify。
func TestEtcdUtlVerifyTreatsUnknownCommandAsUnsupported(t *testing.T) {
	runner := newFakeRunner()
	runner.etcdutl(SnapshotStatus{}, false)
	supported, err := EtcdUtl{Path: "etcdutl", Runner: runner}.Verify(context.Background(), "/x.db")
	if err != nil || supported {
		t.Fatalf("unknown command 应返回 supported=false, nil；实际 %v, %v", supported, err)
	}
	runner.etcdutl(SnapshotStatus{}, true)
	if supported, err = (EtcdUtl{Path: "etcdutl", Runner: runner}).Verify(context.Background(), "/x.db"); err != nil || !supported {
		t.Fatalf("支持时应返回 true, nil；实际 %v, %v", supported, err)
	}
}

// TestEtcdUtlRestorePassesMembershipFlags：--initial-cluster/--initial-advertise-peer-urls 必须显式传。
func TestEtcdUtlRestorePassesMembershipFlags(t *testing.T) {
	runner := newFakeRunner()
	runner.etcdutl(SnapshotStatus{}, false)
	err := EtcdUtl{Path: "etcdutl", Runner: runner}.Restore(context.Background(), RestoreArgs{
		File: "/x.db", DataDir: "/var/lib/etcd", Name: "m1", InitialCluster: "m1=https://a:2380", PeerURLs: "https://a:2380",
	})
	if err != nil {
		t.Fatal(err)
	}
	want := "snapshot restore /x.db --data-dir /var/lib/etcd --name m1 --initial-cluster m1=https://a:2380 --initial-advertise-peer-urls https://a:2380"
	if !runner.contains(want) {
		t.Errorf("etcdutl 参数 = %v，应包含 %q", runner.commands(), want)
	}
}

// TestMetaRoundTrip：meta 序列化后能原样读回，且字段名稳定（restore 依赖 clusterID）。
func TestMetaRoundTrip(t *testing.T) {
	m := &Meta{ClusterID: "cid", Release: "v1", NodeName: "n", MemberID: "beef", TakenAt: fixedTime(), KubernetesVersion: "v1.37.1",
		Snapshot: SnapshotDigest{Size: 10, SHA256: "sha256:ab", Hash: "abc", Revision: 3, TotalKey: 2}}
	data, err := MarshalMeta(m)
	if err != nil {
		t.Fatal(err)
	}
	var raw map[string]any
	if err := jsonx.Unmarshal(data, &raw); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"clusterID", "release", "nodeName", "memberID", "takenAt", "kubernetesVersion", "snapshot"} {
		if _, ok := raw[key]; !ok {
			t.Errorf("meta JSON 缺少字段 %s：%s", key, data)
		}
	}
	back, err := ParseMeta(data)
	if err != nil {
		t.Fatal(err)
	}
	if back.ClusterID != m.ClusterID || back.Snapshot.SHA256 != m.Snapshot.SHA256 || back.Snapshot.Revision != 3 {
		t.Errorf("ParseMeta = %+v", back)
	}
	// 未知字段被忽略：未来版本新增字段不应让旧二进制拒绝一份完好的快照。
	if _, err := ParseMeta([]byte(`{"clusterID":"x","futureField":1}`)); err != nil {
		t.Errorf("未知字段应被忽略：%v", err)
	}
	if _, err := ParseMeta([]byte("not json")); err == nil {
		t.Error("非法 JSON 应报错")
	}
}

// TestOSStoreWriteSnapshotIsAtomicAndPrivate：快照落盘 0600，meta 可读回，不存在时 ReadMeta 返回 nil。
func TestOSStoreWriteSnapshotIsAtomicAndPrivate(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "snap.db")
	store := NewOSStore()
	if store.Exists(file) {
		t.Fatal("文件尚不存在")
	}
	if err := store.WriteSnapshot(file, func(w io.Writer) error {
		_, err := w.Write([]byte("snapshot-bytes"))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(file)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Errorf("快照权限 = %o，期望 0600", info.Mode().Perm())
	}
	if size, _ := store.Size(file); size != int64(len("snapshot-bytes")) {
		t.Errorf("Size = %d", size)
	}
	if sum, _ := store.SHA256(file); !strings.HasPrefix(sum, "sha256:") {
		t.Errorf("SHA256 = %q", sum)
	}
	if meta, err := store.ReadMeta(file); meta != nil || err != nil {
		t.Errorf("没有 meta 时应返回 (nil, nil)，实际 %v, %v", meta, err)
	}
	m := &Meta{ClusterID: "cid", NodeName: "n", TakenAt: fixedTime()}
	if err := store.WriteMeta(file, m); err != nil {
		t.Fatal(err)
	}
	info, _ = os.Stat(MetaPath(file))
	if info.Mode().Perm() != 0o600 {
		t.Errorf("meta 权限 = %o，期望 0600", info.Mode().Perm())
	}
	back, err := store.ReadMeta(file)
	if err != nil || back.ClusterID != "cid" {
		t.Fatalf("ReadMeta = %v, %v", back, err)
	}
	// 失败路径不留临时文件。
	if err := store.WriteSnapshot(filepath.Join(dir, "other.db"), func(io.Writer) error { return errors.New("boom") }); err == nil {
		t.Fatal("write 失败应返回错误")
	}
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		if strings.Contains(e.Name(), "other") {
			t.Errorf("失败路径残留临时文件 %s", e.Name())
		}
	}
}
