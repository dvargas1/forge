package alloy

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"regexp"
	"strings"
	"time"

	"github.com/dvargas1/forge/internal/model"
)

const (
	// DefaultConfigPath is the standard Alloy configuration file path on Linux.
	DefaultConfigPath = "/etc/alloy/config.alloy"
	// DefaultHTTPAddr is Alloy's default local HTTP server listen address.
	DefaultHTTPAddr = "127.0.0.1:12345"
)

// DetectOptions configures how local Alloy installation and paths are discovered.
type DetectOptions struct {
	AlloyBin   string
	ConfigPath string
	HTTPAddr   string
	EnvFiles   []string // Defaults to /etc/default/alloy, /etc/sysconfig/alloy
}

var (
	versionRe    = regexp.MustCompile(`v?\d+\.\d+\.\d+(?:-[0-9A-Za-z.-]+)?`)
	listenAddrRe = regexp.MustCompile(`--server\.http\.listen-addr[=\s]+([^\s"']+)`)
)

// ResolveConfigPath returns the effective Alloy config path using explicit override,
// env files, or DefaultConfigPath.
func ResolveConfigPath(explicit string, envFiles []string) string {
	if explicit != "" {
		return explicit
	}
	if len(envFiles) == 0 {
		envFiles = []string{"/etc/default/alloy", "/etc/sysconfig/alloy"}
	}
	for _, f := range envFiles {
		vars := parseEnvFile(f)
		if cfg := vars["CONFIG_FILE"]; cfg != "" {
			return cfg
		}
	}
	return DefaultConfigPath
}

// ResolveHTTPAddr returns the effective Alloy HTTP address using explicit override,
// CUSTOM_ARGS in env files, or DefaultHTTPAddr.
func ResolveHTTPAddr(explicit string, envFiles []string) string {
	if explicit != "" {
		return normalizeHTTPAddr(explicit)
	}
	if len(envFiles) == 0 {
		envFiles = []string{"/etc/default/alloy", "/etc/sysconfig/alloy"}
	}
	for _, f := range envFiles {
		vars := parseEnvFile(f)
		if m := listenAddrRe.FindStringSubmatch(vars["CUSTOM_ARGS"]); len(m) == 2 {
			return normalizeHTTPAddr(m[1])
		}
	}
	return DefaultHTTPAddr
}

func normalizeHTTPAddr(addr string) string {
	addr = strings.TrimSpace(addr)
	if strings.HasPrefix(addr, "0.0.0.0:") {
		return "127.0.0.1:" + strings.TrimPrefix(addr, "0.0.0.0:")
	}
	if strings.HasPrefix(addr, ":") {
		return "127.0.0.1" + addr
	}
	return addr
}

// Detect inspects the local host for the Alloy binary, version, systemd status, and readiness.
func Detect(ctx context.Context, sys *System, opts DetectOptions) model.AlloyInfo {
	if sys == nil {
		sys = DefaultSystem()
	}
	info := model.AlloyInfo{
		ConfigPath:    ResolveConfigPath(opts.ConfigPath, opts.EnvFiles),
		HTTPAddr:      ResolveHTTPAddr(opts.HTTPAddr, opts.EnvFiles),
		ServiceStatus: "unknown",
	}

	bin := opts.AlloyBin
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

	if bin != "" {
		info.Installed = true
		info.BinaryPath = bin
		if stdout, stderr, err := sys.Runner.Run(ctx, bin, "--version"); err == nil {
			combined := strings.TrimSpace(stdout + "\n" + stderr)
			if m := versionRe.FindString(combined); m != "" {
				info.Version = m
			} else {
				info.Version = strings.Split(combined, "\n")[0]
			}
		}
	}

	if _, err := sys.LookPath("systemctl"); err == nil {
		stdout, _, runErr := sys.Runner.Run(ctx, "systemctl", "is-active", "alloy")
		status := strings.TrimSpace(stdout)
		if status == "" {
			if runErr == nil {
				status = "active"
			} else {
				status = "inactive"
			}
		}
		info.ServiceStatus = status
		info.ServiceActive = status == "active"
	} else {
		info.ServiceStatus = "unavailable"
	}

	info.Ready = CheckReady(ctx, sys, info.HTTPAddr)
	return info
}

// CheckReady queries Alloy's GET /-/ready endpoint.
func CheckReady(ctx context.Context, sys *System, httpAddr string) bool {
	if httpAddr == "" {
		return false
	}
	rctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	url := fmt.Sprintf("http://%s/-/ready", strings.TrimPrefix(strings.TrimPrefix(httpAddr, "http://"), "https://"))
	req, err := http.NewRequestWithContext(rctx, http.MethodGet, url, nil)
	if err != nil {
		return false
	}
	resp, err := sys.HTTP.Do(req)
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, resp.Body)
	return resp.StatusCode == http.StatusOK
}

func parseEnvFile(path string) map[string]string {
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()

	vars := make(map[string]string)
	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		line = strings.TrimPrefix(line, "export ")
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		v = strings.TrimSpace(v)
		v = strings.Trim(v, `"'`)
		vars[strings.TrimSpace(k)] = v
	}
	return vars
}
