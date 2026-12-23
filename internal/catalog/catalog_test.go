package catalog

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/grafana/alloy/syntax/parser"

	"github.com/dvargas1/forge/internal/model"
)

func assertValidRiver(t *testing.T, label, src string) {
	t.Helper()
	if _, err := parser.ParseFile(label+".alloy", []byte(src)); err != nil {
		t.Fatalf("%s generated invalid River:\n%s\nerror: %v", label, src, err)
	}
}

func TestRenderDestinationsValidRiver(t *testing.T) {
	dests := []model.Destination{
		{
			Name:       "prom-none",
			RiverLabel: "prom_none",
			Type:       model.DestinationPrometheus,
			URL:        "http://127.0.0.1:9090/api/v1/write",
			AuthType:   model.AuthNone,
		},
		{
			Name:        "prom-basic",
			RiverLabel:  "prom_basic",
			Type:        model.DestinationPrometheus,
			URL:         "https://mimir.example.com/api/v1/push",
			AuthType:    model.AuthBasic,
			Username:    "tenant1",
			SecretPath:  "/etc/alloy/secrets/prom-basic.secret",
			TLSInsecure: true,
			Headers:     map[string]string{"X-Scope-OrgID": "prod"},
		},
		{
			Name:       "loki-bearer",
			RiverLabel: "loki_bearer",
			Type:       model.DestinationLoki,
			URL:        "https://loki.example.com/loki/api/v1/push",
			AuthType:   model.AuthBearer,
			SecretPath: "/etc/alloy/secrets/loki-bearer.secret",
		},
		{
			Name:       "otlp-grpc-basic",
			RiverLabel: "otlp_grpc",
			Type:       model.DestinationOTLP,
			Protocol:   model.OTLPGRPC,
			URL:        "tempo.example.com:4317",
			AuthType:   model.AuthBasic,
			Username:   "otlp-user",
			SecretPath: "/etc/alloy/secrets/otlp-grpc-basic.secret",
		},
		{
			Name:        "otlp-http-bearer",
			RiverLabel:  "otlp_http",
			Type:        model.DestinationOTLP,
			Protocol:    model.OTLPHTTP,
			URL:         "https://otlp.example.com",
			AuthType:    model.AuthBearer,
			SecretPath:  "/etc/alloy/secrets/otlp-http-bearer.secret",
			TLSInsecure: true,
			Headers:     map[string]string{"X-Tenant": "core"},
		},
	}

	for _, d := range dests {
		t.Run(d.Name, func(t *testing.T) {
			out, err := RenderDestination(d)
			if err != nil {
				t.Fatalf("RenderDestination(%s) failed: %v", d.Name, err)
			}
			assertValidRiver(t, d.Name, out)
			if d.Type == model.DestinationOTLP && d.AuthType == model.AuthBasic && !strings.Contains(out, "client_auth") {
				t.Fatalf("expected client_auth block in otelcol.auth.basic, got:\n%s", out)
			}
			if d.Type == model.DestinationOTLP && d.AuthType == model.AuthBearer && !strings.Contains(out, "is_secret = true") {
				t.Fatalf("expected local.file with is_secret = true for otlp bearer auth, got:\n%s", out)
			}
		})
	}
}

func TestRenderIntegrationsValidRiver(t *testing.T) {
	reg := DefaultRegistry()
	destMap := map[string]model.Destination{
		"prom": {Name: "prom", RiverLabel: "prom", Type: model.DestinationPrometheus, URL: "http://prom/write", AuthType: model.AuthNone},
		"loki": {Name: "loki", RiverLabel: "loki", Type: model.DestinationLoki, URL: "http://loki/push", AuthType: model.AuthNone},
		"otlp": {Name: "otlp", RiverLabel: "otlp", Type: model.DestinationOTLP, Protocol: model.OTLPGRPC, URL: "otlp:4317", AuthType: model.AuthNone},
	}
	ctx := RenderContext{
		LookupDestination: func(name string) (*model.Destination, bool) {
			d, ok := destMap[name]
			if !ok {
				return nil, false
			}
			return &d, true
		},
	}

	cases := []struct {
		name  string
		integ model.Integration
		want  []string
	}{
		{
			name: "host-metrics",
			integ: model.Integration{
				Name:   "linux-host",
				Type:   "host-metrics",
				Params: json.RawMessage(`{"destination":"prom","scrape_interval":"30s","enable_collectors":["systemd"],"include_exporter_metrics":true,"job_name":"node"}`),
			},
			want: []string{"prometheus.exporter.unix", "prometheus.scrape", "prometheus.remote_write.prom.receiver"},
		},
		{
			name: "metrics-scrape",
			integ: model.Integration{
				Name:   "api",
				Type:   "metrics-scrape",
				Params: json.RawMessage(`{"destination":"prom","targets":["127.0.0.1:8080","127.0.0.1:8081"],"metrics_path":"/stats","scheme":"https","labels":{"env":"prod"},"auth_type":"bearer","secret_path":"/etc/alloy/secrets/api.secret","tls_insecure":true}`),
			},
			want: []string{"prometheus.scrape", "bearer_token_file", "insecure_skip_verify"},
		},
		{
			name: "logs-file",
			integ: model.Integration{
				Name:   "nginx",
				Type:   "logs",
				Params: json.RawMessage(`{"destination":"loki","source":"file","paths":["/var/log/nginx/*.log"],"exclude_paths":["*.gz"],"labels":{"app":"nginx"}}`),
			},
			want: []string{"local.file_match", "loki.source.file", "loki.write.loki.receiver"},
		},
		{
			name: "logs-journal",
			integ: model.Integration{
				Name:   "sys",
				Type:   "logs",
				Params: json.RawMessage(`{"destination":"loki","source":"journal","matches":"_SYSTEMD_UNIT=ssh.service","max_age":"12h","format_as_json":true,"labels":{"env":"dev"}}`),
			},
			want: []string{"loki.source.journal", "format_as_json = true", "loki.write.loki.receiver"},
		},
		{
			name: "otlp-direct",
			integ: model.Integration{
				Name:   "apps",
				Type:   "otlp-receiver",
				Params: json.RawMessage(`{"grpc_endpoint":"0.0.0.0:4317","http_endpoint":"0.0.0.0:4318","destination":"otlp","batch_timeout":"5s","send_batch_size":512}`),
			},
			want: []string{"otelcol.receiver.otlp", "otelcol.processor.batch", "otelcol.exporter.otlp.otlp.input"},
		},
		{
			name: "otlp-bridged",
			integ: model.Integration{
				Name:   "mixed",
				Type:   "otlp-receiver",
				Params: json.RawMessage(`{"grpc_endpoint":"127.0.0.1:4317","metrics_destination":"prom","logs_destination":"loki","traces_destination":"otlp"}`),
			},
			want: []string{"otelcol.exporter.prometheus", "otelcol.exporter.loki", "prometheus.remote_write.prom.receiver", "loki.write.loki.receiver"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			typ, ok := reg.Get(tc.integ.Type)
			if !ok {
				t.Fatalf("missing type %s", tc.integ.Type)
			}
			if err := typ.Validate(tc.integ.Params, ctx.LookupDestination); err != nil {
				t.Fatalf("Validate failed: %v", err)
			}
			out, err := typ.Render(tc.integ, ctx)
			if err != nil {
				t.Fatalf("Render failed: %v", err)
			}
			assertValidRiver(t, tc.name, out)
			for _, w := range tc.want {
				if !strings.Contains(out, w) {
					t.Errorf("expected output to contain %q, got:\n%s", w, out)
				}
			}
		})
	}
}

func TestValidationErrors(t *testing.T) {
	reg := DefaultRegistry()
	lookup := func(name string) (*model.Destination, bool) {
		if name == "prom" {
			return &model.Destination{Name: "prom", Type: model.DestinationPrometheus}, true
		}
		return nil, false
	}

	logsType, _ := reg.Get("logs")
	if err := logsType.Validate(json.RawMessage(`{"destination":"prom","source":"journal"}`), lookup); err == nil {
		t.Fatal("expected wrong destination type error for logs")
	}
	if err := logsType.Validate(json.RawMessage(`{"destination":"missing","source":"journal"}`), lookup); err == nil {
		t.Fatal("expected missing destination error")
	}

	scrapeType, _ := reg.Get("metrics-scrape")
	if err := scrapeType.Validate(json.RawMessage(`{"destination":"prom","targets":[]}`), lookup); err == nil {
		t.Fatal("expected empty targets error")
	}

	otlpType, _ := reg.Get("otlp-receiver")
	if err := otlpType.Validate(json.RawMessage(`{"destination":"prom"}`), lookup); err == nil {
		t.Fatal("expected invalid otlp default destination error")
	}
	if err := otlpType.Validate(json.RawMessage(`{"grpc_endpoint":"","http_endpoint":"","metrics_destination":"prom"}`), lookup); err == nil {
		t.Fatal("expected missing endpoint error")
	}
}
