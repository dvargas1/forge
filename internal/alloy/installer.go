package alloy

import (
	"bufio"
	"context"
	"fmt"
	"os"
	"strings"
)

// DistroInfo identifies the Linux distribution family detected from /etc/os-release.
type DistroInfo struct {
	ID        string `json:"id"`
	IDLike    string `json:"id_like,omitempty"`
	VersionID string `json:"version_id,omitempty"`
	Family    string `json:"family"` // "debian" or "rhel"
}

// InstallOptions controls Alloy installation or upgrade planning.
type InstallOptions struct {
	Version string
	Upgrade bool
	DryRun  bool
	UseYum  bool // Use yum instead of dnf on RHEL family when dnf is unavailable.
}

// CommandStep represents one shell command (or file write) executed during install/upgrade.
type CommandStep struct {
	Description string   `json:"description"`
	Name        string   `json:"name"`
	Args        []string `json:"args,omitempty"`
	WriteFile   string   `json:"write_file,omitempty"`
	FileContent string   `json:"file_content,omitempty"`
	FileMode    os.FileMode `json:"-"`
}

// String formats a CommandStep for human-readable dry-run output.
func (s CommandStep) String() string {
	if s.WriteFile != "" {
		return fmt.Sprintf("write %s (%04o)\n%s", s.WriteFile, s.FileMode, strings.TrimSpace(s.FileContent))
	}
	return s.Name + " " + strings.Join(s.Args, " ")
}

// DetectDistro parses osReleasePath (default /etc/os-release) and maps to debian or rhel.
func DetectDistro(osReleasePath string) (DistroInfo, error) {
	if osReleasePath == "" {
		osReleasePath = "/etc/os-release"
	}
	f, err := os.Open(osReleasePath)
	if err != nil {
		return DistroInfo{}, fmt.Errorf("read %s: %w", osReleasePath, err)
	}
	defer f.Close()

	info := DistroInfo{}
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		v = strings.Trim(strings.TrimSpace(v), `"'`)
		switch k {
		case "ID":
			info.ID = strings.ToLower(v)
		case "ID_LIKE":
			info.IDLike = strings.ToLower(v)
		case "VERSION_ID":
			info.VersionID = v
		}
	}
	if err := sc.Err(); err != nil {
		return DistroInfo{}, err
	}

	combined := info.ID + " " + info.IDLike
	switch {
	case strings.Contains(combined, "debian") || strings.Contains(combined, "ubuntu"):
		info.Family = "debian"
	case strings.Contains(combined, "rhel") || strings.Contains(combined, "fedora") || strings.Contains(combined, "centos") || strings.Contains(combined, "rocky") || strings.Contains(combined, "almalinux"):
		info.Family = "rhel"
	default:
		return info, fmt.Errorf("unsupported Linux distribution %q (ID_LIKE=%q): supported families are apt (Debian/Ubuntu) and dnf/yum (RHEL/Rocky/AlmaLinux/Fedora)", info.ID, info.IDLike)
	}
	return info, nil
}

// PlanInstall builds the sequence of official Grafana repository steps to install or upgrade Alloy.
func PlanInstall(distro DistroInfo, opts InstallOptions) ([]CommandStep, error) {
	switch distro.Family {
	case "debian":
		pkg := "alloy"
		if opts.Version != "" {
			pkg = "alloy=" + opts.Version
		}
		installArgs := []string{"install", "-y"}
		desc := "Install Grafana Alloy"
		if opts.Upgrade {
			desc = "Upgrade Grafana Alloy"
			if opts.Version == "" {
				installArgs = append(installArgs, "--only-upgrade")
			}
		}
		installArgs = append(installArgs, pkg)

		return []CommandStep{
			{Description: "Update apt package index", Name: "apt-get", Args: []string{"update"}},
			{Description: "Install gpg and wget prerequisites", Name: "apt-get", Args: []string{"install", "-y", "gpg", "wget"}},
			{Description: "Ensure /etc/apt/keyrings exists", Name: "mkdir", Args: []string{"-p", "/etc/apt/keyrings"}},
			{Description: "Download Grafana APT GPG key", Name: "wget", Args: []string{"-q", "-O", "/etc/apt/keyrings/grafana.asc", "https://apt.grafana.com/gpg-full.key"}},
			{Description: "Set permissions on Grafana GPG key", Name: "chmod", Args: []string{"644", "/etc/apt/keyrings/grafana.asc"}},
			{
				Description: "Configure Grafana APT repository",
				WriteFile:   "/etc/apt/sources.list.d/grafana.list",
				FileMode:    0o644,
				FileContent: "deb [signed-by=/etc/apt/keyrings/grafana.asc] https://apt.grafana.com stable main\n",
			},
			{Description: "Refresh apt index with Grafana repo", Name: "apt-get", Args: []string{"update"}},
			{Description: desc, Name: "apt-get", Args: installArgs},
			{Description: "Enable and start alloy systemd service", Name: "systemctl", Args: []string{"enable", "--now", "alloy"}},
		}, nil

	case "rhel":
		pm := "dnf"
		if opts.UseYum {
			pm = "yum"
		}
		pkg := "alloy"
		if opts.Version != "" {
			pkg = "alloy-" + opts.Version
		}
		action := "install"
		desc := "Install Grafana Alloy"
		if opts.Upgrade {
			desc = "Upgrade Grafana Alloy"
			if opts.Version == "" {
				action = "upgrade"
			}
		}
		repoContent := `[grafana]
name=grafana
baseurl=https://rpm.grafana.com
repo_gpgcheck=1
enabled=1
gpgcheck=1
gpgkey=https://rpm.grafana.com/gpg.key
sslverify=1
`
		return []CommandStep{
			{Description: "Download Grafana RPM GPG key", Name: "wget", Args: []string{"-q", "-O", "/tmp/grafana-rpm.key", "https://rpm.grafana.com/gpg.key"}},
			{Description: "Import Grafana RPM GPG key", Name: "rpm", Args: []string{"--import", "/tmp/grafana-rpm.key"}},
			{
				Description: "Configure Grafana RPM repository",
				WriteFile:   "/etc/yum.repos.d/grafana.repo",
				FileMode:    0o644,
				FileContent: repoContent,
			},
			{Description: desc, Name: pm, Args: []string{action, "-y", pkg}},
			{Description: "Enable and start alloy systemd service", Name: "systemctl", Args: []string{"enable", "--now", "alloy"}},
		}, nil

	default:
		return nil, fmt.Errorf("unsupported distro family %q", distro.Family)
	}
}

// Execute runs the planned installation steps unless dryRun is true.
func Execute(ctx context.Context, sys *System, steps []CommandStep, dryRun bool) error {
	if dryRun {
		return nil
	}
	if sys == nil {
		sys = DefaultSystem()
	}
	for _, s := range steps {
		if s.WriteFile != "" {
			if err := AtomicWriteFile(s.WriteFile, []byte(s.FileContent), s.FileMode); err != nil {
				return fmt.Errorf("%s: %w", s.Description, err)
			}
			continue
		}
		if _, stderr, err := sys.Runner.Run(ctx, s.Name, s.Args...); err != nil {
			detail := strings.TrimSpace(stderr)
			if detail == "" {
				detail = err.Error()
			}
			return fmt.Errorf("%s failed: %s", s.Description, detail)
		}
	}
	return nil
}
