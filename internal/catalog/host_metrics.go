package catalog

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/dvargas1/forge/internal/model"
)

// HostMetricsParams configures the host-metrics integration (prometheus.exporter.unix).
type HostMetricsParams struct {
	Destination            string   `json:"destination"`
	ScrapeInterval         string   `json:"scrape_interval,omitempty"`
	EnableCollectors       []string `json:"enable_collectors,omitempty"`
	DisableCollectors      []string `json:"disable_collectors,omitempty"`
	SetCollectors          []string `json:"set_collectors,omitempty"`
	IncludeExporterMetrics bool     `json:"include_exporter_metrics,omitempty"`
	JobName                string   `json:"job_name,omitempty"`
}

// HostMetricsType implements the v1 host-metrics catalog integration.
type HostMetricsType struct{}

func (t *HostMetricsType) Name() string { return "host-metrics" }

func (t *HostMetricsType) Description() string {
	return "Collect Linux host metrics via prometheus.exporter.unix"
}

func (t *HostMetricsType) Schema() []ParamSpec {
	return []ParamSpec{
		{Name: "destination", Type: "string", Required: true, Description: "Prometheus destination name"},
		{Name: "scrape_interval", Type: "duration", Default: "60s", Description: "Scrape interval"},
		{Name: "enable_collectors", Type: "list(string)", Description: "Additional unix collectors to enable"},
		{Name: "disable_collectors", Type: "list(string)", Description: "Unix collectors to disable"},
		{Name: "set_collectors", Type: "list(string)", Description: "Explicit collector set overriding defaults"},
		{Name: "include_exporter_metrics", Type: "bool", Default: "false", Description: "Expose exporter self metrics"},
		{Name: "job_name", Type: "string", Description: "Optional Prometheus job label"},
	}
}

func (t *HostMetricsType) Validate(raw json.RawMessage, lookup DestinationLookup) error {
	var p HostMetricsParams
	if err := decodeStrict(raw, &p); err != nil {
		return err
	}
	if _, err := requireDestination(p.Destination, lookup, model.DestinationPrometheus); err != nil {
		return err
	}
	if p.ScrapeInterval != "" {
		if _, err := time.ParseDuration(p.ScrapeInterval); err != nil {
			return fmt.Errorf("invalid scrape_interval %q: %w", p.ScrapeInterval, err)
		}
	}
	return nil
}

func (t *HostMetricsType) ReferencedDestinations(raw json.RawMessage) ([]string, error) {
	var p HostMetricsParams
	if err := decodeStrict(raw, &p); err != nil {
		return nil, err
	}
	if p.Destination == "" {
		return nil, nil
	}
	return []string{p.Destination}, nil
}

func (t *HostMetricsType) Render(integ model.Integration, ctx RenderContext) (string, error) {
	var p HostMetricsParams
	if err := decodeStrict(integ.Params, &p); err != nil {
		return "", err
	}
	dest, err := requireDestination(p.Destination, ctx.LookupDestination, model.DestinationPrometheus)
	if err != nil {
		return "", err
	}
	interval := p.ScrapeInterval
	if interval == "" {
		interval = "60s"
	}
	expLabel := model.SanitizeRiverLabel("forge_host", integ.Name)
	scrapeLabel := model.SanitizeRiverLabel("forge_host_scrape", integ.Name)

	var b strings.Builder
	fmt.Fprintf(&b, "prometheus.exporter.unix %s {\n", quoteRiver(expLabel))
	if len(p.SetCollectors) > 0 {
		fmt.Fprintf(&b, "  set_collectors = %s\n", formatStringSlice(p.SetCollectors))
	}
	if len(p.EnableCollectors) > 0 {
		fmt.Fprintf(&b, "  enable_collectors = %s\n", formatStringSlice(p.EnableCollectors))
	}
	if len(p.DisableCollectors) > 0 {
		fmt.Fprintf(&b, "  disable_collectors = %s\n", formatStringSlice(p.DisableCollectors))
	}
	if p.IncludeExporterMetrics {
		b.WriteString("  include_exporter_metrics = true\n")
	}
	b.WriteString("}\n\n")

	fmt.Fprintf(&b, "prometheus.scrape %s {\n", quoteRiver(scrapeLabel))
	fmt.Fprintf(&b, "  targets         = prometheus.exporter.unix.%s.targets\n", expLabel)
	fmt.Fprintf(&b, "  forward_to      = [%s]\n", DestinationReceiverExpr(*dest))
	fmt.Fprintf(&b, "  scrape_interval = %s\n", quoteRiver(interval))
	if p.JobName != "" {
		fmt.Fprintf(&b, "  job_name        = %s\n", quoteRiver(p.JobName))
	}
	b.WriteString("}\n")
	return b.String(), nil
}
