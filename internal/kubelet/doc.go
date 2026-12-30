// Package kubelet 实现 kubelet 自身的领域逻辑：unit/配置文件的期望与检查、
// 节点注册与等待、TLS Bootstrap 和 serving CSR。
//
// 通用的宿主二进制安装（按 BOM/物料把二进制复制到 /usr/local/bin）属于
// internal/bininstall，不属于本包。
package kubelet
