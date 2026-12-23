package river

import (
	"errors"
	"strings"
)

const (
	// ManagedBeginMarker marks the start of the Forge-managed section in config.alloy.
	ManagedBeginMarker = "// --- forge:managed:begin ---"
	// ManagedEndMarker marks the end of the Forge-managed section in config.alloy.
	ManagedEndMarker = "// --- forge:managed:end ---"
)

// SplitManagedSection splits src into user-owned prefix, Forge-managed body
// (excluding the marker lines), and user-owned suffix.
func SplitManagedSection(src string) (before, managed, after string, hasMarkers bool, err error) {
	beginIdx := strings.Index(src, ManagedBeginMarker)
	endIdx := strings.Index(src, ManagedEndMarker)

	if beginIdx == -1 && endIdx == -1 {
		return src, "", "", false, nil
	}
	if beginIdx == -1 || endIdx == -1 {
		return "", "", "", false, errors.New("malformed config: unpaired forge managed section markers")
	}
	if endIdx < beginIdx {
		return "", "", "", false, errors.New("malformed config: forge managed end marker appears before begin marker")
	}
	if strings.Count(src, ManagedBeginMarker) > 1 || strings.Count(src, ManagedEndMarker) > 1 {
		return "", "", "", false, errors.New("malformed config: duplicate forge managed section markers")
	}

	before = src[:beginIdx]
	afterBegin := src[beginIdx+len(ManagedBeginMarker):]
	if strings.HasPrefix(afterBegin, "\r\n") {
		afterBegin = afterBegin[2:]
	} else if strings.HasPrefix(afterBegin, "\n") {
		afterBegin = afterBegin[1:]
	}
	relEnd := strings.Index(afterBegin, ManagedEndMarker)
	managed = afterBegin[:relEnd]
	afterEnd := afterBegin[relEnd+len(ManagedEndMarker):]
	if strings.HasPrefix(afterEnd, "\r\n") {
		afterEnd = afterEnd[2:]
	} else if strings.HasPrefix(afterEnd, "\n") {
		afterEnd = afterEnd[1:]
	}
	after = afterEnd
	return before, managed, after, true, nil
}

// StripManagedMarkerLines removes only the Forge managed begin/end marker lines
// and the standard header comment line so re-adoption can parse all blocks uniformly.
func StripManagedMarkerLines(src string) string {
	lines := strings.Split(src, "\n")
	out := make([]string, 0, len(lines))
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if trimmed == ManagedBeginMarker || trimmed == ManagedEndMarker {
			continue
		}
		if trimmed == "// Managed by Forge. Manual edits will be flagged as drift." {
			continue
		}
		if strings.HasPrefix(trimmed, "// forge:raw:") {
			continue
		}
		out = append(out, line)
	}
	return strings.Join(out, "\n")
}
