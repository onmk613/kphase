package preflight

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/onmk613/kphase/internal/bom"
	clusterconfig "github.com/onmk613/kphase/internal/config"
	"github.com/onmk613/kphase/internal/constants"
	"github.com/onmk613/kphase/internal/hostinit"
	"github.com/onmk613/kphase/internal/phase"
	"github.com/onmk613/kphase/internal/util/output"
)

// healthyFacts 描述一个通过所有检查的节点。
func healthyFacts() *hostinit.Facts {
	return &hostinit.Facts{
		OSName:           "Rocky Linux",
		OSFamily:         "rhel",
		OSVersion:        "9.4",
		KernelVersion:    "5.14.0-427.el9.x86_64",
		KernelMajorMinor: "5.14",
		CPUs:             8,
		MemoryBytes:      16 << 30,
		CgroupVersion:    "v2",
	}
}

type fakePorts struct{}

func (fakePorts) Free(context.Context, string, int) (bool, error) { return true, nil }

type fakeCommands struct{ missing map[string]bool }

func (f fakeCommands) LookPath(name string) (string, error) {
	if f.missing[name] {
		return "", errors.New("not found")
	}
	return "/usr/bin/" + name, nil
}

func testContext(t *testing.T) *phase.Context {
	t.Helper()
	cluster := &clusterconfig.Cluster{}
	cluster.Cluster.Hosts = []clusterconfig.Host{
		{Name: "m1", Address: "10.0.0.1", Roles: []clusterconfig.Role{clusterconfig.RoleMaster}},
		{Name: "w1", Address: "10.0.0.11", Roles: []clusterconfig.Role{clusterconfig.RoleWorker}},
	}
	clusterconfig.SetDefaults(cluster)
	host, _ := cluster.Cluster.Hosts.FindHost("m1")
	return &phase.Context{
		Cluster: cluster,
		Host:    host,
		BOM:     bom.MustLoad(),
		Paths:   constants.Paths{Root: t.TempDir()},
		Release: bom.MustLoad().Release,
		Report:  output.Discard(),
		Now:     time.Now,
	}
}

func healthyPhase(facts *hostinit.Facts) *Phase {
	return &Phase{
		Facts:         facts,
		PortChecker:   fakePorts{},
		CommandLookup: fakeCommands{},
		UnitActive:    func(context.Context, string) (bool, error) { return false, nil },
	}
}

type busyPorts struct{}

func (busyPorts) Free(_ context.Context, _ string, port int) (bool, error) {
	if port == constants.APIServerPort {
		return false, nil
	}
	return true, nil
}

type etcdBusyPorts struct{}

func (etcdBusyPorts) Free(_ context.Context, _ string, port int) (bool, error) {
	return port != constants.EtcdClientPort, nil
}
