package alloy

import (
	"context"
	"fmt"
	"os"
	"strings"

	"github.com/dvargas1/forge/internal/river"
)

// ValidationResult reports the outcome of Forge's 2-layer configuration validation.
type ValidationResult struct {
	Valid                bool   `json:"valid"`
	SyntaxChecked        bool   `json:"syntax_checked"`
	AlloyBinaryAvailable bool   `json:"alloy_binary_available"`
	AlloyValidateRan     bool   `json:"alloy_validate_ran"`
	AlloyBinPath         string `json:"alloy_bin_path,omitempty"`
	Message              string `json:"message,omitempty"`
	Error                string `json:"error,omitempty"`
}

// Validate runs:
//  1. Layer 1 (always): grafana/alloy/syntax parse check.
//  2. Layer 2 (when alloy binary is available): `alloy validate <tmpfile>`.
func Validate(ctx context.Context, sys *System, renderedConfig string, alloyBin string, extraArgs []string) (*ValidationResult, error) {
	if sys == nil {
		sys = DefaultSystem()
	}
	res := &ValidationResult{SyntaxChecked: true}

	if _, err := river.Parse("config.alloy", []byte(renderedConfig)); err != nil {
		res.Error = err.Error()
		return res, fmt.Errorf("layer 1 syntax validation failed: %w", err)
	}

	bin := alloyBin
	if bin == "" {
		if found, err := sys.LookPath("alloy"); err == nil {
			bin = found
		}
	} else {
		if _, err := os.Stat(bin); err != nil {
			if found, lerr := sys.LookPath(bin); lerr == nil {
				bin = found
			} else {
				bin = ""
			}
		}
	}

	if bin == "" {
		res.Valid = true
		res.AlloyBinaryAvailable = false
		res.Message = "syntax check passed (alloy binary not found; skipped layer 2 `alloy validate`)"
		return res, nil
	}

	res.AlloyBinaryAvailable = true
	res.AlloyBinPath = bin

	tmp, err := os.CreateTemp("", "forge-validate-*.alloy")
	if err != nil {
		return res, fmt.Errorf("create temp validation file: %w", err)
	}
	tmpPath := tmp.Name()
	defer os.Remove(tmpPath)

	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return res, fmt.Errorf("chmod temp validation file: %w", err)
	}
	if _, err := tmp.WriteString(renderedConfig); err != nil {
		_ = tmp.Close()
		return res, fmt.Errorf("write temp validation file: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return res, fmt.Errorf("close temp validation file: %w", err)
	}

	args := append([]string{"validate"}, extraArgs...)
	args = append(args, tmpPath)
	stdout, stderr, err := sys.Runner.Run(ctx, bin, args...)
	res.AlloyValidateRan = true
	if err != nil {
		detail := strings.TrimSpace(stderr)
		if detail == "" {
			detail = strings.TrimSpace(stdout)
		}
		if detail == "" {
			detail = err.Error()
		}
		res.Error = detail
		return res, fmt.Errorf("layer 2 `alloy validate` failed: %s", detail)
	}

	res.Valid = true
	res.Message = "syntax check and `alloy validate` passed"
	return res, nil
}
