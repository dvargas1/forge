package cli

import (
	"fmt"
	"text/tabwriter"

	"github.com/spf13/cobra"

	"github.com/dvargas1/forge/internal/engine"
	"github.com/dvargas1/forge/internal/model"
)

func (a *appContext) newDestinationCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:     "destination",
		Aliases: []string{"dest"},
		Short:   "Manage reusable Prometheus, Loki, and OTLP destinations",
	}
	cmd.AddCommand(
		a.newDestAddCmd(),
		a.newDestListCmd(),
		a.newDestShowCmd(),
		a.newDestEditCmd(),
		a.newDestRemoveCmd(),
		a.newDestRotateSecretCmd(),
	)
	return cmd
}

func (a *appContext) newDestAddCmd() *cobra.Command {
	var destType, url, proto, auth, username, secretFile string
	var secretStdin, tlsInsecure bool
	var headers []string

	cmd := &cobra.Command{
		Use:   "add <name>",
		Short: "Add a reusable telemetry destination",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			hdrs, err := parseKeyValueSlice(headers)
			if err != nil {
				return err
			}
			authType := model.AuthType(auth)
			if authType == "" {
				authType = model.AuthNone
			}
			needSecret := authType == model.AuthBasic || authType == model.AuthBearer
			secretVal, err := readSecretValue(cmd, secretStdin, secretFile, needSecret)
			if err != nil {
				return err
			}
			return a.withEngine(cmd, func(eng *engine.Engine) error {
				d, err := eng.AddDestination(cmd.Context(), engine.DestinationInput{
					Name:        args[0],
					Type:        model.DestinationType(destType),
					URL:         url,
					Protocol:    model.OTLPProtocol(proto),
					AuthType:    authType,
					Username:    username,
					SecretValue: secretVal,
					TLSInsecure: tlsInsecure,
					Headers:     hdrs,
				})
				if err != nil {
					return err
				}
				if a.opts.JSONOutput {
					return a.printJSON(cmd, d)
				}
				fmt.Fprintf(cmd.OutOrStdout(), "Added destination %q (type=%s, river_label=%s).\n", d.Name, d.Type, d.RiverLabel)
				if d.SecretPath != "" {
					fmt.Fprintf(cmd.OutOrStdout(), "Secret written to %s (mode 0600).\n", d.SecretPath)
				}
				return nil
			})
		},
	}
	cmd.Flags().StringVar(&destType, "type", "", "Destination type: prometheus, loki, or otlp (required)")
	cmd.Flags().StringVar(&url, "url", "", "Destination endpoint URL or host:port (required)")
	cmd.Flags().StringVar(&proto, "protocol", "", "OTLP protocol: grpc or http (default grpc for otlp)")
	cmd.Flags().StringVar(&auth, "auth", "none", "Auth type: none, basic, or bearer")
	cmd.Flags().StringVar(&username, "username", "", "Username for basic auth")
	cmd.Flags().BoolVar(&secretStdin, "secret-stdin", false, "Read secret value from stdin")
	cmd.Flags().StringVar(&secretFile, "secret-file", "", "Read secret value from file path")
	cmd.Flags().BoolVar(&tlsInsecure, "tls-insecure", false, "Skip TLS verification (and allow insecure gRPC for OTLP)")
	cmd.Flags().StringArrayVar(&headers, "header", nil, "Extra HTTP/gRPC header in key=value format (repeatable)")
	_ = cmd.MarkFlagRequired("type")
	_ = cmd.MarkFlagRequired("url")
	return cmd
}

func (a *appContext) newDestListCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "list",
		Short: "List configured destinations",
		RunE: func(cmd *cobra.Command, _ []string) error {
			return a.withEngine(cmd, func(eng *engine.Engine) error {
				dests, err := eng.ListDestinations(cmd.Context())
				if err != nil {
					return err
				}
				if a.opts.JSONOutput {
					return a.printJSON(cmd, dests)
				}
				if len(dests) == 0 {
					fmt.Fprintln(cmd.OutOrStdout(), "No destinations configured.")
					return nil
				}
				tw := tabwriter.NewWriter(cmd.OutOrStdout(), 0, 2, 2, ' ', 0)
				fmt.Fprintln(tw, "NAME\tTYPE\tPROTOCOL\tAUTH\tURL\tRIVER LABEL")
				for _, d := range dests {
					fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\n", d.Name, d.Type, d.Protocol, d.AuthType, d.URL, d.RiverLabel)
				}
				return tw.Flush()
			})
		},
	}
}

func (a *appContext) newDestShowCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "show <name>",
		Short: "Show destination details",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return a.withEngine(cmd, func(eng *engine.Engine) error {
				d, err := eng.GetDestination(cmd.Context(), args[0])
				if err != nil {
					return err
				}
				return a.printJSON(cmd, d)
			})
		},
	}
}

func (a *appContext) newDestEditCmd() *cobra.Command {
	var url, proto, auth, username, secretFile string
	var secretStdin, tlsInsecure bool
	var headers []string

	cmd := &cobra.Command{
		Use:   "edit <name>",
		Short: "Update an existing destination",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			var hdrs map[string]string
			if cmd.Flags().Changed("header") {
				var err error
				hdrs, err = parseKeyValueSlice(headers)
				if err != nil {
					return err
				}
			}
			secretVal, err := readSecretValue(cmd, secretStdin, secretFile, false)
			if err != nil {
				return err
			}
			return a.withEngine(cmd, func(eng *engine.Engine) error {
				existing, err := eng.GetDestination(cmd.Context(), args[0])
				if err != nil {
					return err
				}
				insec := existing.TLSInsecure
				if cmd.Flags().Changed("tls-insecure") {
					insec = tlsInsecure
				}
				d, err := eng.EditDestination(cmd.Context(), engine.DestinationInput{
					Name:        args[0],
					URL:         url,
					Protocol:    model.OTLPProtocol(proto),
					AuthType:    model.AuthType(auth),
					Username:    username,
					SecretValue: secretVal,
					TLSInsecure: insec,
					Headers:     hdrs,
				})
				if err != nil {
					return err
				}
				if a.opts.JSONOutput {
					return a.printJSON(cmd, d)
				}
				fmt.Fprintf(cmd.OutOrStdout(), "Updated destination %q.\n", d.Name)
				return nil
			})
		},
	}
	cmd.Flags().StringVar(&url, "url", "", "New endpoint URL")
	cmd.Flags().StringVar(&proto, "protocol", "", "New OTLP protocol (grpc or http)")
	cmd.Flags().StringVar(&auth, "auth", "", "New auth type (none, basic, or bearer)")
	cmd.Flags().StringVar(&username, "username", "", "New username for basic auth")
	cmd.Flags().BoolVar(&secretStdin, "secret-stdin", false, "Read replacement secret from stdin")
	cmd.Flags().StringVar(&secretFile, "secret-file", "", "Read replacement secret from file")
	cmd.Flags().BoolVar(&tlsInsecure, "tls-insecure", false, "Skip TLS verification")
	cmd.Flags().StringArrayVar(&headers, "header", nil, "Replace headers (key=value, repeatable)")
	return cmd
}

func (a *appContext) newDestRemoveCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "remove <name>",
		Short: "Remove a destination (if not referenced by any integration)",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return a.withEngine(cmd, func(eng *engine.Engine) error {
				if err := eng.RemoveDestination(cmd.Context(), args[0]); err != nil {
					return err
				}
				fmt.Fprintf(cmd.OutOrStdout(), "Removed destination %q.\n", args[0])
				return nil
			})
		},
	}
}

func (a *appContext) newDestRotateSecretCmd() *cobra.Command {
	var secretStdin bool
	var secretFile string
	cmd := &cobra.Command{
		Use:   "rotate-secret <name>",
		Short: "Rotate a destination's secret file in place (no River re-render required)",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			val, err := readSecretValue(cmd, secretStdin, secretFile, true)
			if err != nil {
				return err
			}
			return a.withEngine(cmd, func(eng *engine.Engine) error {
				d, err := eng.RotateDestinationSecret(cmd.Context(), args[0], val)
				if err != nil {
					return err
				}
				if a.opts.JSONOutput {
					return a.printJSON(cmd, d)
				}
				fmt.Fprintf(cmd.OutOrStdout(), "Rotated secret for %q at %s.\n", d.Name, d.SecretPath)
				return nil
			})
		},
	}
	cmd.Flags().BoolVar(&secretStdin, "secret-stdin", false, "Read new secret value from stdin")
	cmd.Flags().StringVar(&secretFile, "secret-file", "", "Read new secret value from file")
	return cmd
}
