package river

import (
	"strings"
	"testing"

	"github.com/dvargas1/forge/internal/catalog"
	"github.com/dvargas1/forge/internal/model"
)

func TestAnalyzeForAdoptionConservativeAndVerbatim(t *testing.T) {
	src := `// Keep this custom relabel block untouched!
discovery.relabel "custom_app" {
  targets = [{"__address__" = "127.0.0.1:9999"}]

  rule {
    source_labels = ["__address__"]
    target_label  = "instance"
  }
}

// Custom scrape referencing opaque relabel — must remain opaque!
prometheus.scrape "custom_scrape" {
  targets    = discovery.relabel.custom_app.output
  forward_to = [prometheus.remote_write.prod_prom.receiver]
}

// Clean adoptable prometheus destination (label must be preserved!)
prometheus.remote_write "prod_prom" {
  endpoint {
    url = "https://mimir.example.com/api/v1/push"
    bearer_token_file = "/etc/alloy/secrets/prod-prom.secret"
  }
}

// Inline secret destination must NOT be adopted
prometheus.remote_write "legacy_inline" {
  endpoint {
    url = "https://legacy.example.com/push"
    basic_auth {
      username = "admin"
      password = "inline-literal-do-not-adopt"
    }
  }
}

// Adoptable host metrics pipeline
prometheus.exporter.unix "node" {
  include_exporter_metrics = true
}

prometheus.scrape "node_scrape" {
  targets         = prometheus.exporter.unix.node.targets
  forward_to      = [prometheus.remote_write.prod_prom.receiver]
  scrape_interval = "30s"
}

// Adoptable loki + file logs + journal logs
loki.write "main_loki" {
  endpoint {
    url = "https://loki.example.com/loki/api/v1/push"
  }
}

local.file_match "varlog" {
  path_targets = [{ "__path__" = "/var/log/*.log", app = "sys" }]
}

loki.source.file "varlog_src" {
  targets    = local.file_match.varlog.targets
  forward_to = [loki.write.main_loki.receiver]
}

loki.source.journal "systemd" {
  forward_to = [loki.write.main_loki.receiver]
  matches    = "_SYSTEMD_UNIT=nginx.service"
}

// Adoptable OTLP receiver bridged to prometheus
otelcol.exporter.otlp "tempo" {
  client {
    endpoint = "tempo.example.com:4317"
  }
}

otelcol.receiver.otlp "default" {
  grpc {
    endpoint = "127.0.0.1:4317"
  }
  output {
    metrics = [otelcol.processor.batch.default.input]
    traces  = [otelcol.processor.batch.default.input]
  }
}

otelcol.processor.batch "default" {
  timeout = "5s"
  output {
    metrics = [otelcol.exporter.prometheus.prom_bridge.input]
    traces  = [otelcol.exporter.otlp.tempo.input]
  }
}

otelcol.exporter.prometheus "prom_bridge" {
  forward_to = [prometheus.remote_write.prod_prom.receiver]
}
`

	plan, err := AnalyzeForAdoption("config.alloy", []byte(src))
	if err != nil {
		t.Fatalf("AnalyzeForAdoption failed: %v", err)
	}

	if len(plan.Destinations) != 3 {
		t.Fatalf("expected 3 adopted destinations (prod_prom, main_loki, tempo), got %d: %+v", len(plan.Destinations), plan.Destinations)
	}
	foundProdLabel := false
	for _, d := range plan.Destinations {
		if d.RiverLabel == "prod_prom" {
			foundProdLabel = true
		}
		if d.RiverLabel == "legacy_inline" {
			t.Fatalf("legacy_inline with inline password should NOT be adopted")
		}
	}
	if !foundProdLabel {
		t.Fatalf("expected prod_prom river_label to be preserved")
	}

	if len(plan.Integrations) != 4 {
		t.Fatalf("expected 4 adopted integrations (host-metrics, logs file, logs journal, otlp-receiver), got %d: %+v", len(plan.Integrations), plan.Integrations)
	}

	// Verify verbatim opaque preservation
	opaqueJoined := ""
	for _, o := range plan.OpaqueBlocks {
		opaqueJoined += o.Content
	}
	for _, mustKeep := range []string{
		"// Keep this custom relabel block untouched!",
		`discovery.relabel "custom_app"`,
		`target_label  = "instance"`,
		`prometheus.scrape "custom_scrape"`,
		`password = "inline-literal-do-not-adopt"`,
	} {
		if !strings.Contains(opaqueJoined, mustKeep) {
			t.Errorf("expected opaque text to preserve %q verbatim, got:\n%s", mustKeep, opaqueJoined)
		}
	}

	// Compile adopted state back to River and verify idempotence + validity!
	snap := model.StateSnapshot{
		Destinations: plan.Destinations,
		Integrations: plan.Integrations,
		OpaqueBlocks: plan.OpaqueBlocks,
	}
	reg := catalog.DefaultRegistry()
	rendered1, sha1, err := Compile(snap, reg)
	if err != nil {
		t.Fatalf("Compile 1 failed: %v", err)
	}
	rendered2, sha2, err := Compile(snap, reg)
	if err != nil {
		t.Fatalf("Compile 2 failed: %v", err)
	}
	if sha1 != sha2 || rendered1 != rendered2 {
		t.Fatalf("expected deterministic compile, sha1=%s sha2=%s", sha1, sha2)
	}
	// Verify opaque block still references the preserved prod_prom label
	if !strings.Contains(rendered1, `prometheus.remote_write "prod_prom"`) {
		t.Fatalf("compiled config missing preserved prod_prom label:\n%s", rendered1)
	}
}

func TestSplitManagedSectionAndDiff(t *testing.T) {
	doc := "logging { level = \"info\" }\n\n" +
		ManagedBeginMarker + "\n// managed\n" + ManagedEndMarker + "\n"
	before, managed, after, has, err := SplitManagedSection(doc)
	if err != nil || !has {
		t.Fatalf("SplitManagedSection failed: has=%v err=%v", has, err)
	}
	if !strings.Contains(before, "logging") || !strings.Contains(managed, "// managed") || after != "" {
		t.Fatalf("unexpected split: before=%q managed=%q after=%q", before, managed, after)
	}

	// Malformed markers
	if _, _, _, _, err := SplitManagedSection(ManagedBeginMarker + "\nfoo"); err == nil {
		t.Fatal("expected error for unpaired begin marker")
	}

	diff := UnifiedDiff("old", "new", "a\nb\nc\n", "a\nB\nc\n")
	if !strings.Contains(diff, "--- old") || !strings.Contains(diff, "-b") || !strings.Contains(diff, "+B") {
		t.Fatalf("unexpected unified diff:\n%s", diff)
	}
	if UnifiedDiff("old", "new", "same\n", "same\n") != "" {
		t.Fatal("expected empty diff for identical texts")
	}
}
