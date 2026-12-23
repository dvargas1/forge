package river

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	"github.com/grafana/alloy/syntax/ast"
	"github.com/grafana/alloy/syntax/token"

	"github.com/dvargas1/forge/internal/catalog"
	"github.com/dvargas1/forge/internal/model"
)

// SkippedBlock explains why a top-level block was kept verbatim as opaque text.
type SkippedBlock struct {
	BlockType string `json:"block_type"`
	Label     string `json:"label,omitempty"`
	Reason    string `json:"reason"`
}

// AdoptionPlan describes the conservative adoption analysis of an existing Alloy config.
type AdoptionPlan struct {
	Destinations []model.Destination `json:"destinations"`
	Integrations []model.Integration `json:"integrations"`
	OpaqueBlocks []model.OpaqueBlock `json:"opaque_blocks"`
	Skipped      []SkippedBlock      `json:"skipped"`
}

type topBlock struct {
	index   int
	stmt    *ast.BlockStmt
	name    string
	label   string
	key     string
	span    [2]int
	outRefs []string // matched block keys referenced by this block
	inRefs  []string // block keys that reference this block
}

// AnalyzeForAdoption parses an Alloy config and conservatively extracts clean
// destinations and v1 catalog integrations while leaving everything else verbatim opaque.
func AnalyzeForAdoption(filename string, src []byte) (*AdoptionPlan, error) {
	cleaned := StripManagedMarkerLines(string(src))
	cleanBytes := []byte(cleaned)

	file, err := Parse(filename, cleanBytes)
	if err != nil {
		return nil, formatParseErr(err)
	}

	plan := &AdoptionPlan{}
	if len(file.Body) == 0 {
		return plan, nil
	}

	var blocks []*topBlock
	knownKeys := make(map[string]struct{})
	byKey := make(map[string]*topBlock)
	prevEnd := 0

	for idx, stmt := range file.Body {
		start, end := StmtSpan(cleanBytes, file, stmt, prevEnd)
		prevEnd = end

		bs, ok := stmt.(*ast.BlockStmt)
		if !ok {
			plan.Skipped = append(plan.Skipped, SkippedBlock{
				BlockType: fmt.Sprintf("%T", stmt),
				Reason:    "top-level statement is not a block",
			})
			continue
		}
		key := BlockKey(bs)
		tb := &topBlock{
			index: idx,
			stmt:  bs,
			name:  bs.GetBlockName(),
			label: bs.Label,
			key:   key,
			span:  [2]int{start, end},
		}
		blocks = append(blocks, tb)
		knownKeys[key] = struct{}{}
		byKey[key] = tb
	}

	// Build cross-reference graph between top-level blocks.
	for _, tb := range blocks {
		refs := ExtractAccessRefs(tb.stmt.Body)
		seen := make(map[string]struct{})
		for _, r := range refs {
			target, ok := MatchBlockRef(r, knownKeys)
			if !ok || target == tb.key {
				continue
			}
			if _, dup := seen[target]; dup {
				continue
			}
			seen[target] = struct{}{}
			tb.outRefs = append(tb.outRefs, target)
			byKey[target].inRefs = append(byKey[target].inRefs, tb.key)
		}
	}

	adopted := make(map[int]bool)
	usedDestNames := make(map[string]bool)
	usedIntegNames := make(map[string]bool)
	destByKey := make(map[string]model.Destination)

	// Pass 1: Adopt clean Destinations (preserving original river_label).
	for _, tb := range blocks {
		if adopted[tb.index] {
			continue
		}
		switch tb.name {
		case "prometheus.remote_write", "loki.write":
			destType := model.DestinationPrometheus
			if tb.name == "loki.write" {
				destType = model.DestinationLoki
			}
			d, reason := matchHTTPEndpointDestination(tb, destType)
			if reason != "" {
				plan.Skipped = append(plan.Skipped, SkippedBlock{BlockType: tb.name, Label: tb.label, Reason: reason})
				continue
			}
			d.Name = uniqueName(model.SanitizeName(d.RiverLabel), usedDestNames)
			plan.Destinations = append(plan.Destinations, *d)
			destByKey[tb.key] = *d
			adopted[tb.index] = true

		case "otelcol.exporter.otlp", "otelcol.exporter.otlphttp":
			d, helperBlocks, reason := matchOTLPDestination(tb, byKey)
			if reason != "" {
				plan.Skipped = append(plan.Skipped, SkippedBlock{BlockType: tb.name, Label: tb.label, Reason: reason})
				continue
			}
			d.Name = uniqueName(model.SanitizeName(d.RiverLabel), usedDestNames)
			plan.Destinations = append(plan.Destinations, *d)
			destByKey[tb.key] = *d
			adopted[tb.index] = true
			for _, hb := range helperBlocks {
				adopted[hb.index] = true
			}
		}
	}

	// Pass 2: Adopt clean isolated integrations forwarding exclusively to adopted Destinations.
	for _, tb := range blocks {
		if adopted[tb.index] {
			continue
		}
		switch tb.name {
		case "prometheus.exporter.unix":
			integ, members, reason := matchHostMetrics(tb, blocks, byKey, destByKey, adopted)
			if reason != "" {
				plan.Skipped = append(plan.Skipped, SkippedBlock{BlockType: tb.name, Label: tb.label, Reason: reason})
				continue
			}
			integ.Name = uniqueName(model.SanitizeName(tb.label), usedIntegNames)
			plan.Integrations = append(plan.Integrations, *integ)
			for _, m := range members {
				adopted[m.index] = true
			}

		case "local.file_match":
			integ, members, reason := matchLogsFile(tb, byKey, destByKey, adopted)
			if reason != "" {
				plan.Skipped = append(plan.Skipped, SkippedBlock{BlockType: tb.name, Label: tb.label, Reason: reason})
				continue
			}
			integ.Name = uniqueName(model.SanitizeName(tb.label), usedIntegNames)
			plan.Integrations = append(plan.Integrations, *integ)
			for _, m := range members {
				adopted[m.index] = true
			}

		case "loki.source.journal":
			integ, reason := matchLogsJournal(tb, destByKey)
			if reason != "" {
				plan.Skipped = append(plan.Skipped, SkippedBlock{BlockType: tb.name, Label: tb.label, Reason: reason})
				continue
			}
			integ.Name = uniqueName(model.SanitizeName(tb.label), usedIntegNames)
			plan.Integrations = append(plan.Integrations, *integ)
			adopted[tb.index] = true

		case "otelcol.receiver.otlp":
			integ, members, reason := matchOTLPReceiver(tb, byKey, destByKey, adopted)
			if reason != "" {
				plan.Skipped = append(plan.Skipped, SkippedBlock{BlockType: tb.name, Label: tb.label, Reason: reason})
				continue
			}
			integ.Name = uniqueName(model.SanitizeName(tb.label), usedIntegNames)
			plan.Integrations = append(plan.Integrations, *integ)
			for _, m := range members {
				adopted[m.index] = true
			}
		}
	}

	// Pass 2b: Standalone prometheus.scrape (not already adopted as part of host-metrics).
	for _, tb := range blocks {
		if adopted[tb.index] {
			continue
		}
		if tb.name == "prometheus.scrape" {
			integ, reason := matchMetricsScrape(tb, destByKey)
			if reason != "" {
				plan.Skipped = append(plan.Skipped, SkippedBlock{BlockType: tb.name, Label: tb.label, Reason: reason})
				continue
			}
			integ.Name = uniqueName(model.SanitizeName(tb.label), usedIntegNames)
			plan.Integrations = append(plan.Integrations, *integ)
			adopted[tb.index] = true
		}
	}

	// Record any remaining unadopted blocks in Skipped (unless already recorded).
	skippedSet := make(map[string]bool)
	for _, sk := range plan.Skipped {
		skippedSet[sk.BlockType+"."+sk.Label] = true
	}
	for _, tb := range blocks {
		if adopted[tb.index] {
			continue
		}
		if !skippedSet[tb.key] {
			plan.Skipped = append(plan.Skipped, SkippedBlock{
				BlockType: tb.name,
				Label:     tb.label,
				Reason:    "unsupported or custom block preserved verbatim as opaque",
			})
		}
	}

	var adoptedSpans [][2]int
	for _, tb := range blocks {
		if adopted[tb.index] {
			adoptedSpans = append(adoptedSpans, tb.span)
		}
	}
	for idx, seg := range SliceComplementOpaque(cleanBytes, adoptedSpans) {
		plan.OpaqueBlocks = append(plan.OpaqueBlocks, model.OpaqueBlock{
			Position:   idx,
			Content:    seg,
			SourceNote: fmt.Sprintf("preserved from %s", filename),
		})
	}
	return plan, nil
}

func matchHTTPEndpointDestination(tb *topBlock, destType model.DestinationType) (*model.Destination, string) {
	if tb.label == "" {
		return nil, "destination block has no label"
	}
	if len(tb.outRefs) > 0 {
		return nil, "destination references other blocks"
	}
	var endpoint *ast.BlockStmt
	for _, stmt := range tb.stmt.Body {
		bs, ok := stmt.(*ast.BlockStmt)
		if !ok {
			return nil, "unsupported top-level attribute on destination block"
		}
		if bs.GetBlockName() != "endpoint" {
			return nil, fmt.Sprintf("unsupported nested block %q", bs.GetBlockName())
		}
		if endpoint != nil {
			return nil, "multiple endpoint blocks are not supported"
		}
		endpoint = bs
	}
	if endpoint == nil {
		return nil, "missing endpoint block"
	}

	d := &model.Destination{
		RiverLabel: tb.label,
		Type:       destType,
		AuthType:   model.AuthNone,
	}

	for _, stmt := range endpoint.Body {
		switch s := stmt.(type) {
		case *ast.AttributeStmt:
			switch s.Name.Name {
			case "url":
				v, ok := literalString(s.Value)
				if !ok {
					return nil, "url is not a literal string"
				}
				d.URL = v
			case "bearer_token_file":
				v, ok := literalString(s.Value)
				if !ok {
					return nil, "bearer_token_file is not a literal string"
				}
				if d.AuthType != model.AuthNone {
					return nil, "multiple auth mechanisms configured"
				}
				d.AuthType = model.AuthBearer
				d.SecretPath = v
			case "bearer_token":
				return nil, "inline bearer_token literal cannot be adopted safely"
			case "headers":
				m, ok := literalStringMap(s.Value)
				if !ok {
					return nil, "headers contains non-literal expression"
				}
				d.Headers = m
			default:
				return nil, fmt.Sprintf("unsupported endpoint attribute %q", s.Name.Name)
			}
		case *ast.BlockStmt:
			switch s.GetBlockName() {
			case "basic_auth":
				if d.AuthType != model.AuthNone {
					return nil, "multiple auth mechanisms configured"
				}
				user, pwFile, reason := parseBasicAuthBlock(s)
				if reason != "" {
					return nil, reason
				}
				d.AuthType = model.AuthBasic
				d.Username = user
				d.SecretPath = pwFile
			case "tls_config":
				insec, reason := parseTLSInsecureBlock(s, "insecure_skip_verify")
				if reason != "" {
					return nil, reason
				}
				d.TLSInsecure = insec
			default:
				return nil, fmt.Sprintf("unsupported endpoint sub-block %q", s.GetBlockName())
			}
		default:
			return nil, "unsupported statement inside endpoint"
		}
	}
	if d.URL == "" {
		return nil, "endpoint url is missing"
	}
	return d, ""
}

func matchOTLPDestination(tb *topBlock, byKey map[string]*topBlock) (*model.Destination, []*topBlock, string) {
	if tb.label == "" {
		return nil, nil, "OTLP exporter has no label"
	}
	proto := model.OTLPGRPC
	if tb.name == "otelcol.exporter.otlphttp" {
		proto = model.OTLPHTTP
	}

	var clientBlock *ast.BlockStmt
	for _, stmt := range tb.stmt.Body {
		bs, ok := stmt.(*ast.BlockStmt)
		if !ok {
			return nil, nil, "unsupported top-level attribute on OTLP exporter"
		}
		if bs.GetBlockName() != "client" {
			return nil, nil, fmt.Sprintf("unsupported nested block %q", bs.GetBlockName())
		}
		if clientBlock != nil {
			return nil, nil, "multiple client blocks are not supported"
		}
		clientBlock = bs
	}
	if clientBlock == nil {
		return nil, nil, "missing client block"
	}

	d := &model.Destination{
		RiverLabel: tb.label,
		Type:       model.DestinationOTLP,
		Protocol:   proto,
		AuthType:   model.AuthNone,
	}
	var helpers []*topBlock

	for _, stmt := range clientBlock.Body {
		switch s := stmt.(type) {
		case *ast.AttributeStmt:
			switch s.Name.Name {
			case "endpoint":
				v, ok := literalString(s.Value)
				if !ok {
					return nil, nil, "client.endpoint is not a literal string"
				}
				d.URL = v
			case "headers":
				m, ok := literalStringMap(s.Value)
				if !ok {
					return nil, nil, "client.headers contains non-literal expression"
				}
				d.Headers = m
			case "auth":
				chain, ok := AccessChain(s.Value)
				if !ok || len(chain) != 5 || chain[0] != "otelcol" || chain[1] != "auth" || chain[4] != "handler" {
					return nil, nil, "unsupported client.auth reference"
				}
				authKey := strings.Join(chain[:4], ".")
				authBlock, exists := byKey[authKey]
				if !exists {
					return nil, nil, "referenced auth block not found"
				}
				if len(authBlock.inRefs) != 1 || authBlock.inRefs[0] != tb.key {
					return nil, nil, "auth block is shared with other components"
				}
				switch chain[2] {
				case "basic":
					user, pwFile, reason := matchOTLPBasicAuthBlock(authBlock)
					if reason != "" {
						return nil, nil, reason
					}
					d.AuthType = model.AuthBasic
					d.Username = user
					d.SecretPath = pwFile
					helpers = append(helpers, authBlock)
				case "bearer":
					secretFile, fileBlock, reason := matchOTLPBearerAuthBlock(authBlock, byKey)
					if reason != "" {
						return nil, nil, reason
					}
					d.AuthType = model.AuthBearer
					d.SecretPath = secretFile
					helpers = append(helpers, authBlock)
					if fileBlock != nil {
						helpers = append(helpers, fileBlock)
					}
				default:
					return nil, nil, fmt.Sprintf("unsupported OTLP auth component %q", authBlock.name)
				}
			default:
				return nil, nil, fmt.Sprintf("unsupported client attribute %q", s.Name.Name)
			}
		case *ast.BlockStmt:
			if s.GetBlockName() == "tls" {
				insec, reason := parseOTLPTLSBlock(s)
				if reason != "" {
					return nil, nil, reason
				}
				d.TLSInsecure = insec
			} else {
				return nil, nil, fmt.Sprintf("unsupported client sub-block %q", s.GetBlockName())
			}
		default:
			return nil, nil, "unsupported statement inside client"
		}
	}
	if d.URL == "" {
		return nil, nil, "client.endpoint is missing"
	}
	return d, helpers, ""
}

func matchOTLPBasicAuthBlock(tb *topBlock) (string, string, string) {
	if len(tb.outRefs) > 0 {
		return "", "", "otelcol.auth.basic references other blocks"
	}
	if len(tb.stmt.Body) != 1 {
		return "", "", "otelcol.auth.basic must have a single client_auth block"
	}
	bs, ok := tb.stmt.Body[0].(*ast.BlockStmt)
	if !ok || bs.GetBlockName() != "client_auth" {
		return "", "", "otelcol.auth.basic does not use client_auth block"
	}
	return parseBasicAuthBlock(bs)
}

func matchOTLPBearerAuthBlock(tb *topBlock, byKey map[string]*topBlock) (string, *topBlock, string) {
	var tokenExpr ast.Expr
	for _, stmt := range tb.stmt.Body {
		as, ok := stmt.(*ast.AttributeStmt)
		if !ok || as.Name.Name != "token" {
			return "", nil, "unsupported attribute in otelcol.auth.bearer"
		}
		tokenExpr = as.Value
	}
	chain, ok := AccessChain(tokenExpr)
	if !ok || len(chain) != 4 || chain[0] != "local" || chain[1] != "file" || chain[3] != "content" {
		return "", nil, "otelcol.auth.bearer token must come from local.file.<label>.content"
	}
	fileKey := strings.Join(chain[:3], ".")
	fileBlock, exists := byKey[fileKey]
	if !exists {
		return "", nil, "referenced local.file block not found"
	}
	if len(fileBlock.inRefs) != 1 || fileBlock.inRefs[0] != tb.key || len(fileBlock.outRefs) > 0 {
		return "", nil, "local.file block is shared or references other blocks"
	}
	var filename string
	for _, stmt := range fileBlock.stmt.Body {
		as, ok := stmt.(*ast.AttributeStmt)
		if !ok {
			return "", nil, "unsupported statement in local.file"
		}
		switch as.Name.Name {
		case "filename":
			v, ok := literalString(as.Value)
			if !ok {
				return "", nil, "local.file filename is not a literal string"
			}
			filename = v
		case "is_secret":
			if _, ok := literalBool(as.Value); !ok {
				return "", nil, "local.file is_secret is not a boolean literal"
			}
		default:
			return "", nil, fmt.Sprintf("unsupported local.file attribute %q", as.Name.Name)
		}
	}
	if filename == "" {
		return "", nil, "local.file filename missing"
	}
	return filename, fileBlock, ""
}

func matchHostMetrics(exp *topBlock, _ []*topBlock, byKey map[string]*topBlock, destByKey map[string]model.Destination, adopted map[int]bool) (*model.Integration, []*topBlock, string) {
	if len(exp.outRefs) > 0 {
		return nil, nil, "unix exporter references other blocks"
	}
	if len(exp.inRefs) != 1 {
		return nil, nil, "unix exporter must be referenced by exactly one prometheus.scrape"
	}
	scrape, ok := byKey[exp.inRefs[0]]
	if !ok || adopted[scrape.index] || scrape.name != "prometheus.scrape" {
		return nil, nil, "unix exporter consumer is not an available prometheus.scrape"
	}
	if len(scrape.inRefs) > 0 {
		return nil, nil, "scrape block is referenced by other blocks"
	}

	params := catalog.HostMetricsParams{}
	for _, stmt := range exp.stmt.Body {
		as, ok := stmt.(*ast.AttributeStmt)
		if !ok {
			return nil, nil, "unsupported nested block in prometheus.exporter.unix"
		}
		switch as.Name.Name {
		case "enable_collectors":
			vals, ok := literalStringSlice(as.Value)
			if !ok {
				return nil, nil, "enable_collectors is not a literal string list"
			}
			params.EnableCollectors = vals
		case "disable_collectors":
			vals, ok := literalStringSlice(as.Value)
			if !ok {
				return nil, nil, "disable_collectors is not a literal string list"
			}
			params.DisableCollectors = vals
		case "set_collectors":
			vals, ok := literalStringSlice(as.Value)
			if !ok {
				return nil, nil, "set_collectors is not a literal string list"
			}
			params.SetCollectors = vals
		case "include_exporter_metrics":
			v, ok := literalBool(as.Value)
			if !ok {
				return nil, nil, "include_exporter_metrics is not a bool literal"
			}
			params.IncludeExporterMetrics = v
		default:
			return nil, nil, fmt.Sprintf("unsupported unix exporter attribute %q", as.Name.Name)
		}
	}

	for _, stmt := range scrape.stmt.Body {
		as, ok := stmt.(*ast.AttributeStmt)
		if !ok {
			return nil, nil, "unsupported nested block on host-metrics prometheus.scrape"
		}
		switch as.Name.Name {
		case "targets":
			chain, ok := AccessChain(as.Value)
			if !ok || strings.Join(chain, ".") != exp.key+".targets" {
				return nil, nil, "scrape targets do not match unix exporter directly"
			}
		case "forward_to":
			dest, reason := parseSingleForwardDest(as.Value, destByKey, model.DestinationPrometheus)
			if reason != "" {
				return nil, nil, reason
			}
			params.Destination = dest.Name
		case "scrape_interval":
			v, ok := literalString(as.Value)
			if !ok {
				return nil, nil, "scrape_interval is not a literal string"
			}
			params.ScrapeInterval = v
		case "job_name":
			v, ok := literalString(as.Value)
			if !ok {
				return nil, nil, "job_name is not a literal string"
			}
			params.JobName = v
		default:
			return nil, nil, fmt.Sprintf("unsupported host-metrics scrape attribute %q", as.Name.Name)
		}
	}
	if params.Destination == "" {
		return nil, nil, "missing adopted prometheus destination in forward_to"
	}
	raw, _ := json.Marshal(params)
	return &model.Integration{
		Type:       "host-metrics",
		Enabled:    true,
		TargetExpr: "*",
		Params:     raw,
	}, []*topBlock{exp, scrape}, ""
}

func matchMetricsScrape(tb *topBlock, destByKey map[string]model.Destination) (*model.Integration, string) {
	if len(tb.inRefs) > 0 {
		return nil, "prometheus.scrape is referenced by other blocks"
	}
	// All outgoing refs must point strictly to adopted Prometheus destinations.
	for _, refKey := range tb.outRefs {
		d, ok := destByKey[refKey]
		if !ok || d.Type != model.DestinationPrometheus {
			return nil, fmt.Sprintf("references unadopted or non-prometheus block %q", refKey)
		}
	}

	params := catalog.MetricsScrapeParams{}
	for _, stmt := range tb.stmt.Body {
		switch s := stmt.(type) {
		case *ast.AttributeStmt:
			switch s.Name.Name {
			case "targets":
				arr, ok := s.Value.(*ast.ArrayExpr)
				if !ok || len(arr.Elements) == 0 {
					return nil, "targets is not a non-empty literal array"
				}
				var commonLabels map[string]string
				for i, el := range arr.Elements {
					m, ok := literalStringMap(el)
					if !ok {
						return nil, "targets contains non-literal entry"
					}
					addr, hasAddr := m["__address__"]
					if !hasAddr {
						return nil, "target entry missing __address__"
					}
					delete(m, "__address__")
					if i == 0 {
						commonLabels = m
					} else if !mapsEqual(commonLabels, m) {
						return nil, "targets have heterogeneous per-target labels"
					}
					params.Targets = append(params.Targets, addr)
				}
				if len(commonLabels) > 0 {
					params.Labels = commonLabels
				}
			case "forward_to":
				dest, reason := parseSingleForwardDest(s.Value, destByKey, model.DestinationPrometheus)
				if reason != "" {
					return nil, reason
				}
				params.Destination = dest.Name
			case "job_name":
				v, ok := literalString(s.Value)
				if !ok {
					return nil, "job_name is not a literal string"
				}
				params.JobName = v
			case "metrics_path":
				v, ok := literalString(s.Value)
				if !ok {
					return nil, "metrics_path is not a literal string"
				}
				params.MetricsPath = v
			case "scrape_interval":
				v, ok := literalString(s.Value)
				if !ok {
					return nil, "scrape_interval is not a literal string"
				}
				params.ScrapeInterval = v
			case "scheme":
				v, ok := literalString(s.Value)
				if !ok {
					return nil, "scheme is not a literal string"
				}
				params.Scheme = v
			case "bearer_token_file":
				v, ok := literalString(s.Value)
				if !ok {
					return nil, "bearer_token_file is not a literal string"
				}
				params.AuthType = model.AuthBearer
				params.SecretPath = v
			case "bearer_token":
				return nil, "inline bearer_token literal cannot be adopted safely"
			default:
				return nil, fmt.Sprintf("unsupported scrape attribute %q", s.Name.Name)
			}
		case *ast.BlockStmt:
			switch s.GetBlockName() {
			case "basic_auth":
				u, pw, reason := parseBasicAuthBlock(s)
				if reason != "" {
					return nil, reason
				}
				params.AuthType = model.AuthBasic
				params.Username = u
				params.SecretPath = pw
			case "tls_config":
				insec, reason := parseTLSInsecureBlock(s, "insecure_skip_verify")
				if reason != "" {
					return nil, reason
				}
				params.TLSInsecure = insec
			default:
				return nil, fmt.Sprintf("unsupported scrape sub-block %q", s.GetBlockName())
			}
		default:
			return nil, "unsupported statement in prometheus.scrape"
		}
	}
	if params.Destination == "" || len(params.Targets) == 0 {
		return nil, "scrape missing adopted destination or targets"
	}
	raw, _ := json.Marshal(params)
	return &model.Integration{
		Type:       "metrics-scrape",
		Enabled:    true,
		TargetExpr: "*",
		Params:     raw,
	}, ""
}

func matchLogsFile(fm *topBlock, byKey map[string]*topBlock, destByKey map[string]model.Destination, adopted map[int]bool) (*model.Integration, []*topBlock, string) {
	if len(fm.outRefs) > 0 {
		return nil, nil, "local.file_match references other blocks"
	}
	if len(fm.inRefs) != 1 {
		return nil, nil, "local.file_match must be referenced by exactly one loki.source.file"
	}
	src, ok := byKey[fm.inRefs[0]]
	if !ok || adopted[src.index] || src.name != "loki.source.file" {
		return nil, nil, "local.file_match consumer is not an available loki.source.file"
	}
	if len(src.inRefs) > 0 {
		return nil, nil, "loki.source.file is referenced by other blocks"
	}

	params := catalog.LogsParams{Source: "file"}
	for _, stmt := range fm.stmt.Body {
		as, ok := stmt.(*ast.AttributeStmt)
		if !ok || as.Name.Name != "path_targets" {
			return nil, nil, "unsupported statement in local.file_match"
		}
		arr, ok := as.Value.(*ast.ArrayExpr)
		if !ok || len(arr.Elements) == 0 {
			return nil, nil, "path_targets is not a non-empty literal array"
		}
		var commonLabels map[string]string
		var commonExclude string
		for i, el := range arr.Elements {
			m, ok := literalStringMap(el)
			if !ok {
				return nil, nil, "path_targets contains non-literal entry"
			}
			p, ok := m["__path__"]
			if !ok {
				return nil, nil, "path_targets entry missing __path__"
			}
			excl := m["__path_exclude__"]
			delete(m, "__path__")
			delete(m, "__path_exclude__")
			if i == 0 {
				commonLabels = m
				commonExclude = excl
			} else if !mapsEqual(commonLabels, m) || commonExclude != excl {
				return nil, nil, "path_targets entries have heterogeneous labels or excludes"
			}
			params.Paths = append(params.Paths, p)
		}
		if commonExclude != "" {
			params.ExcludePaths = strings.Split(commonExclude, ",")
		}
		if len(commonLabels) > 0 {
			params.Labels = commonLabels
		}
	}

	for _, stmt := range src.stmt.Body {
		as, ok := stmt.(*ast.AttributeStmt)
		if !ok {
			return nil, nil, "unsupported nested block in loki.source.file"
		}
		switch as.Name.Name {
		case "targets":
			chain, ok := AccessChain(as.Value)
			if !ok || strings.Join(chain, ".") != fm.key+".targets" {
				return nil, nil, "loki.source.file targets do not match local.file_match"
			}
		case "forward_to":
			dest, reason := parseSingleForwardDest(as.Value, destByKey, model.DestinationLoki)
			if reason != "" {
				return nil, nil, reason
			}
			params.Destination = dest.Name
		default:
			return nil, nil, fmt.Sprintf("unsupported loki.source.file attribute %q", as.Name.Name)
		}
	}
	if params.Destination == "" || len(params.Paths) == 0 {
		return nil, nil, "logs file pipeline missing destination or paths"
	}
	raw, _ := json.Marshal(params)
	return &model.Integration{
		Type:       "logs",
		Enabled:    true,
		TargetExpr: "*",
		Params:     raw,
	}, []*topBlock{fm, src}, ""
}

func matchLogsJournal(tb *topBlock, destByKey map[string]model.Destination) (*model.Integration, string) {
	if len(tb.inRefs) > 0 {
		return nil, "loki.source.journal is referenced by other blocks"
	}
	for _, refKey := range tb.outRefs {
		d, ok := destByKey[refKey]
		if !ok || d.Type != model.DestinationLoki {
			return nil, fmt.Sprintf("references unadopted or non-loki block %q", refKey)
		}
	}

	params := catalog.LogsParams{Source: "journal"}
	for _, stmt := range tb.stmt.Body {
		as, ok := stmt.(*ast.AttributeStmt)
		if !ok {
			return nil, "unsupported nested block in loki.source.journal"
		}
		switch as.Name.Name {
		case "forward_to":
			dest, reason := parseSingleForwardDest(as.Value, destByKey, model.DestinationLoki)
			if reason != "" {
				return nil, reason
			}
			params.Destination = dest.Name
		case "matches":
			v, ok := literalString(as.Value)
			if !ok {
				return nil, "matches is not a literal string"
			}
			params.Matches = v
		case "max_age":
			v, ok := literalString(as.Value)
			if !ok {
				return nil, "max_age is not a literal string"
			}
			params.MaxAge = v
		case "format_as_json":
			v, ok := literalBool(as.Value)
			if !ok {
				return nil, "format_as_json is not a bool literal"
			}
			params.FormatAsJSON = v
		case "labels":
			m, ok := literalStringMap(as.Value)
			if !ok {
				return nil, "labels contains non-literal expression"
			}
			params.Labels = m
		default:
			return nil, fmt.Sprintf("unsupported loki.source.journal attribute %q", as.Name.Name)
		}
	}
	if params.Destination == "" {
		return nil, "missing adopted loki destination in forward_to"
	}
	raw, _ := json.Marshal(params)
	return &model.Integration{
		Type:       "logs",
		Enabled:    true,
		TargetExpr: "*",
		Params:     raw,
	}, ""
}

func matchOTLPReceiver(rcv *topBlock, byKey map[string]*topBlock, destByKey map[string]model.Destination, adopted map[int]bool) (*model.Integration, []*topBlock, string) {
	if len(rcv.inRefs) > 0 {
		return nil, nil, "otelcol.receiver.otlp is referenced by other blocks"
	}
	if len(rcv.outRefs) != 1 {
		return nil, nil, "otelcol.receiver.otlp must forward to exactly one otelcol.processor.batch"
	}
	batch, ok := byKey[rcv.outRefs[0]]
	if !ok || adopted[batch.index] || batch.name != "otelcol.processor.batch" {
		return nil, nil, "otelcol.receiver.otlp target is not an available otelcol.processor.batch"
	}
	if len(batch.inRefs) != 1 || batch.inRefs[0] != rcv.key {
		return nil, nil, "otelcol.processor.batch is shared with other blocks"
	}

	params := catalog.OTLPReceiverParams{}
	for _, stmt := range rcv.stmt.Body {
		bs, ok := stmt.(*ast.BlockStmt)
		if !ok {
			return nil, nil, "unsupported attribute in otelcol.receiver.otlp"
		}
		switch bs.GetBlockName() {
		case "grpc":
			ep, reason := parseEndpointOnlyBlock(bs)
			if reason != "" {
				return nil, nil, "grpc: " + reason
			}
			params.GRPCEndpoint = ep
		case "http":
			ep, reason := parseEndpointOnlyBlock(bs)
			if reason != "" {
				return nil, nil, "http: " + reason
			}
			params.HTTPEndpoint = ep
		case "output":
			for _, osStmt := range bs.Body {
				as, ok := osStmt.(*ast.AttributeStmt)
				if !ok {
					return nil, nil, "unsupported statement in receiver output"
				}
				chain, ok := singleArrayAccessChain(as.Value)
				if !ok || strings.Join(chain, ".") != batch.key+".input" {
					return nil, nil, "receiver output does not point strictly to batch processor"
				}
			}
		default:
			return nil, nil, fmt.Sprintf("unsupported receiver block %q", bs.GetBlockName())
		}
	}

	members := []*topBlock{rcv, batch}
	for _, stmt := range batch.stmt.Body {
		switch s := stmt.(type) {
		case *ast.AttributeStmt:
			switch s.Name.Name {
			case "timeout":
				v, ok := literalString(s.Value)
				if !ok {
					return nil, nil, "batch timeout is not a literal string"
				}
				params.BatchTimeout = v
			case "send_batch_size":
				v, ok := literalInt(s.Value)
				if !ok {
					return nil, nil, "send_batch_size is not a literal integer"
				}
				params.SendBatchSize = v
			default:
				return nil, nil, fmt.Sprintf("unsupported batch attribute %q", s.Name.Name)
			}
		case *ast.BlockStmt:
			if s.GetBlockName() != "output" {
				return nil, nil, fmt.Sprintf("unsupported batch block %q", s.GetBlockName())
			}
			for _, osStmt := range s.Body {
				as, ok := osStmt.(*ast.AttributeStmt)
				if !ok {
					return nil, nil, "unsupported statement in batch output"
				}
				chain, ok := singleArrayAccessChain(as.Value)
				if !ok {
					return nil, nil, fmt.Sprintf("batch output.%s is not a single receiver reference", as.Name.Name)
				}
				targetKey := strings.Join(chain[:len(chain)-1], ".")
				switch as.Name.Name {
				case "metrics":
					if d, ok := destByKey[targetKey]; ok && d.Type == model.DestinationOTLP {
						params.MetricsDestination = d.Name
					} else if bridge, ok := byKey[targetKey]; ok && !adopted[bridge.index] && bridge.name == "otelcol.exporter.prometheus" {
						d, reason := matchSingleForwardBridge(bridge, batch.key, destByKey, model.DestinationPrometheus)
						if reason != "" {
							return nil, nil, reason
						}
						params.MetricsDestination = d.Name
						members = append(members, bridge)
					} else {
						return nil, nil, "batch output.metrics target is not an adopted destination or clean prometheus bridge"
					}
				case "logs":
					if d, ok := destByKey[targetKey]; ok && d.Type == model.DestinationOTLP {
						params.LogsDestination = d.Name
					} else if bridge, ok := byKey[targetKey]; ok && !adopted[bridge.index] && bridge.name == "otelcol.exporter.loki" {
						d, reason := matchSingleForwardBridge(bridge, batch.key, destByKey, model.DestinationLoki)
						if reason != "" {
							return nil, nil, reason
						}
						params.LogsDestination = d.Name
						members = append(members, bridge)
					} else {
						return nil, nil, "batch output.logs target is not an adopted destination or clean loki bridge"
					}
				case "traces":
					if d, ok := destByKey[targetKey]; ok && d.Type == model.DestinationOTLP {
						params.TracesDestination = d.Name
					} else {
						return nil, nil, "batch output.traces target is not an adopted OTLP destination"
					}
				default:
					return nil, nil, fmt.Sprintf("unsupported batch output signal %q", as.Name.Name)
				}
			}
		default:
			return nil, nil, "unsupported statement in otelcol.processor.batch"
		}
	}

	if params.GRPCEndpoint == "" && params.HTTPEndpoint == "" {
		return nil, nil, "otlp receiver has no grpc or http endpoint"
	}
	if params.MetricsDestination == "" && params.LogsDestination == "" && params.TracesDestination == "" {
		return nil, nil, "otlp pipeline has no adopted signal destination"
	}
	raw, _ := json.Marshal(params)
	return &model.Integration{
		Type:       "otlp-receiver",
		Enabled:    true,
		TargetExpr: "*",
		Params:     raw,
	}, members, ""
}

func matchSingleForwardBridge(bridge *topBlock, expectedCaller string, destByKey map[string]model.Destination, wantType model.DestinationType) (*model.Destination, string) {
	if len(bridge.inRefs) != 1 || bridge.inRefs[0] != expectedCaller {
		return nil, "bridge exporter is shared with other blocks"
	}
	if len(bridge.stmt.Body) != 1 {
		return nil, "bridge exporter has unsupported attributes"
	}
	as, ok := bridge.stmt.Body[0].(*ast.AttributeStmt)
	if !ok || as.Name.Name != "forward_to" {
		return nil, "bridge exporter missing forward_to"
	}
	return parseSingleForwardDest(as.Value, destByKey, wantType)
}

func parseBasicAuthBlock(b *ast.BlockStmt) (user, pwFile, reason string) {
	for _, stmt := range b.Body {
		as, ok := stmt.(*ast.AttributeStmt)
		if !ok {
			return "", "", "unsupported statement in basic_auth"
		}
		switch as.Name.Name {
		case "username":
			v, ok := literalString(as.Value)
			if !ok {
				return "", "", "basic_auth username is not a literal string"
			}
			user = v
		case "password_file":
			v, ok := literalString(as.Value)
			if !ok {
				return "", "", "basic_auth password_file is not a literal string"
			}
			pwFile = v
		case "password":
			return "", "", "inline password literal cannot be adopted safely"
		default:
			return "", "", fmt.Sprintf("unsupported basic_auth attribute %q", as.Name.Name)
		}
	}
	if user == "" || pwFile == "" {
		return "", "", "basic_auth requires username and password_file"
	}
	return user, pwFile, ""
}

func parseTLSInsecureBlock(b *ast.BlockStmt, attr string) (bool, string) {
	insec := false
	for _, stmt := range b.Body {
		as, ok := stmt.(*ast.AttributeStmt)
		if !ok || as.Name.Name != attr {
			return false, "unsupported attribute in tls_config"
		}
		v, ok := literalBool(as.Value)
		if !ok {
			return false, "tls_config attribute is not a bool literal"
		}
		insec = v
	}
	return insec, ""
}

func parseOTLPTLSBlock(b *ast.BlockStmt) (bool, string) {
	insec := false
	for _, stmt := range b.Body {
		as, ok := stmt.(*ast.AttributeStmt)
		if !ok {
			return false, "unsupported statement in tls block"
		}
		switch as.Name.Name {
		case "insecure", "insecure_skip_verify":
			v, ok := literalBool(as.Value)
			if !ok {
				return false, "tls attribute is not a bool literal"
			}
			if v {
				insec = true
			}
		default:
			return false, fmt.Sprintf("unsupported tls attribute %q", as.Name.Name)
		}
	}
	return insec, ""
}

func parseEndpointOnlyBlock(b *ast.BlockStmt) (string, string) {
	if len(b.Body) == 0 {
		return "", "missing endpoint attribute"
	}
	var ep string
	for _, stmt := range b.Body {
		as, ok := stmt.(*ast.AttributeStmt)
		if !ok || as.Name.Name != "endpoint" {
			return "", "unsupported statement in receiver listener block"
		}
		v, ok := literalString(as.Value)
		if !ok {
			return "", "endpoint is not a literal string"
		}
		ep = v
	}
	return ep, ""
}

func parseSingleForwardDest(expr ast.Expr, destByKey map[string]model.Destination, wantType model.DestinationType) (*model.Destination, string) {
	chain, ok := singleArrayAccessChain(expr)
	if !ok || len(chain) < 3 {
		return nil, "forward_to is not a single receiver reference"
	}
	key := strings.Join(chain[:len(chain)-1], ".")
	d, exists := destByKey[key]
	if !exists || d.Type != wantType {
		return nil, fmt.Sprintf("forward_to target %q is not an adopted %s destination", key, wantType)
	}
	cp := d
	return &cp, ""
}

func singleArrayAccessChain(expr ast.Expr) ([]string, bool) {
	arr, ok := expr.(*ast.ArrayExpr)
	if !ok || len(arr.Elements) != 1 {
		return nil, false
	}
	return AccessChain(arr.Elements[0])
}

func literalString(expr ast.Expr) (string, bool) {
	lit, ok := expr.(*ast.LiteralExpr)
	if !ok || lit.Kind != token.STRING {
		return "", false
	}
	s, err := strconv.Unquote(lit.Value)
	if err != nil {
		return "", false
	}
	return s, true
}

func literalBool(expr ast.Expr) (bool, bool) {
	lit, ok := expr.(*ast.LiteralExpr)
	if !ok || lit.Kind != token.BOOL {
		return false, false
	}
	return lit.Value == "true", true
}

func literalInt(expr ast.Expr) (int, bool) {
	lit, ok := expr.(*ast.LiteralExpr)
	if !ok || lit.Kind != token.NUMBER {
		return 0, false
	}
	v, err := strconv.Atoi(lit.Value)
	if err != nil {
		return 0, false
	}
	return v, true
}

func literalStringSlice(expr ast.Expr) ([]string, bool) {
	arr, ok := expr.(*ast.ArrayExpr)
	if !ok {
		return nil, false
	}
	out := make([]string, 0, len(arr.Elements))
	for _, el := range arr.Elements {
		s, ok := literalString(el)
		if !ok {
			return nil, false
		}
		out = append(out, s)
	}
	return out, true
}

func literalStringMap(expr ast.Expr) (map[string]string, bool) {
	obj, ok := expr.(*ast.ObjectExpr)
	if !ok {
		return nil, false
	}
	out := make(map[string]string, len(obj.Fields))
	for _, f := range obj.Fields {
		key := f.Name.Name
		if f.Quoted && strings.HasPrefix(key, `"`) {
			if unq, err := strconv.Unquote(key); err == nil {
				key = unq
			}
		}
		val, ok := literalString(f.Value)
		if !ok {
			return nil, false
		}
		out[key] = val
	}
	return out, true
}

func mapsEqual(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if bv, ok := b[k]; !ok || bv != v {
			return false
		}
	}
	return true
}

func uniqueName(base string, used map[string]bool) string {
	name := base
	for i := 2; used[name]; i++ {
		name = fmt.Sprintf("%s-%d", base, i)
	}
	used[name] = true
	return name
}
