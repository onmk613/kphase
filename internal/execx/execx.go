package execx

import "context"

// Runner 执行一条宿主机命令并返回合并输出。
type Runner interface {
	Run(ctx context.Context, name string, args ...string) ([]byte, error)
}

// Default 返回当前平台的生产执行器。
func Default() Runner { return platformRunner{} }
