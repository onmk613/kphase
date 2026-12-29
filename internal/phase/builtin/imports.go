package builtin

import (
	_ "github.com/onmk613/kphase/internal/phase/addon"
	_ "github.com/onmk613/kphase/internal/phase/certs"
	_ "github.com/onmk613/kphase/internal/phase/clusterinit"
	_ "github.com/onmk613/kphase/internal/phase/controlplane"
	_ "github.com/onmk613/kphase/internal/phase/controlplanevip"
	_ "github.com/onmk613/kphase/internal/phase/etcd"
	_ "github.com/onmk613/kphase/internal/phase/etcdhealth"
	_ "github.com/onmk613/kphase/internal/phase/hostinit"
	_ "github.com/onmk613/kphase/internal/phase/kubeconfig"
	_ "github.com/onmk613/kphase/internal/phase/kubelet"
	_ "github.com/onmk613/kphase/internal/phase/markcontrolplane"
	_ "github.com/onmk613/kphase/internal/phase/network"
	_ "github.com/onmk613/kphase/internal/phase/preflight"
	_ "github.com/onmk613/kphase/internal/phase/runtime"
	_ "github.com/onmk613/kphase/internal/phase/servingcsr"
)
