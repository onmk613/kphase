package clusterops

import (
	"context"
	"fmt"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"

	clusterconfig "github.com/onmk613/kphase/internal/config"
	"github.com/onmk613/kphase/internal/constants"
	"github.com/onmk613/kphase/internal/discovery"
)

// ConfigDigests 是 master 发布在 kube-public/cluster-info 的配置摘要。
type ConfigDigests struct {
	Shared string
	Master string
}

// ReadConfigDigests 从集群读取发布值。调用者必须已经有可用的集群客户端。
func ReadConfigDigests(ctx context.Context, client kubernetes.Interface) (ConfigDigests, error) {
	cm, err := client.CoreV1().ConfigMaps(constants.KubePublicNamespace).
		Get(ctx, constants.ClusterInfoName, metav1.GetOptions{})
	if err != nil {
		return ConfigDigests{}, fmt.Errorf("failed to read %s/%s: %w", constants.KubePublicNamespace, constants.ClusterInfoName, err)
	}
	return ConfigDigests{
		Shared: cm.Data[discovery.SharedConfigDigestKey],
		Master: cm.Data[discovery.MasterConfigDigestKey],
	}, nil
}

// CompareConfigDigests 返回本地 cluster.yaml 与集群发布摘要的差异描述。
// 空 expected 表示该集群尚未发布相应摘要（老集群升级场景），调用者可决定
// 是提示升级还是忽略；这里返回空切片表示无法比较，不把缺失当成匹配。
func CompareConfigDigests(c *clusterconfig.Cluster, want ConfigDigests, isMaster bool) (messages []string, err error) {
	if c == nil {
		return nil, nil
	}
	shared, err := clusterconfig.SharedConfigDigest(c)
	if err != nil {
		return nil, err
	}
	if want.Shared != "" && shared != want.Shared {
		messages = append(messages, fmt.Sprintf("cluster.yaml shared-field digest (%s) does not match the value published by the cluster (%s)", shared, want.Shared))
	}
	if isMaster {
		master, err := clusterconfig.MasterConfigDigest(c)
		if err != nil {
			return nil, err
		}
		if want.Master != "" && master != want.Master {
			messages = append(messages, fmt.Sprintf("controlPlane/addons digest (%s) does not match the value published by the cluster (%s)", master, want.Master))
		}
	}
	return messages, nil
}
