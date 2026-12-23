package catalog

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/dvargas1/forge/internal/model"
)

// OTLPReceiverParams configures an OTLP receiver with batch processor and optional Prometheus/Loki bridges.
type OTLPReceiverParams struct {
	GRPCEndpoint       string `json:"grpc_endpoint,omitempty"`
	HTTPEndpoint       string `json:"http_endpoint,omitempty"`
	Destination        string `json:"destination,omitempty"`
	MetricsDestination string `json:"metrics_destination,omitempty"`
	LogsDestination    string `json:"logs_destination,omitempty"`
	TracesDestination  string `json:"traces_destination,omitempty"`
	BatchTimeout       string `json:"batch_timeout,omitempty"`
	SendBatchSize      int    `json:"send_batch_size,omitempty"`
}

// OTLPReceiverType implements the v1 otlp-receiver catalog integration.
type OTLPReceiverType struct{}

func (t *OTLPReceiverType) Name() string { return "otlp-receiver" }

func (t *OTLPReceiverType) Description() string {
	return "Receive OTLP (gRPC/HTTP), batch, and route to OTLP/Prometheus/Loki destinations"
}

func (t *OTLPReceiverType) Schema() []ParamSpec {
	return []ParamSpec{
		{Name: "grpc_endpoint", Type: "string", Default: "127.0.0.1:4317", Description: "gRPC listen address (empty to disable)"},
		{Name: "http_endpoint", Type: "string", Default: "127.0.0.1:4318", Description: "HTTP listen address (empty to disable)"},
		{Name: "destination", Type: "string", Description: "Default OTLP destination for all signals"},
		{Name: "metrics_destination", Type: "string", Description: "Metrics destination override (otlp or prometheus)"},
		{Name: "logs_destination", Type: "string", Description: "Logs destination override (otlp or loki)"},
		{Name: "traces_destination", Type: "string", Description: "Traces destination override (otlp)"},
		{Name: "batch_timeout", Type: "duration", Description: "Batch processor timeout"},
		{Name: "send_batch_size", Type: "int", Description: "Batch processor send_batch_size"},
	}
}

func (t *OTLPReceiverType) resolveSignals(p OTLPReceiverParams) (metrics, logs, traces string) {
	metrics = p.MetricsDestination
	if metrics == "" {
		metrics = p.Destination
	}
	logs = p.LogsDestination
	if logs == "" {
		logs = p.Destination
	}
	traces = p.TracesDestination
	if traces == "" {
		traces = p.Destination
	}
	return metrics, logs, traces
}

func (t *OTLPReceiverType) Validate(raw json.RawMessage, lookup DestinationLookup) error {
	var p OTLPReceiverParams
	if err := decodeStrict(raw, &p); err != nil {
		return err
	}
	if p.GRPCEndpoint == "" && p.HTTPEndpoint == "" {
		return fmt.Errorf("otlp-receiver requires at least one of grpc_endpoint or http_endpoint")
	}
	if p.BatchTimeout != "" {
		if _, err := time.ParseDuration(p.BatchTimeout); err != nil {
			return fmt.Errorf("invalid batch_timeout %q: %w", p.BatchTimeout, err)
		}
	}
	if p.SendBatchSize < 0 {
		return fmt.Errorf("send_batch_size must be >= 0")
	}
	if p.Destination != "" {
		if _, err := requireDestination(p.Destination, lookup, model.DestinationOTLP); err != nil {
			return err
		}
	}
	metricsDest, logsDest, tracesDest := t.resolveSignals(p)
	if metricsDest == "" && logsDest == "" && tracesDest == "" {
		return fmt.Errorf("otlp-receiver requires destination or at least one signal destination")
	}
	if metricsDest != "" {
		if _, err := requireDestination(metricsDest, lookup, model.DestinationOTLP, model.DestinationPrometheus); err != nil {
			return fmt.Errorf("metrics_destination: %w", err)
		}
	}
	if logsDest != "" {
		if _, err := requireDestination(logsDest, lookup, model.DestinationOTLP, model.DestinationLoki); err != nil {
			return fmt.Errorf("logs_destination: %w", err)
		}
	}
	if tracesDest != "" {
		if _, err := requireDestination(tracesDest, lookup, model.DestinationOTLP); err != nil {
			return fmt.Errorf("traces_destination: %w", err)
		}
	}
	return nil
}

func (t *OTLPReceiverType) ReferencedDestinations(raw json.RawMessage) ([]string, error) {
	var p OTLPReceiverParams
	if err := decodeStrict(raw, &p); err != nil {
		return nil, err
	}
	seen := make(map[string]struct{})
	var refs []string
	for _, name := range []string{p.Destination, p.MetricsDestination, p.LogsDestination, p.TracesDestination} {
		if name == "" {
			continue
		}
		if _, ok := seen[name]; !ok {
			seen[name] = struct{}{}
			refs = append(refs, name)
		}
	}
	return refs, nil
}

func (t *OTLPReceiverType) Render(integ model.Integration, ctx RenderContext) (string, error) {
	var p OTLPReceiverParams
	if err := decodeStrict(integ.Params, &p); err != nil {
		return "", err
	}
	if err := t.Validate(integ.Params, ctx.LookupDestination); err != nil {
		return "", err
	}

	rcvLabel := model.SanitizeRiverLabel("forge_otlp_in", integ.Name)
	batchLabel := model.SanitizeRiverLabel("forge_otlp_batch", integ.Name)
	promBridgeLabel := model.SanitizeRiverLabel("forge_otlp_prom", integ.Name)
	lokiBridgeLabel := model.SanitizeRiverLabel("forge_otlp_loki", integ.Name)

	metricsName, logsName, tracesName := t.resolveSignals(p)

	var bridges strings.Builder
	var metricsOut, logsOut, tracesOut string

	if metricsName != "" {
		d, _ := ctx.LookupDestination(metricsName)
		if d.Type == model.DestinationPrometheus {
			fmt.Fprintf(&bridges, "\notelcol.exporter.prometheus %s {\n", quoteRiver(promBridgeLabel))
			fmt.Fprintf(&bridges, "  forward_to = [%s]\n", DestinationReceiverExpr(*d))
			bridges.WriteString("}\n")
			metricsOut = fmt.Sprintf("otelcol.exporter.prometheus.%s.input", promBridgeLabel)
		} else {
			metricsOut = DestinationReceiverExpr(*d)
		}
	}
	if logsName != "" {
		d, _ := ctx.LookupDestination(logsName)
		if d.Type == model.DestinationLoki {
			fmt.Fprintf(&bridges, "\notelcol.exporter.loki %s {\n", quoteRiver(lokiBridgeLabel))
			fmt.Fprintf(&bridges, "  forward_to = [%s]\n", DestinationReceiverExpr(*d))
			bridges.WriteString("}\n")
			logsOut = fmt.Sprintf("otelcol.exporter.loki.%s.input", lokiBridgeLabel)
		} else {
			logsOut = DestinationReceiverExpr(*d)
		}
	}
	if tracesName != "" {
		d, _ := ctx.LookupDestination(tracesName)
		tracesOut = DestinationReceiverExpr(*d)
	}

	var b strings.Builder
	fmt.Fprintf(&b, "otelcol.receiver.otlp %s {\n", quoteRiver(rcvLabel))
	if p.GRPCEndpoint != "" {
		b.WriteString("  grpc {\n")
		fmt.Fprintf(&b, "    endpoint = %s\n", quoteRiver(p.GRPCEndpoint))
		b.WriteString("  }\n")
	}
	if p.HTTPEndpoint != "" {
		b.WriteString("  http {\n")
		fmt.Fprintf(&b, "    endpoint = %s\n", quoteRiver(p.HTTPEndpoint))
		b.WriteString("  }\n")
	}
	b.WriteString("\n  output {\n")
	batchInput := fmt.Sprintf("otelcol.processor.batch.%s.input", batchLabel)
	if metricsOut != "" {
		fmt.Fprintf(&b, "    metrics = [%s]\n", batchInput)
	}
	if logsOut != "" {
		fmt.Fprintf(&b, "    logs    = [%s]\n", batchInput)
	}
	if tracesOut != "" {
		fmt.Fprintf(&b, "    traces  = [%s]\n", batchInput)
	}
	b.WriteString("  }\n")
	b.WriteString("}\n\n")

	fmt.Fprintf(&b, "otelcol.processor.batch %s {\n", quoteRiver(batchLabel))
	if p.BatchTimeout != "" {
		fmt.Fprintf(&b, "  timeout         = %s\n", quoteRiver(p.BatchTimeout))
	}
	if p.SendBatchSize > 0 {
		fmt.Fprintf(&b, "  send_batch_size = %d\n", p.SendBatchSize)
	}
	if p.BatchTimeout != "" || p.SendBatchSize > 0 {
		b.WriteString("\n")
	}
	b.WriteString("  output {\n")
	if metricsOut != "" {
		fmt.Fprintf(&b, "    metrics = [%s]\n", metricsOut)
	}
	if logsOut != "" {
		fmt.Fprintf(&b, "    logs    = [%s]\n", logsOut)
	}
	if tracesOut != "" {
		fmt.Fprintf(&b, "    traces  = [%s]\n", tracesOut)
	}
	b.WriteString("  }\n")
	b.WriteString("}\n")
	if bridges.Len() > 0 {
		b.WriteString(bridges.String())
	}
	return b.String(), nil
}
