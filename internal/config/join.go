package config

// JoinSecret 是 join 命令在内存中传递的凭证（不落盘，也不序列化为 YAML）。
// 它由 `kphase token create` 打印的 join 命令参数构造，含引导令牌；
// master 的还含 certificateKey。两者都不会以明文写入集群。
type JoinSecret struct {
	Role               Role
	Token              string
	CertificateKey     string
	CACertHashes       []string
	DiscoveryEndpoints []string
}
