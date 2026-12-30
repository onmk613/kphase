package config

import (
	"strings"
	"testing"
)

// wantFieldError 断言校验失败且至少一条错误指向 given 字段路径。
func wantFieldError(t *testing.T, c *Cluster, field string) {
	t.Helper()
	res := Validate(c)
	if res.OK() {
		t.Fatalf("%s 的非法值必须被拒绝", field)
	}
	for _, e := range res.Errors {
		if e.Field == field {
			return
		}
	}
	t.Fatalf("错误应指向 %s，实际: %v", field, res.Err())
}

func TestValidateRegistryMirrorsRejectPaths(t *testing.T) {
	for _, mirror := range []string{
		"https://mirror.example.com/v2", // 带路径
		"https://mirror.example.com/",   // 尾部斜杠
		"mirror.example.com",            // 缺 scheme
		"https://user:pw@mirror.example.com",
		" https://mirror.example.com",
		"https://mirror.example.com:99999",
		"",
	} {
		c := DefaultCluster()
		c.Worker.Runtime.Containerd.Registries.Mirrors = map[string][]string{"docker.io": {mirror}}
		wantFieldError(t, c, "worker.runtime.containerd.registries.mirrors[docker.io][0]")
	}
	c := DefaultCluster()
	c.Worker.Runtime.Containerd.Registries.Mirrors = map[string][]string{"docker.io": {"https://mirror.example.com", "http://mirror.internal:5000"}}
	if res := Validate(c); !res.OK() {
		t.Fatalf("合法 mirror 被拒绝: %v", res.Err())
	}
}

func TestValidateKernelModulesRejectOptions(t *testing.T) {
	c := DefaultCluster()
	c.Node.KernelModules = append(c.Node.KernelModules, "-r")
	wantFieldError(t, c, "node.kernelModules[0]")
	c = DefaultCluster()
	c.Node.KernelModules = []string{"overlay", "br_netfilter"}
	if res := Validate(c); !res.OK() {
		t.Fatalf("合法 kernelModules 被拒绝: %v", res.Err())
	}
}

func TestValidateKubeProxySchedulerEnum(t *testing.T) {
	for _, s := range []string{"wlc", "RR", "round-robin"} {
		c := DefaultCluster()
		c.Cluster.Network.KubeProxy.Scheduler = s
		wantFieldError(t, c, "cluster.network.kubeProxy.scheduler")
	}
	for _, s := range KubeProxySchedulers {
		c := DefaultCluster()
		c.Cluster.Network.KubeProxy.Scheduler = s
		if res := Validate(c); !res.OK() {
			t.Errorf("scheduler=%s 应通过: %v", s, res.Err())
		}
	}
}

func TestValidateKubeRouterMTUAndASN(t *testing.T) {
	for _, mtu := range []int{-1, 1, 575, 65537} {
		c := DefaultCluster()
		c.Cluster.Network.KubeRouter.MTU = mtu
		wantFieldError(t, c, "cluster.network.kubeRouter.mtu")
	}
	for _, mtu := range []int{0, 576, 1500, 65536} {
		c := DefaultCluster()
		c.Cluster.Network.KubeRouter.MTU = mtu
		if res := Validate(c); !res.OK() {
			t.Errorf("mtu=%d 应通过: %v", mtu, res.Err())
		}
	}
	for _, asn := range []int64{0, -1, 4294967296} {
		c := DefaultCluster()
		c.Cluster.Network.KubeRouter.ClusterASN = new(asn)
		wantFieldError(t, c, "cluster.network.kubeRouter.clusterAsn")
	}
	for _, asn := range []int64{1, 64512, 4294967295} {
		c := DefaultCluster()
		c.Cluster.Network.KubeRouter.ClusterASN = new(asn)
		if res := Validate(c); !res.OK() {
			t.Errorf("clusterAsn=%d 应通过: %v", asn, res.Err())
		}
	}
}

func TestValidateHostAddressesRejectUnusableAddresses(t *testing.T) {
	for _, addr := range []string{"0.0.0.0", "127.0.0.1", "224.0.0.1", "239.255.255.255"} {
		c := DefaultCluster()
		c.Cluster.Hosts[0].Address = addr
		c.Cluster.Hosts[0].MatchAddresses = nil
		wantFieldError(t, c, "cluster.hosts[0].address")
		// matchAddresses 里的同类值也必须拒绝，且错误定位到 matchAddresses 而不是 address。
		c = DefaultCluster()
		c.Cluster.Hosts[0].MatchAddresses = []string{addr}
		wantFieldError(t, c, "cluster.hosts[0].matchAddresses[0]")
	}
	// address 为空时 matchAddresses[0] 不能被误报成 address。
	c := DefaultCluster()
	c.Cluster.Hosts[0].Address = ""
	c.Cluster.Hosts[0].MatchAddresses = []string{"10.0.0.5"}
	res := Validate(c)
	if res.OK() {
		t.Fatal("空 address 必须被拒绝")
	}
	for _, e := range res.Errors {
		if e.Field == "cluster.hosts[0].matchAddresses[0]" {
			t.Fatalf("合法 matchAddresses 不应报错: %v", res.Errors)
		}
	}
}

func TestValidateHostLabelsAndTaints(t *testing.T) {
	c := DefaultCluster()
	c.Cluster.Hosts[0].Labels = map[string]string{"Bad Key": "v"}
	wantFieldError(t, c, `cluster.hosts[0].labels[Bad Key]`)
	c = DefaultCluster()
	c.Cluster.Hosts[0].Labels = map[string]string{"zone": strings.Repeat("x", 64)}
	wantFieldError(t, c, `cluster.hosts[0].labels[zone]`)
	// kubernetes.io/ 与 node-role.kubernetes.io/ 前缀：合法但给出 warning。
	c = DefaultCluster()
	c.Cluster.Hosts[0].Labels = map[string]string{"kubernetes.io/hostname": "m1", "node-role.kubernetes.io/control-plane": "", "topology.kubernetes.io/zone": "az1"}
	res := Validate(c)
	if !res.OK() {
		t.Fatalf("合法 label 被拒绝: %v", res.Err())
	}
	warns := strings.Join(res.Warnings, "\n")
	if !strings.Contains(warns, "kubernetes.io/hostname") || !strings.Contains(warns, "node-role.kubernetes.io/control-plane") {
		t.Fatalf("保留前缀的 label 应给出 warning，实际: %v", res.Warnings)
	}
	if strings.Contains(warns, "topology.kubernetes.io/zone") {
		t.Fatalf("非保留前缀不应告警: %v", res.Warnings)
	}

	for _, taint := range []string{"bad key=v:NoSchedule", "k/" + strings.Repeat("v", 70) + ":NoExecute"} {
		c = DefaultCluster()
		c.Cluster.Hosts[0].Taints = []string{taint}
		wantFieldError(t, c, "cluster.hosts[0].taints[0]")
	}
	c = DefaultCluster()
	c.Cluster.Hosts[0].Taints = []string{"dedicated=infra:NoSchedule", "node.kubernetes.io/unreachable:NoExecute"}
	if res := Validate(c); !res.OK() {
		t.Fatalf("合法 taint 被拒绝: %v", res.Err())
	}
}

func externalEtcdCluster() *Cluster {
	c := DefaultCluster()
	c.ControlPlane.Etcd.External = ExternalEtcdSpec{
		Endpoints: []string{"https://10.0.0.31:2379"},
		CAFile:    "/usr/local/kphase/etcd-ca.crt",
		CertFile:  "/usr/local/kphase/etcd-client.crt",
		KeyFile:   "/usr/local/kphase/etcd-client.key",
	}
	return c
}

func TestValidateExternalEtcdStrict(t *testing.T) {
	for _, ep := range []string{
		" https://10.0.0.31:2379",        // 首尾空白
		"https://10.0.0.31:2379/etcd",    // 路径
		"https://user:pw@10.0.0.31:2379", // userinfo
		"https://10.0.0.31:2379?x=1",     // 查询串
		"https://10.0.0.31:2379#frag",    // fragment
		"ftp://10.0.0.31:2379",           // scheme
		"https://10.0.0.31:99999",        // 端口
	} {
		c := externalEtcdCluster()
		c.ControlPlane.Etcd.External.Endpoints = []string{ep}
		wantFieldError(t, c, "controlPlane.etcd.external.endpoints[0]")
	}
	for _, f := range []struct{ field, value string }{
		{"caFile", "etcd-ca.crt"},
		{"certFile", "relative/client.crt"},
		{"keyFile", "/etc/pki/my key.key"},
	} {
		c := externalEtcdCluster()
		switch f.field {
		case "caFile":
			c.ControlPlane.Etcd.External.CAFile = f.value
		case "certFile":
			c.ControlPlane.Etcd.External.CertFile = f.value
		case "keyFile":
			c.ControlPlane.Etcd.External.KeyFile = f.value
		}
		wantFieldError(t, c, "controlPlane.etcd.external."+f.field)
	}
	if res := Validate(externalEtcdCluster()); !res.OK() {
		t.Fatalf("合法 external etcd 被拒绝: %v", res.Err())
	}
	// http 端点仍然允许（外部 etcd 可能跑在可信网络里）。
	c := externalEtcdCluster()
	c.ControlPlane.Etcd.External.Endpoints = []string{"http://10.0.0.31:2379", "https://etcd.example.com", "https://10.0.0.32:2379/"}
	if res := Validate(c); !res.OK() {
		t.Fatalf("合法 external etcd endpoints 被拒绝: %v", res.Err())
	}
}

func TestValidateExternalCAPaths(t *testing.T) {
	c := DefaultCluster()
	c.ControlPlane.PKI.ExternalCA = ExternalCASpec{CertFile: "ca.crt", KeyFile: "/pki/ca.key"}
	wantFieldError(t, c, "controlPlane.pki.externalCA.certFile")
	c = DefaultCluster()
	c.ControlPlane.PKI.ExternalFrontProxyCA = ExternalCASpec{CertFile: "/pki/front-proxy-ca.crt", KeyFile: "/pki/my key.key"}
	wantFieldError(t, c, "controlPlane.pki.externalFrontProxyCA.keyFile")
}

func TestValidateExtraArgsRejectsEmptyValues(t *testing.T) {
	c := DefaultCluster()
	c.ControlPlane.APIServer.ExtraArgs = map[string]string{"profiling": ""}
	wantFieldError(t, c, "controlPlane.apiServer.extraArgs[profiling]")
	c = DefaultCluster()
	c.Worker.Kubelet.ExtraArgs = map[string]string{"v": ""}
	wantFieldError(t, c, "worker.kubelet.extraArgs[v]")
	c = DefaultCluster()
	c.ControlPlane.APIServer.ExtraArgs = map[string]string{"profiling": "false"}
	if res := Validate(c); !res.OK() {
		t.Fatalf("非空 extraArgs 被拒绝: %v", res.Err())
	}
}

// TestValidateExtraArgsRejectsUnicodeWhitespace 固定 P1-10：渲染阶段用
// strings.Fields（Unicode 空白）切 argv，校验也必须拒绝同样的字符，否则
// NBSP/U+2028 等可以把一个值拆成额外 flag，绕过保留 flag 的检查。
func TestValidateExtraArgsRejectsUnicodeWhitespace(t *testing.T) {
	for _, ws := range []string{"\u00a0", "\u2003", "\u2028", "\u3000", "\v", "\f"} {
		c := DefaultCluster()
		c.ControlPlane.APIServer.ExtraArgs = map[string]string{
			"kubelet-preferred-address-types": "InternalIP" + ws + "--authorization-mode=AlwaysAllow",
		}
		res := Validate(c)
		found := false
		for _, e := range res.Errors {
			if e.Field == "controlPlane.apiServer.extraArgs[kubelet-preferred-address-types]" &&
				strings.Contains(e.Detail, "Unicode whitespace") {
				found = true
			}
		}
		if !found {
			t.Fatalf("U+%04X extraArgs 值必须被拒绝，实际: %v", []rune(ws)[0], res.Err())
		}
	}
}

// TestAnonymousAuthCanBeSetViaExtraArgs：anonymous-auth 走上游默认值，
// 不再作为保留项；需要关闭匿名访问时由运维通过 extraArgs 显式设置。
func TestAnonymousAuthCanBeSetViaExtraArgs(t *testing.T) {
	c := DefaultCluster()
	c.ControlPlane.APIServer.ExtraArgs = map[string]string{"anonymous-auth": "false"}
	if res := Validate(c); !res.OK() {
		t.Fatalf("anonymous-auth 应允许通过 extraArgs 设置: %v", res.Err())
	}
}

func TestReservedExtraArgsAndConfigPatch(t *testing.T) {
	for _, flag := range []string{
		"disable-admission-plugins", "requestheader-allowed-names",
		"requestheader-extra-headers-prefix", "requestheader-group-headers",
		"requestheader-username-headers", "kubelet-certificate-authority", "bind-address",
	} {
		c := DefaultCluster()
		c.ControlPlane.APIServer.ExtraArgs = map[string]string{flag: "x"}
		wantFieldError(t, c, "controlPlane.apiServer.extraArgs["+flag+"]")
	}
	for _, key := range []string{"authentication", "authorization", "serverTLSBootstrap", "staticPodURL", "port", "readOnlyPort", "healthzPort", "healthzBindAddress"} {
		c := DefaultCluster()
		c.Worker.Kubelet.ConfigPatch = map[string]any{key: true}
		wantFieldError(t, c, "worker.kubelet.configPatch["+key+"]")
	}
	for _, patch := range []string{
		"version = 3\n",
		"root = \"/data/containerd\"\n",
		"[plugins.\"io.containerd.grpc.v1.cri\"]\nsandbox_image = \"registry.k8s.io/pause:3.9\"\n",
		"[plugins.\"io.containerd.grpc.v1.cri\".containerd.runtimes.runc.options]\nSystemdCgroup = false\n",
	} {
		c := DefaultCluster()
		c.Worker.Runtime.Containerd.ConfigPatch = patch
		res := Validate(c)
		if res.OK() {
			t.Fatalf("containerd configPatch %q 里的保留键必须被拒绝", patch)
		}
		if !strings.HasPrefix(res.Errors[0].Field, "worker.runtime.containerd.configPatch") {
			t.Fatalf("错误应指向 worker.runtime.containerd.configPatch，实际: %v", res.Err())
		}
	}
	// 不在保留清单内的键仍允许。
	c := DefaultCluster()
	c.Worker.Kubelet.ConfigPatch = map[string]any{"maxPods": 120}
	c.Worker.Runtime.Containerd.ConfigPatch = "[plugins.\"io.containerd.grpc.v1.cri\".containerd]\ndefault_runtime_name = \"runc\"\n"
	if res := Validate(c); !res.OK() {
		t.Fatalf("合法 configPatch 被拒绝: %v", res.Err())
	}
}

func TestValidateDataDirUsesSafePathRules(t *testing.T) {
	for _, dir := range []string{"/etc", "/var/lib", "/", "/data", "/var/lib/../etcd", "/var/lib/etcd/", "/var/lib//etcd", "relative/etcd"} {
		c := DefaultCluster()
		c.ControlPlane.Etcd.Local.DataDir = dir
		wantFieldError(t, c, "controlPlane.etcd.local.dataDir")
		c = DefaultCluster()
		c.Worker.Kubelet.RootDir = dir
		wantFieldError(t, c, "worker.kubelet.rootDir")
		c = DefaultCluster()
		c.Worker.Runtime.Containerd.Root = dir
		wantFieldError(t, c, "worker.runtime.containerd.root")
	}
	for _, dir := range []string{"/var/lib/etcd", "/data/kubelet", "/var/lib/containerd"} {
		c := DefaultCluster()
		c.ControlPlane.Etcd.Local.DataDir = dir
		c.Worker.Kubelet.RootDir = dir
		c.Worker.Runtime.Containerd.Root = dir
		if res := Validate(c); !res.OK() {
			t.Errorf("dataDir %s 应通过: %v", dir, res.Err())
		}
	}
}

func TestValidateCoreDNSEntries(t *testing.T) {
	for _, entry := range []string{"", "  ", "8.8.8.8 ", "8.8.8.8 8.8.4.4", "8.8.8.8\n", "/etc/resolv.conf # comment", "{ /etc/resolv.conf }"} {
		c := DefaultCluster()
		c.Addons.CoreDNS.Upstream = []string{entry}
		wantFieldError(t, c, "addons.coredns.upstream[0]")
	}
	for _, entry := range []string{"", "  ", "10.0.0.5 host {", "10.0.0.5\talias", "10.0.0.5 #host", "10.0.0.5 registry.local "} {
		c := DefaultCluster()
		c.Addons.CoreDNS.Hosts = []string{entry}
		wantFieldError(t, c, "addons.coredns.hosts[0]")
	}
	c := DefaultCluster()
	c.Addons.CoreDNS.Upstream = []string{"/etc/resolv.conf", "10.96.0.53"}
	c.Addons.CoreDNS.Hosts = []string{"10.0.0.50 registry.local registry"}
	if res := Validate(c); !res.OK() {
		t.Fatalf("合法 CoreDNS upstream/hosts 被拒绝: %v", res.Err())
	}
}

func TestValidationErrorOrderIsDeterministic(t *testing.T) {
	c := DefaultCluster()
	c.Cluster.Hosts[0].Labels = map[string]string{"z-bad key": "v", "a-bad key": "v"}
	c.Worker.Kubelet.ConfigPatch = map[string]any{"zzz-port": 1, "aaa-authentication": true}
	c.Node.Sysctls = map[string]string{"bad key": "1", "another bad": "2"}
	var first []string
	for i := range 5 {
		res := Validate(c)
		var fields []string
		for _, e := range res.Errors {
			fields = append(fields, e.Field)
		}
		if i == 0 {
			first = fields
			continue
		}
		if strings.Join(fields, "|") != strings.Join(first, "|") {
			t.Fatalf("错误顺序不确定：\n%v\n%v", first, fields)
		}
	}
}
