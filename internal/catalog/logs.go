package catalog

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/dvargas1/forge/internal/model"
)

// LogsParams configures the logs integration (file/glob or systemd journal).
type LogsParams struct {
	Destination  string            `json:"destination"`
	Source       string            `json:"source"` // "file" or "journal"
	Paths        []string          `json:"paths,omitempty"`
	ExcludePaths []string          `json:"exclude_paths,omitempty"`
	Matches      string            `json:"matches,omitempty"`
	MaxAge       string            `json:"max_age,omitempty"`
	FormatAsJSON bool              `json:"format_as_json,omitempty"`
	Labels       map[string]string `json:"labels,omitempty"`
}

// LogsType implements the v1 logs catalog integration.
type LogsType struct{}

func (t *LogsType) Name() string { return "logs" }

func (t *LogsType) Description() string {
	return "Ship logs from files/globs or systemd journal to Loki"
}

func (t *LogsType) Schema() []ParamSpec {
	return []ParamSpec{
		{Name: "destination", Type: "string", Required: true, Description: "Loki destination name"},
		{Name: "source", Type: "string", Required: true, Description: "Log source: file or journal"},
		{Name: "paths", Type: "list(string)", Description: "File globs (required when source=file)"},
		{Name: "exclude_paths", Type: "list(string)", Description: "File globs to exclude (source=file)"},
		{Name: "matches", Type: "string", Description: "Journal field match filter (source=journal)"},
		{Name: "max_age", Type: "duration", Description: "Oldest relative journal entry age (source=journal)"},
		{Name: "format_as_json", Type: "bool", Default: "false", Description: "Forward journal entries as JSON"},
		{Name: "labels", Type: "map(string)", Description: "Static labels attached to logs"},
	}
}

func (t *LogsType) Validate(raw json.RawMessage, lookup DestinationLookup) error {
	var p LogsParams
	if err := decodeStrict(raw, &p); err != nil {
		return err
	}
	if _, err := requireDestination(p.Destination, lookup, model.DestinationLoki); err != nil {
		return err
	}
	switch p.Source {
	case "file":
		if len(p.Paths) == 0 {
			return fmt.Errorf("logs integration with source=file requires at least one path")
		}
		for _, path := range p.Paths {
			if strings.TrimSpace(path) == "" {
				return fmt.Errorf("logs path must not be empty")
			}
		}
	case "journal":
		if p.MaxAge != "" {
			if _, err := time.ParseDuration(p.MaxAge); err != nil {
				return fmt.Errorf("invalid max_age %q: %w", p.MaxAge, err)
			}
		}
	default:
		return fmt.Errorf("invalid logs source %q (expected file or journal)", p.Source)
	}
	return nil
}

func (t *LogsType) ReferencedDestinations(raw json.RawMessage) ([]string, error) {
	var p LogsParams
	if err := decodeStrict(raw, &p); err != nil {
		return nil, err
	}
	if p.Destination == "" {
		return nil, nil
	}
	return []string{p.Destination}, nil
}

func (t *LogsType) Render(integ model.Integration, ctx RenderContext) (string, error) {
	var p LogsParams
	if err := decodeStrict(integ.Params, &p); err != nil {
		return "", err
	}
	dest, err := requireDestination(p.Destination, ctx.LookupDestination, model.DestinationLoki)
	if err != nil {
		return "", err
	}

	var b strings.Builder
	switch p.Source {
	case "file":
		fmLabel := model.SanitizeRiverLabel("forge_logs_match", integ.Name)
		srcLabel := model.SanitizeRiverLabel("forge_logs_file", integ.Name)

		fmt.Fprintf(&b, "local.file_match %s {\n", quoteRiver(fmLabel))
		b.WriteString("  path_targets = [\n")
		for _, path := range p.Paths {
			b.WriteString("    {\n")
			fmt.Fprintf(&b, "      \"__path__\" = %s,\n", quoteRiver(path))
			if len(p.ExcludePaths) > 0 {
				fmt.Fprintf(&b, "      \"__path_exclude__\" = %s,\n", quoteRiver(strings.Join(p.ExcludePaths, ",")))
			}
			if len(p.Labels) > 0 {
				writeStringMap(&b, "      ", p.Labels)
			}
			b.WriteString("    },\n")
		}
		b.WriteString("  ]\n")
		b.WriteString("}\n\n")

		fmt.Fprintf(&b, "loki.source.file %s {\n", quoteRiver(srcLabel))
		fmt.Fprintf(&b, "  targets    = local.file_match.%s.targets\n", fmLabel)
		fmt.Fprintf(&b, "  forward_to = [%s]\n", DestinationReceiverExpr(*dest))
		b.WriteString("}\n")
		return b.String(), nil

	case "journal":
		srcLabel := model.SanitizeRiverLabel("forge_logs_journal", integ.Name)
		fmt.Fprintf(&b, "loki.source.journal %s {\n", quoteRiver(srcLabel))
		fmt.Fprintf(&b, "  forward_to = [%s]\n", DestinationReceiverExpr(*dest))
		if p.Matches != "" {
			fmt.Fprintf(&b, "  matches    = %s\n", quoteRiver(p.Matches))
		}
		if p.MaxAge != "" {
			fmt.Fprintf(&b, "  max_age    = %s\n", quoteRiver(p.MaxAge))
		}
		if p.FormatAsJSON {
			b.WriteString("  format_as_json = true\n")
		}
		if len(p.Labels) > 0 {
			b.WriteString("  labels = {\n")
			writeStringMap(&b, "    ", p.Labels)
			b.WriteString("  }\n")
		}
		b.WriteString("}\n")
		return b.String(), nil

	default:
		return "", fmt.Errorf("invalid logs source %q", p.Source)
	}
}
