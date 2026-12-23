package catalog

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/dvargas1/forge/internal/model"
)

// MetricsScrapeParams configures a generic HTTP /metrics Prometheus scrape integration.
type MetricsScrapeParams struct {
	Destination    string            `json:"destination"`
	Targets        []string          `json:"targets"`
	MetricsPath    string            `json:"metrics_path,omitempty"`
	ScrapeInterval string            `json:"scrape_interval,omitempty"`
	Scheme         string            `json:"scheme,omitempty"`
	JobName        string            `json:"job_name,omitempty"`
	Labels         map[string]string `json:"labels,omitempty"`
	AuthType       model.AuthType    `json:"auth_type,omitempty"`
	Username       string            `json:"username,omitempty"`
	SecretPath     string            `json:"secret_path,omitempty"`
	TLSInsecure    bool              `json:"tls_insecure,omitempty"`
}

// MetricsScrapeType implements the v1 metrics-scrape catalog integration.
type MetricsScrapeType struct{}

func (t *MetricsScrapeType) Name() string { return "metrics-scrape" }

func (t *MetricsScrapeType) Description() string {
	return "Scrape generic HTTP/HTTPS Prometheus /metrics endpoints"
}

func (t *MetricsScrapeType) Schema() []ParamSpec {
	return []ParamSpec{
		{Name: "destination", Type: "string", Required: true, Description: "Prometheus destination name"},
		{Name: "targets", Type: "list(string)", Required: true, Description: "Target host:port addresses"},
		{Name: "metrics_path", Type: "string", Default: "/metrics", Description: "HTTP path for metrics"},
		{Name: "scrape_interval", Type: "duration", Default: "30s", Description: "Scrape interval"},
		{Name: "scheme", Type: "string", Default: "http", Description: "http or https"},
		{Name: "job_name", Type: "string", Description: "Prometheus job label (defaults to integration name)"},
		{Name: "labels", Type: "map(string)", Description: "Extra static target labels"},
		{Name: "auth_type", Type: "string", Default: "none", Description: "none, basic, or bearer"},
		{Name: "username", Type: "string", Description: "Username for basic auth"},
		{Name: "secret_path", Type: "string", Description: "Path to secret file for basic/bearer auth"},
		{Name: "tls_insecure", Type: "bool", Default: "false", Description: "Skip TLS certificate verification"},
	}
}

func (t *MetricsScrapeType) Validate(raw json.RawMessage, lookup DestinationLookup) error {
	var p MetricsScrapeParams
	if err := decodeStrict(raw, &p); err != nil {
		return err
	}
	if _, err := requireDestination(p.Destination, lookup, model.DestinationPrometheus); err != nil {
		return err
	}
	if len(p.Targets) == 0 {
		return fmt.Errorf("metrics-scrape requires at least one target")
	}
	for _, tgt := range p.Targets {
		if strings.TrimSpace(tgt) == "" {
			return fmt.Errorf("metrics-scrape target must not be empty")
		}
	}
	if p.ScrapeInterval != "" {
		if _, err := time.ParseDuration(p.ScrapeInterval); err != nil {
			return fmt.Errorf("invalid scrape_interval %q: %w", p.ScrapeInterval, err)
		}
	}
	if p.Scheme != "" && p.Scheme != "http" && p.Scheme != "https" {
		return fmt.Errorf("invalid scheme %q (expected http or https)", p.Scheme)
	}
	if err := model.ValidateAuthType(p.AuthType); err != nil {
		return err
	}
	if p.AuthType == model.AuthBasic && (p.Username == "" || p.SecretPath == "") {
		return fmt.Errorf("basic auth requires username and secret_path")
	}
	if p.AuthType == model.AuthBearer && p.SecretPath == "" {
		return fmt.Errorf("bearer auth requires secret_path")
	}
	return nil
}

func (t *MetricsScrapeType) ReferencedDestinations(raw json.RawMessage) ([]string, error) {
	var p MetricsScrapeParams
	if err := decodeStrict(raw, &p); err != nil {
		return nil, err
	}
	if p.Destination == "" {
		return nil, nil
	}
	return []string{p.Destination}, nil
}

func (t *MetricsScrapeType) Render(integ model.Integration, ctx RenderContext) (string, error) {
	var p MetricsScrapeParams
	if err := decodeStrict(integ.Params, &p); err != nil {
		return "", err
	}
	dest, err := requireDestination(p.Destination, ctx.LookupDestination, model.DestinationPrometheus)
	if err != nil {
		return "", err
	}
	interval := p.ScrapeInterval
	if interval == "" {
		interval = "30s"
	}
	metricsPath := p.MetricsPath
	if metricsPath == "" {
		metricsPath = "/metrics"
	}
	scheme := p.Scheme
	if scheme == "" {
		scheme = "http"
	}
	jobName := p.JobName
	if jobName == "" {
		jobName = integ.Name
	}
	scrapeLabel := model.SanitizeRiverLabel("forge_scrape", integ.Name)

	var b strings.Builder
	fmt.Fprintf(&b, "prometheus.scrape %s {\n", quoteRiver(scrapeLabel))
	b.WriteString("  targets = [\n")
	for _, tgt := range p.Targets {
		if len(p.Labels) == 0 {
			fmt.Fprintf(&b, "    { \"__address__\" = %s },\n", quoteRiver(tgt))
		} else {
			b.WriteString("    {\n")
			fmt.Fprintf(&b, "      \"__address__\" = %s,\n", quoteRiver(tgt))
			writeStringMap(&b, "      ", p.Labels)
			b.WriteString("    },\n")
		}
	}
	b.WriteString("  ]\n")
	fmt.Fprintf(&b, "  forward_to      = [%s]\n", DestinationReceiverExpr(*dest))
	fmt.Fprintf(&b, "  job_name        = %s\n", quoteRiver(jobName))
	fmt.Fprintf(&b, "  metrics_path    = %s\n", quoteRiver(metricsPath))
	fmt.Fprintf(&b, "  scrape_interval = %s\n", quoteRiver(interval))
	fmt.Fprintf(&b, "  scheme          = %s\n", quoteRiver(scheme))

	switch p.AuthType {
	case model.AuthBasic:
		b.WriteString("\n  basic_auth {\n")
		fmt.Fprintf(&b, "    username      = %s\n", quoteRiver(p.Username))
		fmt.Fprintf(&b, "    password_file = %s\n", quoteRiver(p.SecretPath))
		b.WriteString("  }\n")
	case model.AuthBearer:
		fmt.Fprintf(&b, "  bearer_token_file = %s\n", quoteRiver(p.SecretPath))
	}
	if p.TLSInsecure {
		b.WriteString("\n  tls_config {\n")
		b.WriteString("    insecure_skip_verify = true\n")
		b.WriteString("  }\n")
	}
	b.WriteString("}\n")
	return b.String(), nil
}
