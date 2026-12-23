package cli

import (
	"fmt"
	"io"
	"os"
	"text/tabwriter"

	"github.com/spf13/cobra"

	"github.com/dvargas1/forge/internal/engine"
	"github.com/dvargas1/forge/internal/model"
)

func (a *appContext) newRawCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "raw",
		Short: "Manage raw River escape-hatch blocks",
	}
	cmd.AddCommand(
		a.newRawAddCmd(),
		a.newRawListCmd(),
		a.newRawShowCmd(),
		a.newRawRemoveCmd(),
	)
	return cmd
}

func (a *appContext) newRawAddCmd() *cobra.Command {
	var filePath, targetExpr string
	var enabled bool
	cmd := &cobra.Command{
		Use:   "add <name>",
		Short: "Add a raw River block from --file or stdin",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			var content []byte
			var err error
			if filePath != "" {
				content, err = os.ReadFile(filePath)
			} else {
				content, err = io.ReadAll(cmd.InOrStdin())
			}
			if err != nil {
				return err
			}
			return a.withEngine(cmd, func(eng *engine.Engine) error {
				raw, err := eng.AddRawBlock(cmd.Context(), &model.RawBlock{
					Name:       args[0],
					Enabled:    enabled,
					TargetExpr: targetExpr,
					Content:    string(content),
				})
				if err != nil {
					return err
				}
				if a.opts.JSONOutput {
					return a.printJSON(cmd, raw)
				}
				fmt.Fprintf(cmd.OutOrStdout(), "Added raw block %q.\n", raw.Name)
				return nil
			})
		},
	}
	cmd.Flags().StringVarP(&filePath, "file", "f", "", "Read River snippet from file instead of stdin")
	cmd.Flags().BoolVar(&enabled, "enabled", true, "Whether the raw block is enabled")
	cmd.Flags().StringVar(&targetExpr, "target-expr", "*", "Fleet target selector expression (used in v1.5)")
	return cmd
}

func (a *appContext) newRawListCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "list",
		Short: "List raw River escape-hatch blocks",
		RunE: func(cmd *cobra.Command, _ []string) error {
			return a.withEngine(cmd, func(eng *engine.Engine) error {
				raws, err := eng.ListRawBlocks(cmd.Context())
				if err != nil {
					return err
				}
				if a.opts.JSONOutput {
					return a.printJSON(cmd, raws)
				}
				if len(raws) == 0 {
					fmt.Fprintln(cmd.OutOrStdout(), "No raw blocks configured.")
					return nil
				}
				tw := tabwriter.NewWriter(cmd.OutOrStdout(), 0, 2, 2, ' ', 0)
				fmt.Fprintln(tw, "NAME\tENABLED\tBYTES")
				for _, r := range raws {
					fmt.Fprintf(tw, "%s\t%v\t%d\n", r.Name, r.Enabled, len(r.Content))
				}
				return tw.Flush()
			})
		},
	}
}

func (a *appContext) newRawShowCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "show <name>",
		Short: "Show a raw River block",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return a.withEngine(cmd, func(eng *engine.Engine) error {
				raw, err := eng.GetRawBlock(cmd.Context(), args[0])
				if err != nil {
					return err
				}
				if a.opts.JSONOutput {
					return a.printJSON(cmd, raw)
				}
				fmt.Fprint(cmd.OutOrStdout(), raw.Content)
				if len(raw.Content) > 0 && raw.Content[len(raw.Content)-1] != '\n' {
					fmt.Fprintln(cmd.OutOrStdout())
				}
				return nil
			})
		},
	}
}

func (a *appContext) newRawRemoveCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "remove <name>",
		Short: "Remove a raw River block",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return a.withEngine(cmd, func(eng *engine.Engine) error {
				if err := eng.RemoveRawBlock(cmd.Context(), args[0]); err != nil {
					return err
				}
				fmt.Fprintf(cmd.OutOrStdout(), "Removed raw block %q.\n", args[0])
				return nil
			})
		},
	}
}
