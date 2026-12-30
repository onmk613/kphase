package bundle

import (
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/spf13/cobra"

	"github.com/onmk613/kphase/internal/artifact"
	"github.com/onmk613/kphase/internal/cli/options"
	"github.com/onmk613/kphase/internal/cli/term"
	"github.com/onmk613/kphase/internal/cli/utils"
	"github.com/onmk613/kphase/internal/util/fsutil"
)

const verifyLong = `Verify that the local artifact store is complete: files exist, sizes/modes/hashes match, and binary architectures match.

Only checks the imported artifact store (needs -f cluster.yaml or --release); to verify an archive without extracting it, use
` + "`kphase bundle load <archive> --check`" + `.
Integrity is guaranteed by the archive digest plus the per-file sha256 in meta; files without a sha256 are checked for size and mode only.
This command does not write to disk.`

func newVerifyCmd(opts *options.GlobalOptions) *cobra.Command {
	var (
		release string
		noHash  bool
		noArch  bool
	)
	cmd := &cobra.Command{
		Use:   "verify",
		Short: "Verify that the local artifact store is complete",
		Long:  verifyLong,
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runVerify(cmd, opts, release, noHash, noArch)
		},
	}
	cmd.Flags().StringVar(&release, "release", "", "release to check (defaults to cluster.yaml or the single release in the artifact store)")
	cmd.Flags().BoolVar(&noHash, "no-hash", false, "skip per-file sha256 checks (only existence, size, mode, and architecture are checked)")
	cmd.Flags().BoolVar(&noArch, "no-arch", false, "skip the executable architecture check")
	return options.Add(cmd, opts, options.ConfigFlag|options.OutputFlag|options.DataDirFlag)
}

func runVerify(cmd *cobra.Command, opts *options.GlobalOptions, releaseFlag string, noHash, noArch bool) error {
	vopts := artifact.VerifyOptions{NoHash: noHash, NoArch: noArch}
	release, err := resolveRelease(opts, releaseFlag)
	if err != nil {
		return err
	}
	dir, err := resolveMaterialDir(opts, release)
	if err != nil {
		return err
	}
	report, err := artifact.VerifyDir(dir, vopts)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("artifact directory %s does not exist or is missing %s: run kphase bundle load <archive> first", dir, artifact.MetaName)
		}
		return err
	}
	if err := printVerifyReport(cmd.OutOrStdout(), opts.Output, report); err != nil {
		return err
	}
	return report.Error()
}

func checkArchiveDigest(path, want string) error {
	norm, err := artifact.NormalizeDigest(want)
	if err != nil {
		return err
	}
	got, err := fsutil.SHA256File(path)
	if err != nil {
		return fmt.Errorf("artifact: failed to compute the digest of %s: %w", path, err)
	}
	if !strings.EqualFold(got, norm) {
		return fmt.Errorf("artifact: sha256 of archive %s is %s, expected %s", path, got, norm)
	}
	return nil
}

func printVerifyReport(out io.Writer, output string, report *artifact.Report) error {
	return utils.Print(out, output, report, func(w io.Writer) error {
		fields := map[string]string{
			"source":   report.Source,
			"release":  report.Release,
			"platform": report.OS + "/" + report.Arch,
			"files":    fmt.Sprintf("%d", report.FilesChecked),
			"result":   verifySummary(report),
		}
		_, _ = fmt.Fprint(w, term.KeyValuesAligned(fields))
		for _, p := range report.Missing {
			_, _ = fmt.Fprintf(w, "  - missing %s\n", p)
		}
		for _, p := range report.Unknown {
			_, _ = fmt.Fprintf(w, "  - not in meta: %s\n", p)
		}
		for _, m := range report.HashMismatches {
			_, _ = fmt.Fprintf(w, "  - hash mismatch %s: got %s, meta %s\n", m.Path, m.Got, m.Want)
		}
		for _, m := range report.SizeMismatches {
			_, _ = fmt.Fprintf(w, "  - size mismatch %s: got %d, meta %d\n", m.Path, m.Got, m.Want)
		}
		for _, m := range report.ModeMismatches {
			_, _ = fmt.Fprintf(w, "  - %s\n", m.String())
		}
		for _, m := range report.ArchMismatches {
			_, _ = fmt.Fprintf(w, "  - architecture mismatch: %s\n", m)
		}
		return nil
	})
}

func verifySummary(report *artifact.Report) string {
	if report.OK() {
		return "pass"
	}
	parts := make([]string, 0, 6)
	for _, issue := range report.Issues() {
		parts = append(parts, fmt.Sprintf("%d %s", issue.Count, issue.Short))
	}
	return "failed (" + strings.Join(parts, ", ") + ")"
}
