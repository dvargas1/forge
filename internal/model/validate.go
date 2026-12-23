package model

import (
	"fmt"
	"regexp"
	"strings"
)

var (
	nameRe       = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,62}$`)
	riverLabelRe = regexp.MustCompile(`^[a-zA-Z_][a-zA-Z0-9_]*$`)
	nonIdentRe   = regexp.MustCompile(`[^a-zA-Z0-9_]+`)
)

// ValidateName verifies that a Forge object name matches [a-z0-9][a-z0-9_-]{0,62}.
func ValidateName(name string) error {
	if !nameRe.MatchString(name) {
		return fmt.Errorf("invalid name %q: must match ^[a-z0-9][a-z0-9_-]{0,62}$", name)
	}
	return nil
}

// ValidateRiverLabel verifies that a label is a valid River identifier.
func ValidateRiverLabel(label string) error {
	if !riverLabelRe.MatchString(label) {
		return fmt.Errorf("invalid River label %q: must match ^[a-zA-Z_][a-zA-Z0-9_]*$", label)
	}
	return nil
}

// SanitizeRiverLabel builds a deterministic valid River identifier from a prefix and name.
func SanitizeRiverLabel(prefix, name string) string {
	clean := strings.ReplaceAll(strings.TrimSpace(name), "-", "_")
	clean = nonIdentRe.ReplaceAllString(clean, "_")
	clean = strings.Trim(clean, "_")
	if prefix != "" {
		cleanPrefix := nonIdentRe.ReplaceAllString(strings.ReplaceAll(prefix, "-", "_"), "_")
		cleanPrefix = strings.Trim(cleanPrefix, "_")
		if clean == "" {
			clean = cleanPrefix
		} else {
			clean = cleanPrefix + "_" + clean
		}
	}
	if clean == "" {
		return "forge_item"
	}
	if clean[0] >= '0' && clean[0] <= '9' {
		clean = "f_" + clean
	}
	return clean
}

// SanitizeName converts an arbitrary label (such as an adopted River label)
// into a valid Forge object name.
func SanitizeName(raw string) string {
	s := strings.ToLower(strings.TrimSpace(raw))
	s = strings.Map(func(r rune) rune {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '_' || r == '-' {
			return r
		}
		return '-'
	}, s)
	s = strings.Trim(s, "-_")
	if s == "" {
		return "item"
	}
	if len(s) > 63 {
		s = s[:63]
	}
	return s
}

// ValidateDestinationType checks whether t is a supported DestinationType.
func ValidateDestinationType(t DestinationType) error {
	switch t {
	case DestinationPrometheus, DestinationLoki, DestinationOTLP:
		return nil
	default:
		return fmt.Errorf("unsupported destination type %q (expected prometheus, loki, or otlp)", t)
	}
}

// ValidateAuthType checks whether a is a supported AuthType.
func ValidateAuthType(a AuthType) error {
	switch a {
	case "", AuthNone, AuthBasic, AuthBearer:
		return nil
	default:
		return fmt.Errorf("unsupported auth type %q (expected none, basic, or bearer)", a)
	}
}
