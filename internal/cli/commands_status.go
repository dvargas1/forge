package cli

import (
	"fmt"
	"strconv"
	"text/tabwriter"

	"github.com/spf13/cobra"

	"github.com/dvargas1/forge/internal/engine"
)

func (a *appContext) newVersionCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "version",
		Short: "Print Forge version",
		RunE: func(cmd *cobra.Command, _ []string) error {
			if a.opts.JSONOutput {
				return a.printJSON(cmd, map[string]string{"version": a.version})
			}
			fmt.Fprintf(cmd.OutOrStdout(), "forge %s\n", a.version)
			return nil
		},
	}
}

func (a *appContext) newStatusCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "status",
		Short: "Show Alloy health, config drift state, and Forge inventory counts",
		RunE: func(cmd *cobra.Command, _ []string) error {
			return a.withEngine(cmd, func(eng *engine.Engine) error {
				st, err := eng.Status(cmd.Context())
				if err != nil {
					return err
				}
				if a.opts.JSONOutput {
					return a.printJSON(cmd, st)
				}
				out := cmd.OutOrStdout()
				fmt.Fprintf(out, "Config path:   %s (exists=%v)\n", st.Drift.ConfigPath, st.Drift.ConfigExists)
				fmt.Fprintf(out, "Drift state:   %s\n", st.Drift.State)
				if st.Drift.DiskSHA256 != "" {
					fmt.Fprintf(out, "Disk SHA-256:  %s\n", shortHash(st.Drift.DiskSHA256))
				}
				if st.Drift.LastAppliedSHA256 != "" {
					fmt.Fprintf(out, "Last applied:  %s\n", shortHash(st.Drift.LastAppliedSHA256))
				}
				fmt.Fprintf(out, "Desired hash:  %s\n", shortHash(st.Drift.DesiredSHA256))
				fmt.Fprintf(out, "Alloy:         installed=%v version=%q service=%s ready=%v\n",
					st.Alloy.Installed, st.Alloy.Version, st.Alloy.ServiceStatus, st.Alloy.Ready)
				fmt.Fprintf(out, "State counts:  destinations=%d integrations=%d raw=%d opaque=%d\n",
					st.DestinationCount, st.IntegrationCount, st.RawBlockCount, st.OpaqueBlockCount)
				if st.LastRevision != nil {
					fmt.Fprintf(out, "Last revision: #%d (%s/%s) %s\n",
						st.LastRevision.ID, st.LastRevision.Action, st.LastRevision.Status, st.LastRevision.Message)
				}
				return nil
			})
		},
	}
}

func (a *appContext) newAdoptCmd() *cobra.Command {
	var yes bool
	cmd := &cobra.Command{
		Use:   "adopt",
		Short: "Conservatively adopt existing Alloy config into Forge without rewriting disk",
		RunE: func(cmd *cobra.Command, _ []string) error {
			return a.withEngine(cmd, func(eng *engine.Engine) error {
				plan, err := eng.PreviewAdopt(cmd.Context())
				if err != nil {
					return err
				}
				if a.opts.JSONOutput && !yes {
					return a.printJSON(cmd, plan)
				}
				out := cmd.OutOrStdout()
				if !a.opts.JSONOutput {
					fmt.Fprintf(out, "Adoption preview for %s:\n", eng.ConfigPath())
					fmt.Fprintf(out, "  Destinations to adopt: %d\n", len(plan.Destinations))
					for _, d := range plan.Destinations {
						fmt.Fprintf(out, "    - %s (type=%s, river_label=%s, auth=%s)\n", d.Name, d.Type, d.RiverLabel, d.AuthType)
					}
					fmt.Fprintf(out, "  Integrations to adopt: %d\n", len(plan.Integrations))
					for _, i := range plan.Integrations {
						fmt.Fprintf(out, "    - %s (type=%s)\n", i.Name, i.Type)
					}
					fmt.Fprintf(out, "  Opaque segments kept verbatim: %d\n", len(plan.OpaqueBlocks))
					if len(plan.Skipped) > 0 {
						fmt.Fprintf(out, "  Skipped (kept opaque):\n")
						for _, sk := range plan.Skipped {
							fmt.Fprintf(out, "    - %s %q: %s\n", sk.BlockType, sk.Label, sk.Reason)
						}
					}
				}
				ok, err := confirmAction(cmd, "Save adoption baseline to SQLite (disk file will NOT be modified)?", yes)
				if err != nil {
					return err
				}
				if !ok {
					fmt.Fprintln(out, "Adoption cancelled.")
					return nil
				}
				appliedPlan, revID, err := eng.ApplyAdopt(cmd.Context())
				if err != nil {
					return err
				}
				if a.opts.JSONOutput {
					return a.printJSON(cmd, map[string]any{
						"revision_id": revID,
						"plan":        appliedPlan,
					})
				}
				fmt.Fprintf(out, "Adopted baseline saved as revision #%d.\n", revID)
				return nil
			})
		},
	}
	cmd.Flags().BoolVarP(&yes, "yes", "y", false, "Confirm adoption without prompting")
	return cmd
}

func (a *appContext) newDiffCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "diff",
		Short: "Show unified diff between disk configuration and desired Forge state",
		RunE: func(cmd *cobra.Command, _ []string) error {
			return a.withEngine(cmd, func(eng *engine.Engine) error {
				report, err := eng.Diff(cmd.Context())
				if err != nil {
					return err
				}
				if a.opts.JSONOutput {
					return a.printJSON(cmd, report)
				}
				out := cmd.OutOrStdout()
				fmt.Fprintf(out, "Drift state: %s\n", report.State)
				if report.DiskVsLastDiff != "" {
					fmt.Fprintln(out, "\n--- Drift (last-applied vs disk) ---")
					fmt.Fprint(out, report.DiskVsLastDiff)
				}
				if report.DesiredVsDiskDiff != "" {
					fmt.Fprintln(out, "\n--- Pending changes (disk vs desired) ---")
					fmt.Fprint(out, report.DesiredVsDiskDiff)
				} else if report.DiskVsLastDiff == "" {
					fmt.Fprintln(out, "No differences.")
				}
				return nil
			})
		},
	}
}

func (a *appContext) newValidateCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "validate",
		Short: "Validate compiled River configuration (syntax + alloy validate if available)",
		RunE: func(cmd *cobra.Command, _ []string) error {
			return a.withEngine(cmd, func(eng *engine.Engine) error {
				res, err := eng.Validate(cmd.Context())
				if a.opts.JSONOutput {
					_ = a.printJSON(cmd, res)
					return err
				}
				if err != nil {
					return err
				}
				fmt.Fprintln(cmd.OutOrStdout(), res.Message)
				return nil
			})
		},
	}
}

func (a *appContext) newApplyCmd() *cobra.Command {
	var yes, force, noReload bool
	var message string
	cmd := &cobra.Command{
		Use:   "apply",
		Short: "Validate and apply desired Forge configuration to Alloy",
		RunE: func(cmd *cobra.Command, _ []string) error {
			return a.withEngine(cmd, func(eng *engine.Engine) error {
				drift, err := eng.Diff(cmd.Context())
				if err != nil {
					return err
				}
				out := cmd.OutOrStdout()
				if !a.opts.JSONOutput && drift.DesiredVsDiskDiff != "" {
					fmt.Fprint(out, drift.DesiredVsDiskDiff)
				}
				ok, err := confirmAction(cmd, fmt.Sprintf("Apply configuration to %s?", eng.ConfigPath()), yes)
				if err != nil {
					return err
				}
				if !ok {
					fmt.Fprintln(out, "Apply cancelled.")
					return nil
				}
				res, err := eng.Apply(cmd.Context(), engine.ApplyOptions{
					Force:    force,
					NoReload: noReload,
					Message:  message,
				})
				if err != nil {
					return err
				}
				if a.opts.JSONOutput {
					return a.printJSON(cmd, res)
				}
				if res.NoOp {
					fmt.Fprintf(out, "Already in sync (sha256=%s).\n", shortHash(res.SHA256))
					return nil
				}
				fmt.Fprintf(out, "Applied revision #%d (sha256=%s).\n", res.RevisionID, shortHash(res.SHA256))
				if res.BackupPath != "" {
					fmt.Fprintf(out, "Backup saved at %s.\n", res.BackupPath)
				}
				if res.Validation != nil && res.Validation.Message != "" {
					fmt.Fprintln(out, res.Validation.Message)
				}
				return nil
			})
		},
	}
	cmd.Flags().BoolVarP(&yes, "yes", "y", false, "Confirm apply without prompting")
	cmd.Flags().BoolVar(&force, "force", false, "Overwrite disk config even if drifted or unadopted (still creates backup)")
	cmd.Flags().BoolVar(&noReload, "no-reload", false, "Write config file without reloading or health-checking Alloy")
	cmd.Flags().StringVarP(&message, "message", "m", "", "Optional revision message")
	return cmd
}

func (a *appContext) newHistoryCmd() *cobra.Command {
	var limit int
	cmd := &cobra.Command{
		Use:   "history",
		Short: "List immutable configuration revisions",
		RunE: func(cmd *cobra.Command, _ []string) error {
			return a.withEngine(cmd, func(eng *engine.Engine) error {
				revs, err := eng.History(cmd.Context(), limit)
				if err != nil {
					return err
				}
				if a.opts.JSONOutput {
					return a.printJSON(cmd, revs)
				}
				if len(revs) == 0 {
					fmt.Fprintln(cmd.OutOrStdout(), "No revisions recorded yet.")
					return nil
				}
				tw := tabwriter.NewWriter(cmd.OutOrStdout(), 0, 2, 2, ' ', 0)
				fmt.Fprintln(tw, "ID\tTIME\tACTION\tSTATUS\tSHA256\tMESSAGE")
				for _, r := range revs {
					msg := r.Message
					if r.ErrorMessage != "" {
						msg = r.ErrorMessage
					}
					fmt.Fprintf(tw, "%d\t%s\t%s\t%s\t%s\t%s\n",
						r.ID, r.CreatedAt.Format("2006-01-02 15:04:05Z"), r.Action, r.Status, shortHash(r.SHA256), msg)
				}
				return tw.Flush()
			})
		},
	}
	cmd.Flags().IntVar(&limit, "limit", 25, "Maximum number of revisions to display")
	return cmd
}

func (a *appContext) newRollbackCmd() *cobra.Command {
	var yes, force, noReload bool
	cmd := &cobra.Command{
		Use:   "rollback [revision-id]",
		Short: "Restore a previous revision's state and disk config (secrets are not reverted)",
		Args:  cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			var revID int64
			if len(args) == 1 {
				parsed, err := strconv.ParseInt(args[0], 10, 64)
				if err != nil || parsed <= 0 {
					return fmt.Errorf("invalid revision id %q", args[0])
				}
				revID = parsed
			}
			return a.withEngine(cmd, func(eng *engine.Engine) error {
				label := "previous applied revision"
				if revID > 0 {
					label = fmt.Sprintf("revision #%d", revID)
				}
				ok, err := confirmAction(cmd, fmt.Sprintf("Roll back to %s (secrets will NOT be reverted)?", label), yes)
				if err != nil {
					return err
				}
				if !ok {
					fmt.Fprintln(cmd.OutOrStdout(), "Rollback cancelled.")
					return nil
				}
				res, err := eng.Rollback(cmd.Context(), revID, engine.ApplyOptions{
					Force:    force,
					NoReload: noReload,
				})
				if err != nil {
					return err
				}
				if a.opts.JSONOutput {
					return a.printJSON(cmd, res)
				}
				fmt.Fprintf(cmd.OutOrStdout(), "Rolled back via revision #%d (sha256=%s).\n", res.RevisionID, shortHash(res.SHA256))
				return nil
			})
		},
	}
	cmd.Flags().BoolVarP(&yes, "yes", "y", false, "Confirm rollback without prompting")
	cmd.Flags().BoolVar(&force, "force", false, "Proceed even if current disk config is drifted")
	cmd.Flags().BoolVar(&noReload, "no-reload", false, "Write config file without reloading Alloy")
	return cmd
}

func shortHash(h string) string {
	if len(h) > 12 {
		return h[:12]
	}
	return h
}
