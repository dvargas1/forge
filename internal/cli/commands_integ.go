package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"text/tabwriter"

	"github.com/spf13/cobra"

	"github.com/dvargas1/forge/internal/catalog"
	"github.com/dvargas1/forge/internal/engine"
	"github.com/dvargas1/forge/internal/model"
)

func (a *appContext) newIntegrationCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:     "integration",
		Aliases: []string{"integ"},
		Short:   "Manage catalog integrations compiled to River",
	}
	cmd.AddCommand(
		a.newIntegTypesCmd(),
		a.newIntegAddCmd(),
		a.newIntegListCmd(),
		a.newIntegShowCmd(),
		a.newIntegEditCmd(),
		a.newIntegRemoveCmd(),
	)
	return cmd
}

func (a *appContext) newIntegTypesCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "types",
		Short: "List available v1 catalog integration types and their schemas",
		RunE: func(cmd *cobra.Command, _ []string) error {
			reg := catalog.DefaultRegistry()
			types := reg.List()
			if a.opts.JSONOutput {
				type typeInfo struct {
					Name        string              `json:"name"`
					Description string              `json:"description"`
					Schema      []catalog.ParamSpec `json:"schema"`
				}
				out := make([]typeInfo, 0, len(types))
				for _, t := range types {
					out = append(out, typeInfo{Name: t.Name(), Description: t.Description(), Schema: t.Schema()})
				}
				return a.printJSON(cmd, out)
			}
			tw := tabwriter.NewWriter(cmd.OutOrStdout(), 0, 2, 2, ' ', 0)
			fmt.Fprintln(tw, "TYPE\tDESCRIPTION")
			for _, t := range types {
				fmt.Fprintf(tw, "%s\t%s\n", t.Name(), t.Description())
			}
			return tw.Flush()
		},
	}
}

type integFlags struct {
	integType         string
	destination       string
	interval          string
	targets           []string
	metricsPath       string
	scheme            string
	jobName           string
	source            string
	paths             []string
	excludePaths      []string
	matches           string
	maxAge            string
	formatAsJSON      bool
	grpcEndpoint      string
	httpEndpoint      string
	metricsDest       string
	logsDest          string
	tracesDest        string
	batchTimeout      string
	sendBatchSize     int
	enableCollectors  []string
	disableCollectors []string
	includeExpMetrics bool
	labels            []string
	authType          string
	username          string
	secretFile        string
	secretStdin       bool
	tlsInsecure       bool
	paramsJSON        string
	paramsFile        string
	enabled           bool
	targetExpr        string
}

func (f *integFlags) bind(cmd *cobra.Command, includeType bool) {
	fl := cmd.Flags()
	if includeType {
		fl.StringVar(&f.integType, "type", "", "Integration type: host-metrics, metrics-scrape, logs, or otlp-receiver (required)")
	}
	fl.StringVar(&f.destination, "destination", "", "Destination name")
	fl.StringVar(&f.interval, "interval", "", "Scrape interval (e.g. 30s, 60s)")
	fl.StringSliceVar(&f.targets, "targets", nil, "Target host:port addresses for metrics-scrape")
	fl.StringVar(&f.metricsPath, "metrics-path", "", "HTTP metrics path for metrics-scrape")
	fl.StringVar(&f.scheme, "scheme", "", "Scheme (http or https) for metrics-scrape")
	fl.StringVar(&f.jobName, "job-name", "", "Prometheus job label override")
	fl.StringVar(&f.source, "source", "", "Logs source: file or journal")
	fl.StringSliceVar(&f.paths, "paths", nil, "File globs for logs source=file")
	fl.StringSliceVar(&f.excludePaths, "exclude-paths", nil, "Excluded file globs for logs source=file")
	fl.StringVar(&f.matches, "matches", "", "Journal field match expression for logs source=journal")
	fl.StringVar(&f.maxAge, "max-age", "", "Oldest relative journal entry age for logs source=journal")
	fl.BoolVar(&f.formatAsJSON, "format-as-json", false, "Emit journal entries as JSON")
	fl.StringVar(&f.grpcEndpoint, "grpc-endpoint", "", "OTLP gRPC listen address")
	fl.StringVar(&f.httpEndpoint, "http-endpoint", "", "OTLP HTTP listen address")
	fl.StringVar(&f.metricsDest, "metrics-dest", "", "OTLP metrics destination override (otlp or prometheus)")
	fl.StringVar(&f.logsDest, "logs-dest", "", "OTLP logs destination override (otlp or loki)")
	fl.StringVar(&f.tracesDest, "traces-dest", "", "OTLP traces destination override (otlp)")
	fl.StringVar(&f.batchTimeout, "batch-timeout", "", "OTLP batch processor timeout")
	fl.IntVar(&f.sendBatchSize, "send-batch-size", 0, "OTLP batch processor send_batch_size")
	fl.StringSliceVar(&f.enableCollectors, "enable-collector", nil, "Extra unix collectors to enable (host-metrics)")
	fl.StringSliceVar(&f.disableCollectors, "disable-collector", nil, "Unix collectors to disable (host-metrics)")
	fl.BoolVar(&f.includeExpMetrics, "include-exporter-metrics", false, "Expose unix exporter self metrics")
	fl.StringArrayVar(&f.labels, "label", nil, "Static label in key=value format (repeatable)")
	fl.StringVar(&f.authType, "auth", "", "Auth type for metrics-scrape (none, basic, or bearer)")
	fl.StringVar(&f.username, "username", "", "Username for metrics-scrape basic auth")
	fl.StringVar(&f.secretFile, "secret-file", "", "Secret file path to write for metrics-scrape auth")
	fl.BoolVar(&f.secretStdin, "secret-stdin", false, "Read metrics-scrape secret from stdin")
	fl.BoolVar(&f.tlsInsecure, "tls-insecure", false, "Skip TLS verification for metrics-scrape")
	fl.StringVar(&f.paramsJSON, "params-json", "", "Raw JSON parameters (overrides typed flags)")
	fl.StringVar(&f.paramsFile, "params-file", "", "Path to JSON parameters file (overrides typed flags)")
	fl.BoolVar(&f.enabled, "enabled", true, "Whether integration is enabled")
	fl.StringVar(&f.targetExpr, "target-expr", "*", "Fleet target selector expression (used in v1.5)")
}

func (f *integFlags) buildParams(cmd *cobra.Command, integType string, integName string, eng *engine.Engine) (json.RawMessage, error) {
	if f.paramsJSON != "" && f.paramsFile != "" {
		return nil, errors.New("specify only one of --params-json or --params-file")
	}
	if f.paramsJSON != "" {
		return json.RawMessage(f.paramsJSON), nil
	}
	if f.paramsFile != "" {
		b, err := os.ReadFile(f.paramsFile)
		if err != nil {
			return nil, err
		}
		return json.RawMessage(b), nil
	}

	lbls, err := parseKeyValueSlice(f.labels)
	if err != nil {
		return nil, err
	}

	switch integType {
	case "host-metrics":
		p := catalog.HostMetricsParams{
			Destination:            f.destination,
			ScrapeInterval:         f.interval,
			EnableCollectors:       f.enableCollectors,
			DisableCollectors:      f.disableCollectors,
			IncludeExporterMetrics: f.includeExpMetrics,
			JobName:                f.jobName,
		}
		return json.Marshal(p)

	case "metrics-scrape":
		p := catalog.MetricsScrapeParams{
			Destination:    f.destination,
			Targets:        f.targets,
			MetricsPath:    f.metricsPath,
			ScrapeInterval: f.interval,
			Scheme:         f.scheme,
			JobName:        f.jobName,
			Labels:         lbls,
			AuthType:       model.AuthType(f.authType),
			Username:       f.username,
			TLSInsecure:    f.tlsInsecure,
		}
		if p.AuthType == model.AuthBasic || p.AuthType == model.AuthBearer {
			secVal, err := readSecretValue(cmd, f.secretStdin, f.secretFile, true)
			if err != nil {
				return nil, err
			}
			secPath, _, err := eng.Secrets().Write("integ-"+integName, secVal)
			if err != nil {
				return nil, err
			}
			p.SecretPath = secPath
		}
		return json.Marshal(p)

	case "logs":
		p := catalog.LogsParams{
			Destination:  f.destination,
			Source:       f.source,
			Paths:        f.paths,
			ExcludePaths: f.excludePaths,
			Matches:      f.matches,
			MaxAge:       f.maxAge,
			FormatAsJSON: f.formatAsJSON,
			Labels:       lbls,
		}
		return json.Marshal(p)

	case "otlp-receiver":
		grpcEp := f.grpcEndpoint
		httpEp := f.httpEndpoint
		if !cmd.Flags().Changed("grpc-endpoint") && !cmd.Flags().Changed("http-endpoint") {
			grpcEp = "127.0.0.1:4317"
			httpEp = "127.0.0.1:4318"
		}
		p := catalog.OTLPReceiverParams{
			GRPCEndpoint:       grpcEp,
			HTTPEndpoint:       httpEp,
			Destination:        f.destination,
			MetricsDestination: f.metricsDest,
			LogsDestination:    f.logsDest,
			TracesDestination:  f.tracesDest,
			BatchTimeout:       f.batchTimeout,
			SendBatchSize:      f.sendBatchSize,
		}
		return json.Marshal(p)

	default:
		return nil, fmt.Errorf("unknown integration type %q", integType)
	}
}

func (a *appContext) newIntegAddCmd() *cobra.Command {
	flags := &integFlags{}
	cmd := &cobra.Command{
		Use:   "add <name>",
		Short: "Add a catalog integration to desired state",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return a.withEngine(cmd, func(eng *engine.Engine) error {
				params, err := flags.buildParams(cmd, flags.integType, args[0], eng)
				if err != nil {
					return err
				}
				integ, err := eng.AddIntegration(cmd.Context(), &model.Integration{
					Name:       args[0],
					Type:       flags.integType,
					Enabled:    flags.enabled,
					TargetExpr: flags.targetExpr,
					Params:     params,
				})
				if err != nil {
					return err
				}
				if a.opts.JSONOutput {
					return a.printJSON(cmd, integ)
				}
				fmt.Fprintf(cmd.OutOrStdout(), "Added integration %q (type=%s, enabled=%v).\n", integ.Name, integ.Type, integ.Enabled)
				return nil
			})
		},
	}
	flags.bind(cmd, true)
	_ = cmd.MarkFlagRequired("type")
	return cmd
}

func (a *appContext) newIntegListCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "list",
		Short: "List configured integrations",
		RunE: func(cmd *cobra.Command, _ []string) error {
			return a.withEngine(cmd, func(eng *engine.Engine) error {
				integs, err := eng.ListIntegrations(cmd.Context())
				if err != nil {
					return err
				}
				if a.opts.JSONOutput {
					return a.printJSON(cmd, integs)
				}
				if len(integs) == 0 {
					fmt.Fprintln(cmd.OutOrStdout(), "No integrations configured.")
					return nil
				}
				tw := tabwriter.NewWriter(cmd.OutOrStdout(), 0, 2, 2, ' ', 0)
				fmt.Fprintln(tw, "NAME\tTYPE\tENABLED\tPARAMS")
				for _, i := range integs {
					fmt.Fprintf(tw, "%s\t%s\t%v\t%s\n", i.Name, i.Type, i.Enabled, string(i.Params))
				}
				return tw.Flush()
			})
		},
	}
}

func (a *appContext) newIntegShowCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "show <name>",
		Short: "Show integration details",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return a.withEngine(cmd, func(eng *engine.Engine) error {
				integ, err := eng.GetIntegration(cmd.Context(), args[0])
				if err != nil {
					return err
				}
				return a.printJSON(cmd, integ)
			})
		},
	}
}

func (a *appContext) newIntegEditCmd() *cobra.Command {
	flags := &integFlags{}
	cmd := &cobra.Command{
		Use:   "edit <name>",
		Short: "Update an existing integration",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return a.withEngine(cmd, func(eng *engine.Engine) error {
				existing, err := eng.GetIntegration(cmd.Context(), args[0])
				if err != nil {
					return err
				}
				var params json.RawMessage
				if flags.paramsJSON != "" || flags.paramsFile != "" || anyIntegParamChanged(cmd) {
					params, err = flags.buildParams(cmd, existing.Type, existing.Name, eng)
					if err != nil {
						return err
					}
				}
				var enabled *bool
				if cmd.Flags().Changed("enabled") {
					v := flags.enabled
					enabled = &v
				}
				var targetExpr *string
				if cmd.Flags().Changed("target-expr") {
					v := flags.targetExpr
					targetExpr = &v
				}
				updated, err := eng.EditIntegration(cmd.Context(), args[0], params, enabled, targetExpr)
				if err != nil {
					return err
				}
				if a.opts.JSONOutput {
					return a.printJSON(cmd, updated)
				}
				fmt.Fprintf(cmd.OutOrStdout(), "Updated integration %q.\n", updated.Name)
				return nil
			})
		},
	}
	flags.bind(cmd, false)
	return cmd
}

func anyIntegParamChanged(cmd *cobra.Command) bool {
	for _, name := range []string{
		"destination", "interval", "targets", "metrics-path", "scheme", "job-name",
		"source", "paths", "exclude-paths", "matches", "max-age", "format-as-json",
		"grpc-endpoint", "http-endpoint", "metrics-dest", "logs-dest", "traces-dest",
		"batch-timeout", "send-batch-size", "enable-collector", "disable-collector",
		"include-exporter-metrics", "label", "auth", "username", "secret-file",
		"secret-stdin", "tls-insecure",
	} {
		if cmd.Flags().Changed(name) {
			return true
		}
	}
	return false
}

func (a *appContext) newIntegRemoveCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "remove <name>",
		Short: "Remove an integration from desired state",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return a.withEngine(cmd, func(eng *engine.Engine) error {
				if err := eng.RemoveIntegration(cmd.Context(), args[0]); err != nil {
					return err
				}
				fmt.Fprintf(cmd.OutOrStdout(), "Removed integration %q.\n", args[0])
				return nil
			})
		},
	}
}
