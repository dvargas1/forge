package cli

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/spf13/cobra"
	"golang.org/x/term"

	"github.com/dvargas1/forge/internal/engine"
	"github.com/dvargas1/forge/internal/secrets"
	"github.com/dvargas1/forge/internal/store/sqlite"
)

const (
	defaultStateDir   = "/var/lib/forge"
	defaultSecretsDir = "/etc/alloy/secrets"
)

// GlobalOptions holds persistent CLI flags shared across all commands.
type GlobalOptions struct {
	ConfigPath string
	StateDir   string
	SecretsDir string
	AlloyBin   string
	AlloyAddr  string
	JSONOutput bool
}

type appContext struct {
	opts    GlobalOptions
	version string
}

// NewRootCmd constructs the root `forge` Cobra command.
func NewRootCmd(version string) *cobra.Command {
	app := &appContext{
		version: version,
		opts: GlobalOptions{
			ConfigPath: os.Getenv("FORGE_CONFIG"),
			StateDir:   envOrDefault("FORGE_STATE_DIR", defaultStateDir),
			SecretsDir: envOrDefault("FORGE_SECRETS_DIR", defaultSecretsDir),
			AlloyBin:   os.Getenv("FORGE_ALLOY_BIN"),
			AlloyAddr:  os.Getenv("FORGE_ALLOY_ADDR"),
		},
	}

	root := &cobra.Command{
		Use:           "forge",
		Short:         "Manage Grafana Alloy configuration and lifecycle",
		Long:          "Forge is a single static Go binary that installs, validates, and manages Grafana Alloy locally (v1) and across fleets (v1.5).",
		SilenceUsage:  true,
		SilenceErrors: true,
	}

	pf := root.PersistentFlags()
	pf.StringVar(&app.opts.ConfigPath, "config", app.opts.ConfigPath, "Alloy config file path (env: FORGE_CONFIG; default auto-detected or /etc/alloy/config.alloy)")
	pf.StringVar(&app.opts.StateDir, "state-dir", app.opts.StateDir, "Forge state directory containing forge.db and backups (env: FORGE_STATE_DIR)")
	pf.StringVar(&app.opts.SecretsDir, "secrets-dir", app.opts.SecretsDir, "Directory for Alloy secret files (env: FORGE_SECRETS_DIR)")
	pf.StringVar(&app.opts.AlloyBin, "alloy-bin", app.opts.AlloyBin, "Path to alloy binary (env: FORGE_ALLOY_BIN)")
	pf.StringVar(&app.opts.AlloyAddr, "alloy-addr", app.opts.AlloyAddr, "Alloy local HTTP listen address (env: FORGE_ALLOY_ADDR)")
	pf.BoolVar(&app.opts.JSONOutput, "json", false, "Emit machine-readable JSON output")

	root.AddCommand(
		app.newVersionCmd(),
		app.newStatusCmd(),
		app.newAdoptCmd(),
		app.newDestinationCmd(),
		app.newIntegrationCmd(),
		app.newRawCmd(),
		app.newDiffCmd(),
		app.newValidateCmd(),
		app.newApplyCmd(),
		app.newHistoryCmd(),
		app.newRollbackCmd(),
		app.newAlloyCmd(),
	)
	return root
}

func (a *appContext) withEngine(cmd *cobra.Command, fn func(eng *engine.Engine) error) error {
	dbPath := filepath.Join(a.opts.StateDir, "forge.db")
	st, err := sqlite.Open(dbPath)
	if err != nil {
		return err
	}
	defer st.Close()

	sec := secrets.NewManager(a.opts.SecretsDir)
	sec.OnWarning = func(msg string) {
		fmt.Fprintf(cmd.ErrOrStderr(), "warning: %s\n", msg)
	}

	eng := engine.New(engine.Options{
		ConfigPath: a.opts.ConfigPath,
		StateDir:   a.opts.StateDir,
		SecretsDir: a.opts.SecretsDir,
		AlloyBin:   a.opts.AlloyBin,
		AlloyAddr:  a.opts.AlloyAddr,
		Store:      st,
		Secrets:    sec,
	})
	return fn(eng)
}

func (a *appContext) printJSON(cmd *cobra.Command, v any) error {
	enc := json.NewEncoder(cmd.OutOrStdout())
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}

func confirmAction(cmd *cobra.Command, prompt string, yes bool) (bool, error) {
	if yes {
		return true, nil
	}
	in := cmd.InOrStdin()
	if f, ok := in.(*os.File); ok && !term.IsTerminal(int(f.Fd())) {
		return false, errors.New("non-interactive terminal detected; pass --yes to confirm")
	}
	fmt.Fprintf(cmd.OutOrStdout(), "%s [y/N]: ", prompt)
	reader := bufio.NewReader(in)
	line, err := reader.ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return false, err
	}
	ans := strings.ToLower(strings.TrimSpace(line))
	return ans == "y" || ans == "yes", nil
}

func readSecretValue(cmd *cobra.Command, fromStdin bool, fromFile string, required bool) ([]byte, error) {
	if fromStdin && fromFile != "" {
		return nil, errors.New("specify only one of --secret-stdin or --secret-file")
	}
	if fromStdin {
		data, err := io.ReadAll(cmd.InOrStdin())
		if err != nil {
			return nil, fmt.Errorf("read secret from stdin: %w", err)
		}
		return data, nil
	}
	if fromFile != "" {
		data, err := os.ReadFile(fromFile)
		if err != nil {
			return nil, fmt.Errorf("read secret file %s: %w", fromFile, err)
		}
		return data, nil
	}
	if !required {
		return nil, nil
	}
	if f, ok := cmd.InOrStdin().(*os.File); ok && term.IsTerminal(int(f.Fd())) {
		fmt.Fprint(cmd.ErrOrStderr(), "Enter secret value: ")
		b, err := term.ReadPassword(int(f.Fd()))
		fmt.Fprintln(cmd.ErrOrStderr())
		if err != nil {
			return nil, fmt.Errorf("read secret from terminal: %w", err)
		}
		return b, nil
	}
	return nil, errors.New("secret required: provide --secret-stdin, --secret-file, or run in an interactive terminal")
}

func parseKeyValueSlice(items []string) (map[string]string, error) {
	if len(items) == 0 {
		return nil, nil
	}
	out := make(map[string]string, len(items))
	for _, item := range items {
		k, v, ok := strings.Cut(item, "=")
		if !ok || strings.TrimSpace(k) == "" {
			return nil, fmt.Errorf("invalid key=value pair %q", item)
		}
		out[strings.TrimSpace(k)] = v
	}
	return out, nil
}

func envOrDefault(key, def string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return def
}
