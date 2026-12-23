package catalog

import (
	"fmt"
	"strings"

	"github.com/dvargas1/forge/internal/model"
)

// DestinationReceiverExpr returns the River expression to forward telemetry into d.
func DestinationReceiverExpr(d model.Destination) string {
	switch d.Type {
	case model.DestinationPrometheus:
		return fmt.Sprintf("prometheus.remote_write.%s.receiver", d.RiverLabel)
	case model.DestinationLoki:
		return fmt.Sprintf("loki.write.%s.receiver", d.RiverLabel)
	case model.DestinationOTLP:
		return fmt.Sprintf("%s.%s.input", otlpComponentName(d.Protocol), d.RiverLabel)
	default:
		return ""
	}
}

func otlpComponentName(proto model.OTLPProtocol) string {
	if proto == model.OTLPHTTP {
		return "otelcol.exporter.otlphttp"
	}
	return "otelcol.exporter.otlp"
}

// RenderDestination renders a Destination (plus any required OTLP auth helper blocks) to River.
func RenderDestination(d model.Destination) (string, error) {
	if err := model.ValidateDestinationType(d.Type); err != nil {
		return "", err
	}
	if err := model.ValidateRiverLabel(d.RiverLabel); err != nil {
		return "", err
	}
	if strings.TrimSpace(d.URL) == "" {
		return "", fmt.Errorf("destination %q url must not be empty", d.Name)
	}
	authType := d.AuthType
	if authType == "" {
		authType = model.AuthNone
	}
	if err := model.ValidateAuthType(authType); err != nil {
		return "", err
	}
	if authType == model.AuthBasic {
		if d.Username == "" || d.SecretPath == "" {
			return "", fmt.Errorf("destination %q with basic auth requires username and secret_path", d.Name)
		}
	}
	if authType == model.AuthBearer && d.SecretPath == "" {
		return "", fmt.Errorf("destination %q with bearer auth requires secret_path", d.Name)
	}

	switch d.Type {
	case model.DestinationPrometheus:
		return renderHTTPEndpointDest("prometheus.remote_write", d, authType), nil
	case model.DestinationLoki:
		return renderHTTPEndpointDest("loki.write", d, authType), nil
	case model.DestinationOTLP:
		return renderOTLPDest(d, authType), nil
	default:
		return "", fmt.Errorf("unsupported destination type %q", d.Type)
	}
}

func renderHTTPEndpointDest(component string, d model.Destination, authType model.AuthType) string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s %s {\n", component, quoteRiver(d.RiverLabel))
	b.WriteString("  endpoint {\n")
	fmt.Fprintf(&b, "    url = %s\n", quoteRiver(d.URL))
	if authType == model.AuthBasic {
		b.WriteString("\n    basic_auth {\n")
		fmt.Fprintf(&b, "      username      = %s\n", quoteRiver(d.Username))
		fmt.Fprintf(&b, "      password_file = %s\n", quoteRiver(d.SecretPath))
		b.WriteString("    }\n")
	} else if authType == model.AuthBearer {
		fmt.Fprintf(&b, "    bearer_token_file = %s\n", quoteRiver(d.SecretPath))
	}
	if d.TLSInsecure {
		b.WriteString("\n    tls_config {\n")
		b.WriteString("      insecure_skip_verify = true\n")
		b.WriteString("    }\n")
	}
	if len(d.Headers) > 0 {
		b.WriteString("\n    headers = {\n")
		writeStringMap(&b, "      ", d.Headers)
		b.WriteString("    }\n")
	}
	b.WriteString("  }\n")
	b.WriteString("}\n")
	return b.String()
}

func renderOTLPDest(d model.Destination, authType model.AuthType) string {
	var b strings.Builder
	authExpr := ""

	switch authType {
	case model.AuthBasic:
		authLabel := model.SanitizeRiverLabel("", d.RiverLabel+"_auth")
		fmt.Fprintf(&b, "otelcol.auth.basic %s {\n", quoteRiver(authLabel))
		b.WriteString("  client_auth {\n")
		fmt.Fprintf(&b, "    username      = %s\n", quoteRiver(d.Username))
		fmt.Fprintf(&b, "    password_file = %s\n", quoteRiver(d.SecretPath))
		b.WriteString("  }\n")
		b.WriteString("}\n\n")
		authExpr = fmt.Sprintf("otelcol.auth.basic.%s.handler", authLabel)
	case model.AuthBearer:
		secretLabel := model.SanitizeRiverLabel("", d.RiverLabel+"_secret")
		authLabel := model.SanitizeRiverLabel("", d.RiverLabel+"_auth")
		fmt.Fprintf(&b, "local.file %s {\n", quoteRiver(secretLabel))
		fmt.Fprintf(&b, "  filename  = %s\n", quoteRiver(d.SecretPath))
		b.WriteString("  is_secret = true\n")
		b.WriteString("}\n\n")
		fmt.Fprintf(&b, "otelcol.auth.bearer %s {\n", quoteRiver(authLabel))
		fmt.Fprintf(&b, "  token = local.file.%s.content\n", secretLabel)
		b.WriteString("}\n\n")
		authExpr = fmt.Sprintf("otelcol.auth.bearer.%s.handler", authLabel)
	}

	comp := otlpComponentName(d.Protocol)
	fmt.Fprintf(&b, "%s %s {\n", comp, quoteRiver(d.RiverLabel))
	b.WriteString("  client {\n")
	fmt.Fprintf(&b, "    endpoint = %s\n", quoteRiver(d.URL))
	if authExpr != "" {
		fmt.Fprintf(&b, "    auth     = %s\n", authExpr)
	}
	if d.TLSInsecure {
		b.WriteString("\n    tls {\n")
		b.WriteString("      insecure             = true\n")
		b.WriteString("      insecure_skip_verify = true\n")
		b.WriteString("    }\n")
	}
	if len(d.Headers) > 0 {
		b.WriteString("\n    headers = {\n")
		writeStringMap(&b, "      ", d.Headers)
		b.WriteString("    }\n")
	}
	b.WriteString("  }\n")
	b.WriteString("}\n")
	return b.String()
}
