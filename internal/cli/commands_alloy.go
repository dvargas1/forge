package cli

import (
	"fmt"
	"os/exec"

	"github.com/spf13/cobra"

	"github.com/dvargas1/forge/internal/alloy"
)

func (a *appContext) newAlloyCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "alloy",
		Short: "Detect, install, or upgrade Grafana Alloy on this host",
	}
	cmd.AddCommand(
		a.newAlloyStatusCmd(),
		a.newAlloyInstallCmd(false),
		a.newAlloyInstallCmd(true),
	)
	return cmd
}

func (a *appContext) newAlloyStatusCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "status",
		Short: "Detect local Grafana Alloy binary, version, service state, and readiness",
		RunE: func(cmd *cobra.Command, _ []string) error {
			info := alloy.Detect(cmd.Context(), nil, alloy.DetectOptions{
				AlloyBin:   a.opts.AlloyBin,
				ConfigPath: a.opts.ConfigPath,
				HTTPAddr:   a.opts.AlloyAddr,
			})
			if a.opts.JSONOutput {
				return a.printJSON(cmd, info)
			}
			out := cmd.OutOrStdout()
			fmt.Fprintf(out, "Installed:  %v\n", info.Installed)
			if info.BinaryPath != "" {
				fmt.Fprintf(out, "Binary:     %s\n", info.BinaryPath)
			}
			if info.Version != "" {
				fmt.Fprintf(out, "Version:    %s\n", info.Version)
			}
			fmt.Fprintf(out, "Config:     %s\n", info.ConfigPath)
			fmt.Fprintf(out, "HTTP addr:  %s\n", info.HTTPAddr)
			fmt.Fprintf(out, "Service:    %s (active=%v)\n", info.ServiceStatus, info.ServiceActive)
			fmt.Fprintf(out, "Ready:      %v\n", info.Ready)
			return nil
		},
	}
}

func (a *appContext) newAlloyInstallCmd(upgrade bool) *cobra.Command {
	use := "install"
	short := "Install Grafana Alloy from the official Grafana apt/rpm repository"
	if upgrade {
		use = "upgrade"
		short = "Upgrade Grafana Alloy from the official Grafana apt/rpm repository"
	}

	var version, osRelease string
	var dryRun bool
	cmd := &cobra.Command{
		Use:   use,
		Short: short,
		RunE: func(cmd *cobra.Command, _ []string) error {
			distro, err := alloy.DetectDistro(osRelease)
			if err != nil {
				return err
			}
			useYum := false
			if distro.Family == "rhel" {
				if _, err := exec.LookPath("dnf"); err != nil {
					useYum = true
				}
			}
			steps, err := alloy.PlanInstall(distro, alloy.InstallOptions{
				Version: version,
				Upgrade: upgrade,
				DryRun:  dryRun,
				UseYum:  useYum,
			})
			if err != nil {
				return err
			}
			if a.opts.JSONOutput {
				if err := alloy.Execute(cmd.Context(), nil, steps, dryRun); err != nil {
					return err
				}
				return a.printJSON(cmd, map[string]any{
					"distro":  distro,
					"dry_run": dryRun,
					"steps":   steps,
				})
			}
			out := cmd.OutOrStdout()
			fmt.Fprintf(out, "Detected distro: %s (family=%s)\n", distro.ID, distro.Family)
			for i, s := range steps {
				fmt.Fprintf(out, "[%d/%d] %s\n      $ %s\n", i+1, len(steps), s.Description, s.String())
			}
			if dryRun {
				fmt.Fprintln(out, "Dry run complete; no changes made.")
				return nil
			}
			if err := alloy.Execute(cmd.Context(), nil, steps, false); err != nil {
				return err
			}
			fmt.Fprintln(out, "Done.")
			return nil
		},
	}
	cmd.Flags().StringVar(&version, "version", "", "Pin a specific Alloy package version")
	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "Print commands without executing them")
	cmd.Flags().StringVar(&osRelease, "os-release", "/etc/os-release", "Path to os-release file")
	return cmd
}
