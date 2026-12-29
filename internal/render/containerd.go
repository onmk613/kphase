package render

import (
	"bytes"
	"encoding/base64"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/pelletier/go-toml/v2"

	clusterconfig "github.com/onmk613/kphase/internal/config"
	"github.com/onmk613/kphase/internal/constants"
)

const (
	containerdConfigPath = "/etc/containerd/config.toml"
	containerdCertsDir   = "/etc/containerd/certs.d"
)

// RenderContainerdConfig 渲染本机节点的 containerd 配置。
// 自定义层级：字段 → configPatch；patch 覆盖结构化字段。
// 这里刻意不用 template 生成整份 config.toml：containerd 的配置项极多，
// 用结构化 TOML 生成 + patch 合并，保证不同 containerd 版本忽略未知键时不会整体失效。
func RenderContainerdConfig(c *Context) ([]byte, error) {
	if c == nil || c.Cluster == nil {
		return nil, fmt.Errorf("render: missing cluster configuration")
	}
	spec := c.Cluster
	conf := spec.Worker.Runtime.Containerd

	root := conf.Root
	if root == "" {
		root = "/var/lib/containerd"
	}
	// 写成 containerd 1.x 的 schema（version = 2 + [plugins."io.containerd.grpc.v1.cri"]）。
	// containerd 2.x 仍接受 config version 2 并自动迁移到 version 3，因此这份配置
	// 对 1.x/2.x 都有效；但 2.x 的原生 schema 是 version = 3 + io.containerd.cri.v1.*，
	// 升级 containerd 大版本时必须重新核对本段是否仍被识别。
	// 1.x 上实测：写成 2.x 的顶层 `plugin_config` + `io.containerd.cri.v1.*` 会**整段
	// 静默忽略**——sandbox_image 退回内置 pause、SystemdCgroup 退回 false、
	// registry.config_path 失效，所以不要提前切成 2.x 写法。
	pause, err := sandboxImage(c)
	if err != nil {
		return nil, err
	}
	config := map[string]any{
		"version": 2,
		"root":    root,
		"state":   "/run/containerd",
		"plugins": map[string]any{
			"io.containerd.grpc.v1.cri": map[string]any{
				"sandbox_image": pause,
				// certs.d 会被热加载：镜像仓库配置变更不需要重启 containerd。
				"registry": map[string]any{"config_path": containerdCertsDir},
			},
		},
	}
	if systemdCgroup(conf) {
		// SystemdCgroup 必须先经过 cri 插件下的 runc 选项。
		cri := config["plugins"].(map[string]any)["io.containerd.grpc.v1.cri"].(map[string]any)
		cri["containerd"] = map[string]any{
			"runtimes": map[string]any{
				"runc": map[string]any{
					"runtime_type": "io.containerd.runc.v2",
					"options":      map[string]any{"SystemdCgroup": true},
				},
			},
		}
	}

	if patch := strings.TrimSpace(conf.ConfigPatch); patch != "" {
		var patched map[string]any
		if err := toml.Unmarshal([]byte(patch), &patched); err != nil {
			return nil, fmt.Errorf("failed to parse runtime.containerd.configPatch: %w", err)
		}
		mergeMaps(config, patched)
	}

	var buf bytes.Buffer
	enc := toml.NewEncoder(&buf)
	enc.SetIndentTables(true)
	if err := enc.Encode(config); err != nil {
		return nil, fmt.Errorf("failed to marshal containerd configuration: %w", err)
	}
	return buf.Bytes(), nil
}

// sandboxImage 返回该发行版的 pause 镜像。
// 必须走 Context.Image：它使用生效 BOM 里的按组件镜像覆盖，
// 否则私有仓库/离线环境里除 sandbox 外全部镜像都换了前缀，只有 pause 仍指向
// registry.k8s.io，导致所有 Pod 创建失败。
// BOM 缺 pause 时直接报错，不回退到上游默认值：离线物料里没有那个镜像，
// 回退只会把失败推迟到 Pod 起不来的时候。
func sandboxImage(c *Context) (string, error) {
	if c == nil {
		return "", fmt.Errorf("render: missing render context; cannot determine the pause image")
	}
	img, err := c.Image("pause")
	if err != nil {
		return "", fmt.Errorf("BOM is missing the pause image; cannot render containerd sandbox_image: %w", err)
	}
	return img, nil
}

func systemdCgroup(conf clusterconfig.ContainerdSpec) bool {
	if conf.SystemdCgroup == nil {
		return true
	}
	return *conf.SystemdCgroup
}

// RenderRegistryHosts 渲染 certs.d 下的 hosts.toml 文件（镜像仓库 mirror
// 以及各仓库的 TLS/认证配置）。返回 路径 → 内容。
//
// containerd 的 host 选择规则：按 hosts.toml 中 [host.*] 的出现顺序尝试，
// 全部失败后才用 server 兜底。因此 mirror 必须写在前面，上游只能作为
// “最后一个 host”或 server；把上游写成第一个 host 会让 mirror 永远不被使用。
func RenderRegistryHosts(c *Context) map[string][]byte {
	if c == nil || c.Cluster == nil {
		return nil
	}
	reg := c.Cluster.Worker.Runtime.Containerd.Registries
	out := map[string][]byte{}

	for _, host := range slices.Sorted(maps.Keys(reg.Mirrors)) {
		var b strings.Builder
		// server 是 TOML 根键，必须在任何 [host.*] 表之前写；写在表后面会被
		// 解析成 host 表里的键，根级 server 反而丢失。上游需要认证时不用
		// server，而是把上游写成最后一个 host（认证挂在它下面）。
		if _, needAuth := reg.Configs[host]; !needAuth {
			fmt.Fprintf(&b, "server = \"https://%s\"\n", host)
		}
		for _, mirror := range reg.Mirrors[host] {
			m := strings.TrimSuffix(strings.TrimSpace(mirror), "/")
			if m == "" {
				continue
			}
			fmt.Fprintf(&b, "\n[host.%q]\n", m)
			b.WriteString("  capabilities = [\"pull\", \"resolve\"]\n")
			if auth, ok := reg.Configs[hostKeyOf(m)]; ok {
				writeRegistryAuth(&b, m, auth)
			}
		}
		if auth, ok := reg.Configs[host]; ok {
			fmt.Fprintf(&b, "\n[host.%q]\n", "https://"+host)
			b.WriteString("  capabilities = [\"pull\", \"resolve\"]\n")
			writeRegistryAuth(&b, "https://"+host, auth)
		}
		out[ContainerdCertsDir(c)+"/"+host+"/hosts.toml"] = []byte(strings.TrimLeft(b.String(), "\n") + "\n")
	}

	// 只有 configs 没有 mirrors 的仓库也要生成文件，否则 CA / 认证配置无处生效。
	for _, host := range slices.Sorted(maps.Keys(reg.Configs)) {
		if _, ok := reg.Mirrors[host]; ok {
			continue
		}
		var b strings.Builder
		fmt.Fprintf(&b, "[host.%q]\n", "https://"+host)
		b.WriteString("  capabilities = [\"pull\", \"resolve\"]\n")
		writeRegistryAuth(&b, "https://"+host, reg.Configs[host])
		out[ContainerdCertsDir(c)+"/"+host+"/hosts.toml"] = []byte(b.String())
	}
	return out
}

// hostKeyOf 去掉 mirror URL 的 scheme，得到 configs map 的键。
func hostKeyOf(raw string) string {
	return strings.TrimPrefix(strings.TrimPrefix(raw, "https://"), "http://")
}

// writeRegistryAuth 把某个仓库端点的 TLS 与认证配置写进它自己的 host 表。
// hostURL 必须是 [host."..."] 里用的同一个 URL：containerd 要求 header 子表
// 挂在对应 host 之下（[host."<url>".header]），写错层级不会生效。
//
// 凭据以 Basic 认证头落盘（与 crictl/nerdctl 用 hosts.toml 的做法一致）；
// 因此 hosts.toml 必须是 0600 —— 见 builders.go 里 registry 文件的权限。
func writeRegistryAuth(b *strings.Builder, hostURL string, auth clusterconfig.RegistryAuthSpec) {
	if auth.CAFile != "" {
		fmt.Fprintf(b, "  ca = %q\n", auth.CAFile)
	}
	if auth.InsecureSkipVerify {
		b.WriteString("  skip_verify = true\n")
	}
	// 只写半对凭据是无意义的（containerd 会 401），校验阶段已经拒绝，
	// 这里再兜一层，避免把半对值写进文件。
	if auth.Username != "" && auth.Password != "" {
		cred := base64.StdEncoding.EncodeToString([]byte(auth.Username + ":" + auth.Password))
		fmt.Fprintf(b, "  [host.%q.header]\n", hostURL)
		fmt.Fprintf(b, "    authorization = %q\n", "Basic "+cred)
	}
}

// ContainerdConfigPathAt 返回给定 Paths 下 containerd 配置的位置。
func ContainerdConfigPathAt(paths constants.Paths) string {
	return paths.Resolve(containerdConfigPath)
}

// ContainerdCertsDir 是镜像仓库配置目录树。
// 只需要路径的调用方请用 ContainerdCertsDirAt。
func ContainerdCertsDir(c *Context) string {
	return ContainerdCertsDirAt(pathsOf(c))
}

// ContainerdCertsDirAt 返回给定 Paths 下的镜像仓库配置目录树。
func ContainerdCertsDirAt(paths constants.Paths) string {
	return paths.Resolve(containerdCertsDir)
}

// pathsOf 取 Context 的 Paths；nil Context 视为生产根（Root 为空）。
func pathsOf(c *Context) constants.Paths {
	if c == nil {
		return constants.Paths{}
	}
	return c.Paths
}
