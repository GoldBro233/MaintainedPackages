package maintenance

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"unicode"
)

type Config struct {
	Packages []Package `json:"packages"`
}

type Package struct {
	Name         string `json:"name"`
	Enabled      bool   `json:"enabled"`
	UpstreamRepo string `json:"upstream_repo,omitempty"`
	TagPrefix    string `json:"tag_prefix,omitempty"`
	UpstreamURL  string `json:"upstream_url,omitempty"`
	VersionRegex string `json:"version_regex,omitempty"`
	// A component is a second upstream whose version follows the primary one
	// in pkgver as <upstream>_<component>.
	ComponentRepo      string   `json:"component_repo,omitempty"`
	ComponentTagPrefix string   `json:"component_tag_prefix,omitempty"`
	AURExtraFiles      []string `json:"aur_extra_files"`
}

func isSafeHTTPSURL(raw string) bool {
	if raw == "" || strings.ContainsRune(raw, '\'') {
		return false
	}
	for _, r := range raw {
		if r < 32 || r == 127 || unicode.IsSpace(r) {
			return false
		}
	}
	parsed, err := url.Parse(raw)
	return err == nil && parsed.Scheme == "https" && parsed.Host != ""
}

var packageNamePattern = regexp.MustCompile(`^[a-z0-9][a-z0-9@._+\-]*$`)
var upstreamRepoPattern = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9-]{0,37}[A-Za-z0-9])?/[A-Za-z0-9_.\-]{1,100}$`)
var tagPrefixPattern = regexp.MustCompile(`^[A-Za-z0-9._+\-]*$`)

func parseGitHubUpstream(repoField, prefixField json.RawMessage) (repo, prefix string, err error) {
	repo, err = jsonString(repoField)
	if err != nil || !upstreamRepoPattern.MatchString(repo) {
		return "", "", fmt.Errorf("invalid repository")
	}
	if name := strings.SplitN(repo, "/", 2)[1]; name == "." || name == ".." {
		return "", "", fmt.Errorf("invalid repository")
	}
	prefix, err = jsonString(prefixField)
	if err != nil || !tagPrefixPattern.MatchString(prefix) {
		return "", "", fmt.Errorf("invalid tag prefix")
	}
	return repo, prefix, nil
}

func jsonObject(data []byte) (map[string]json.RawMessage, error) {
	var object map[string]json.RawMessage
	if err := json.Unmarshal(data, &object); err != nil {
		return nil, err
	}
	if object == nil {
		return nil, fmt.Errorf("expected JSON object")
	}
	return object, nil
}

func jsonString(data json.RawMessage) (string, error) {
	var value *string
	if err := json.Unmarshal(data, &value); err != nil {
		return "", err
	}
	if value == nil {
		return "", fmt.Errorf("expected string")
	}
	return *value, nil
}

func parseConfig(data []byte) (Config, error) {
	invalid := func(err error) (Config, error) { return Config{}, fmt.Errorf("Invalid packages.json: %w", err) }
	object, err := jsonObject(data)
	if err != nil {
		return invalid(err)
	}
	if len(object) != 1 || object["packages"] == nil {
		return invalid(fmt.Errorf("expected only packages"))
	}
	var records []json.RawMessage
	if err := json.Unmarshal(object["packages"], &records); err != nil {
		return invalid(err)
	}
	if records == nil {
		return invalid(fmt.Errorf("packages must be an array"))
	}
	config := Config{Packages: make([]Package, 0, len(records))}
	seen := make(map[string]bool, len(records))
	for _, record := range records {
		fields, err := jsonObject(record)
		if err != nil {
			return invalid(err)
		}
		for key := range fields {
			switch key {
			case "name", "enabled", "upstream_repo", "tag_prefix", "upstream_url", "version_regex", "component_repo", "component_tag_prefix", "aur_extra_files":
			default:
				return invalid(fmt.Errorf("unknown package field %q", key))
			}
		}
		p := Package{AURExtraFiles: []string{}}
		p.Name, err = jsonString(fields["name"])
		if err != nil || !packageNamePattern.MatchString(p.Name) {
			return invalid(fmt.Errorf("invalid package name"))
		}
		hasGitHub := fields["upstream_repo"] != nil || fields["tag_prefix"] != nil
		hasRedirect := fields["upstream_url"] != nil || fields["version_regex"] != nil
		if hasGitHub && hasRedirect {
			return invalid(fmt.Errorf("cannot mix upstream_repo/tag_prefix with upstream_url/version_regex for %s", p.Name))
		}
		if !hasGitHub && !hasRedirect {
			return invalid(fmt.Errorf("missing upstream configuration for %s", p.Name))
		}
		if hasGitHub {
			p.UpstreamRepo, p.TagPrefix, err = parseGitHubUpstream(fields["upstream_repo"], fields["tag_prefix"])
			if err != nil {
				return invalid(fmt.Errorf("invalid upstream_repo/tag_prefix for %s: %w", p.Name, err))
			}
		} else {
			p.UpstreamURL, err = jsonString(fields["upstream_url"])
			if err != nil || !isSafeHTTPSURL(p.UpstreamURL) {
				return invalid(fmt.Errorf("invalid upstream_url for %s", p.Name))
			}
			p.VersionRegex, err = jsonString(fields["version_regex"])
			if err != nil || p.VersionRegex == "" {
				return invalid(fmt.Errorf("invalid version_regex for %s", p.Name))
			}
			re, err := regexp.Compile(p.VersionRegex)
			if err != nil || re.NumSubexp() != 1 {
				return invalid(fmt.Errorf("version_regex must compile with exactly one capture group for %s", p.Name))
			}
		}
		if fields["component_repo"] != nil || fields["component_tag_prefix"] != nil {
			p.ComponentRepo, p.ComponentTagPrefix, err = parseGitHubUpstream(fields["component_repo"], fields["component_tag_prefix"])
			if err != nil {
				return invalid(fmt.Errorf("invalid component_repo/component_tag_prefix for %s: %w", p.Name, err))
			}
		}
		var enabled *bool
		if err := json.Unmarshal(fields["enabled"], &enabled); err != nil || enabled == nil {
			return invalid(fmt.Errorf("enabled must be a boolean for %s", p.Name))
		}
		p.Enabled = *enabled
		if raw := fields["aur_extra_files"]; raw != nil && !bytes.Equal(bytes.TrimSpace(raw), []byte("null")) && !bytes.Equal(bytes.TrimSpace(raw), []byte("false")) {
			var extras []json.RawMessage
			if err := json.Unmarshal(raw, &extras); err != nil || extras == nil {
				return invalid(fmt.Errorf("aur_extra_files must be an array for %s", p.Name))
			}
			unique := make(map[string]bool, len(extras))
			for _, extra := range extras {
				file, err := jsonString(extra)
				if err != nil || !validExtraPath(file) || unique[file] {
					return invalid(fmt.Errorf("invalid or duplicate aur_extra_files for %s", p.Name))
				}
				unique[file] = true
				p.AURExtraFiles = append(p.AURExtraFiles, file)
			}
		}
		if seen[p.Name] {
			return invalid(fmt.Errorf("duplicate package %s", p.Name))
		}
		seen[p.Name] = true
		config.Packages = append(config.Packages, p)
	}
	return config, nil
}

func validExtraPath(path string) bool {
	if path == "" || strings.Contains(path, "\\") || path == "PKGBUILD" || path == ".SRCINFO" {
		return false
	}
	for _, c := range path {
		if c < 32 || c == 127 {
			return false
		}
	}
	for _, part := range strings.Split(path, "/") {
		switch part {
		case "", ".", "..", ".git", "src", "pkg":
			return false
		}
	}
	return true
}

func loadConfig(root string) (Config, error) {
	data, err := readRegularFile(filepath.Join(root, "packages.json"))
	if err != nil {
		return Config{}, err
	}
	config, err := parseConfig(data)
	if err != nil {
		return Config{}, err
	}
	for _, p := range config.Packages {
		for _, file := range []string{"PKGBUILD", ".SRCINFO"} {
			if err := regularFile(filepath.Join(root, "packages", p.Name, file)); err != nil {
				return Config{}, err
			}
		}
		for _, extra := range p.AURExtraFiles {
			path, err := safePath(filepath.Join(root, "packages", p.Name, extra))
			if err != nil {
				return Config{}, err
			}
			if _, err := os.Lstat(path); err == nil {
				if err := regularFile(path); err != nil {
					return Config{}, err
				}
			} else if !os.IsNotExist(err) {
				return Config{}, err
			}
		}
	}
	return config, nil
}

func (c Config) selectPackage(name string) (Package, error) {
	for _, p := range c.Packages {
		if p.Name == name {
			if !p.Enabled {
				return Package{}, fmt.Errorf("Disabled package: %s", name)
			}
			return p, nil
		}
	}
	return Package{}, fmt.Errorf("Unknown package: %s", name)
}

func (p Package) ManagedFiles() []string {
	files := make([]string, 0, len(p.AURExtraFiles)+2)
	files = append(files, "PKGBUILD", ".SRCINFO")
	return append(files, p.AURExtraFiles...)
}
