package status

import (
	"fmt"
	"io"
	"strings"

	"github.com/onmk613/kphase/internal/cli/term"
)

func writef(w io.Writer, format string, args ...any) {
	_, _ = fmt.Fprintf(w, format, args...)
}

func writeln(w io.Writer, args ...any) {
	_, _ = fmt.Fprintln(w, args...)
}

func printTable(w io.Writer, rep *Report) {
	printStatusSummary(w, rep)
	printCerts(w, rep)
	printDesired(w, rep)
	printProblems(w, rep)
	printPhases(w, rep)
	printUnits(w, rep)
	printNodeState(w, rep)
}

// printStatusSummary 输出基础键值对、警告与无法完成的检查。
func printStatusSummary(w io.Writer, rep *Report) {
	pairs := map[string]string{
		"configName":         rep.ConfigName,
		"nodeName":           rep.NodeName,
		"installedName":      rep.InstalledName,
		"address":            rep.Address,
		"roles":              strings.Join(rep.Roles, ","),
		"installed":          term.YesNo(rep.Installed),
		"clusterID":          rep.ClusterID,
		"installedRelease":   rep.InstalledRel,
		"runningRelease":     rep.RunningRel,
		"dataDir":            rep.DataDir,
		"sharedConfigDigest": rep.SharedConfigDigest,
	}
	_, _ = fmt.Fprint(w, term.KeyValuesAligned(pairs))
	printBullets(w, "Warnings:", rep.Warnings)
	printBullets(w, "Checks that could not complete reliably:", rep.CheckErrors)
}

func printBullets(w io.Writer, heading string, items []string) {
	if len(items) == 0 {
		return
	}
	writeln(w, "\n"+heading)
	for _, item := range items {
		writef(w, "  - %s\n", item)
	}
}

func printCerts(w io.Writer, rep *Report) {
	if rep.Certs == nil {
		return
	}
	writef(w, "\nCertificates: %d total, %d expiring or expired (earliest expiry: %s)\n",
		rep.Certs.Total, rep.Certs.Expiring, valueOrDash(rep.Certs.Earliest))
	for _, name := range rep.Certs.Names {
		writef(w, "  - %s\n", name)
	}
}

func printDesired(w io.Writer, rep *Report) {
	if rep.DesiredFiles > 0 || len(rep.DesiredDrift) > 0 {
		writef(w, "\nDesired snapshot: %d files, %d drifted\n", rep.DesiredFiles, len(rep.DesiredDrift))
		for _, item := range rep.DesiredDrift {
			writef(w, "  - %s\n", item)
		}
	}
	printBullets(w, "Shared config digest drift:", rep.ConfigDigestDrift)
}

func printProblems(w io.Writer, rep *Report) {
	if len(rep.Pending) > 0 {
		writef(w, "\nPending restarts: %s\n", strings.Join(rep.Pending, ", "))
	}
	printBullets(w, "Problems (--check exits non-zero):", rep.Problems)
}

func printPhases(w io.Writer, rep *Report) {
	if len(rep.Phases) == 0 {
		return
	}
	writeln(w, "\nLatest phase results:")
	for _, p := range rep.Phases {
		writef(w, "  %-20s %s\n", p.Name, phaseStatus(p))
	}
}

// phaseStatus 把一个 phase 的最近记录格式化为表格里的状态文本。
func phaseStatus(p PhaseView) string {
	status := "incomplete"
	if p.Done {
		status = "done"
	}
	if p.AlreadyDone {
		status += " (skipped)"
	}
	if p.Error != "" {
		status = "failed: " + p.Error
	}
	return status
}

func printUnits(w io.Writer, rep *Report) {
	if len(rep.Units) == 0 {
		return
	}
	writeln(w, "\nUnits:")
	for _, u := range rep.Units {
		writef(w, "  %-32s active=%s enabled=%s%s %s\n", u.Unit,
			boolValue(u.Active), boolValue(u.Enabled), unitSuffix(u), u.Error)
	}
}

// unitSuffix 拼出 unit 的 required/result/exit/next 附加信息。
func unitSuffix(u UnitView) string {
	req := ""
	if u.Required {
		req = " required"
	}
	extra := ""
	if u.Result != "" {
		extra += " result=" + u.Result
	}
	if u.ExecMainStatus != "" && u.ExecMainStatus != "0" {
		extra += " exit=" + u.ExecMainStatus
	}
	if u.NextRun != "" {
		extra += " next=" + u.NextRun
	}
	return req + extra
}

func printNodeState(w io.Writer, rep *Report) {
	switch {
	case rep.NodeReady != nil:
		writef(w, "\nNode Ready: %s %s\n", term.YesNo(*rep.NodeReady), rep.NodeMessage)
	case rep.NodeMessage != "":
		writef(w, "\nNode: %s\n", rep.NodeMessage)
	}
}

func valueOrDash(v string) string {
	if v == "" {
		return "-"
	}
	return v
}

func boolValue(v *bool) string {
	if v == nil {
		return "-"
	}
	if *v {
		return "yes"
	}
	return "no"
}
