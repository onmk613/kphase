package cert

import (
	"strings"
	"testing"
)

func TestCertTimerUnits(t *testing.T) {
	service, timer := certTimerUnits("/usr/local/bin/kphase", "/usr/local/kphase/cluster.yaml", "")
	for _, want := range []string{
		"Type=oneshot",
		`ExecStart=/usr/local/bin/kphase cert renew -y -f /usr/local/kphase/cluster.yaml`,
		"PrivateTmp=true",
	} {
		if strings.Contains(service, "--data-dir") {
			t.Errorf("未指定 data-dir 时不应透传：\n%s", service)
		}
		if !strings.Contains(service, want) {
			t.Errorf("service 缺少 %q:\n%s", want, service)
		}
	}
	for _, want := range []string{
		"OnCalendar=*-*-* 03:17:00",
		"Persistent=true",
		"Unit=kphase-cert-renew.service",
		"WantedBy=timers.target",
	} {
		if !strings.Contains(timer, want) {
			t.Errorf("timer 缺少 %q:\n%s", want, timer)
		}
	}
}

// TestCertTimerUnitsPassDataDirAndEscape 固定：--data-dir 必须透传给 timer，
// 且 ExecStart 的路径按 systemd 规则转义（% 与 $ 不能被当成 specifier/变量）。
func TestCertTimerUnitsPassDataDirAndEscape(t *testing.T) {
	service, _ := certTimerUnits("/opt/kube mono/bin/kphase", "/etc/k8s 100%/cluster.yaml", "/srv/$data/kphase")
	for _, want := range []string{
		`"/opt/kube mono/bin/kphase" cert renew -y -f "/etc/k8s 100%%/cluster.yaml" --data-dir /srv/$$data/kphase`,
	} {
		if !strings.Contains(service, want) {
			t.Errorf("ExecStart 缺少 %q:\n%s", want, service)
		}
	}
	if strings.Contains(service, `"\u`) {
		t.Errorf("不能用 Go 的 \\u 转义写路径（systemd 不认）：\n%s", service)
	}
}
