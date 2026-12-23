package river

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"sort"
	"strings"

	"github.com/dvargas1/forge/internal/catalog"
	"github.com/dvargas1/forge/internal/model"
)

// HashString returns the lowercase hex SHA-256 digest of s.
func HashString(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

// Compile renders a complete Alloy configuration file from opaque blocks,
// destinations, enabled integrations, and enabled raw blocks.
// It always validates the compiled output with grafana/alloy/syntax before returning.
func Compile(snap model.StateSnapshot, reg *catalog.Registry) (string, string, error) {
	if reg == nil {
		reg = catalog.DefaultRegistry()
	}

	var b strings.Builder

	// 1. Verbatim opaque blocks in position order.
	opaque := make([]model.OpaqueBlock, len(snap.OpaqueBlocks))
	copy(opaque, snap.OpaqueBlocks)
	sort.Slice(opaque, func(i, j int) bool {
		return opaque[i].Position < opaque[j].Position
	})
	for _, o := range opaque {
		if strings.TrimSpace(o.Content) == "" {
			continue
		}
		if b.Len() > 0 {
			b.WriteString("\n")
		}
		b.WriteString(o.Content)
		if !strings.HasSuffix(o.Content, "\n") {
			b.WriteString("\n")
		}
	}

	// 2. Managed section with deterministic ordering.
	if b.Len() > 0 {
		b.WriteString("\n")
	}
	b.WriteString(ManagedBeginMarker + "\n")
	b.WriteString("// Managed by Forge. Manual edits will be flagged as drift.\n")

	dests := make([]model.Destination, len(snap.Destinations))
	copy(dests, snap.Destinations)
	sort.Slice(dests, func(i, j int) bool {
		return dests[i].Name < dests[j].Name
	})
	destByName := make(map[string]model.Destination, len(dests))
	for _, d := range dests {
		destByName[d.Name] = d
		rendered, err := catalog.RenderDestination(d)
		if err != nil {
			return "", "", fmt.Errorf("render destination %q: %w", d.Name, err)
		}
		b.WriteString("\n")
		b.WriteString(rendered)
		if !strings.HasSuffix(rendered, "\n") {
			b.WriteString("\n")
		}
	}

	rctx := catalog.RenderContext{
		LookupDestination: func(name string) (*model.Destination, bool) {
			d, ok := destByName[name]
			if !ok {
				return nil, false
			}
			cp := d
			return &cp, true
		},
	}

	integs := make([]model.Integration, len(snap.Integrations))
	copy(integs, snap.Integrations)
	sort.Slice(integs, func(i, j int) bool {
		return integs[i].Name < integs[j].Name
	})
	for _, integ := range integs {
		if !integ.Enabled {
			continue
		}
		typ, ok := reg.Get(integ.Type)
		if !ok {
			return "", "", fmt.Errorf("unknown integration type %q for integration %q", integ.Type, integ.Name)
		}
		rendered, err := typ.Render(integ, rctx)
		if err != nil {
			return "", "", fmt.Errorf("render integration %q (%s): %w", integ.Name, integ.Type, err)
		}
		b.WriteString("\n")
		b.WriteString(rendered)
		if !strings.HasSuffix(rendered, "\n") {
			b.WriteString("\n")
		}
	}

	raws := make([]model.RawBlock, len(snap.RawBlocks))
	copy(raws, snap.RawBlocks)
	sort.Slice(raws, func(i, j int) bool {
		return raws[i].Name < raws[j].Name
	})
	for _, raw := range raws {
		if !raw.Enabled {
			continue
		}
		b.WriteString("\n")
		fmt.Fprintf(&b, "// forge:raw:%s\n", raw.Name)
		b.WriteString(raw.Content)
		if !strings.HasSuffix(raw.Content, "\n") {
			b.WriteString("\n")
		}
	}

	b.WriteString("\n" + ManagedEndMarker + "\n")
	out := b.String()

	if _, err := Parse("config.alloy", []byte(out)); err != nil {
		return "", "", fmt.Errorf("compiled River failed syntax check: %w", err)
	}
	return out, HashString(out), nil
}
