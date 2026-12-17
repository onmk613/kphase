package markcontrolplane

import (
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/onmk613/kphase/internal/bom"
	clusterconfig "github.com/onmk613/kphase/internal/config"
	"github.com/onmk613/kphase/internal/constants"
	"github.com/onmk613/kphase/internal/phase"
	"github.com/onmk613/kphase/internal/util/output"
)

func testPhase(t *testing.T) (*Phase, *phase.Context, *fake.Clientset) {
	t.Helper()
	cluster := &clusterconfig.Cluster{}
	cluster.Cluster.Hosts = []clusterconfig.Host{
		{Name: "m1", Address: "10.0.0.1", Roles: []clusterconfig.Role{clusterconfig.RoleMaster}},
	}
	clusterconfig.SetDefaults(cluster)
	host, _ := cluster.Cluster.Hosts.FindHost("m1")
	b := bom.MustLoad()
	client := fake.NewSimpleClientset(&corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "m1"}})
	pc := &phase.Context{
		Cluster: cluster,
		Host:    host,
		BOM:     b,
		Paths:   constants.Paths{Root: t.TempDir()},
		Release: b.Release,
		Report:  output.Discard(),
		Client:  client,
		Now:     func() time.Time { return time.Unix(1700000000, 0).UTC() },
	}
	return &Phase{Client: client, Sleep: func(time.Duration) {}}, pc, client
}
