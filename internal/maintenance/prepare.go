package maintenance

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

type upstreamRelease struct {
	Version string
	URL     string
}

func (s *Service) latestVersion(ctx context.Context, p Package) (string, error) {
	release, err := s.latestRelease(ctx, p)
	if err != nil {
		return "", err
	}
	return release.Version, nil
}

func (s *Service) latestRelease(ctx context.Context, p Package) (upstreamRelease, error) {
	if p.UpstreamURL != "" {
		return s.latestRedirectRelease(ctx, p)
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://api.github.com/repos/"+p.UpstreamRepo+"/releases/latest", nil)
	if err != nil {
		return upstreamRelease{}, err
	}
	response, err := s.client.Do(request)
	if err != nil {
		return upstreamRelease{}, fmt.Errorf("Cannot fetch upstream release: %w", err)
	}
	defer response.Body.Close()
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return upstreamRelease{}, fmt.Errorf("Cannot fetch upstream release: HTTP %d", response.StatusCode)
	}
	var release struct {
		TagName *string `json:"tag_name"`
	}
	decoder := json.NewDecoder(response.Body)
	if err := decoder.Decode(&release); err != nil {
		return upstreamRelease{}, fmt.Errorf("Invalid upstream release: %w", err)
	}
	var trailing any
	if err := decoder.Decode(&trailing); err != io.EOF {
		return upstreamRelease{}, fmt.Errorf("Invalid upstream release JSON")
	}
	if release.TagName == nil {
		return upstreamRelease{}, fmt.Errorf("Missing upstream tag")
	}
	tag := *release.TagName
	if !strings.HasPrefix(tag, p.TagPrefix) {
		return upstreamRelease{}, fmt.Errorf("Unexpected upstream tag prefix: %s", tag)
	}
	version := strings.TrimPrefix(tag, p.TagPrefix)
	if !decimalVersionPattern.MatchString(version) {
		return upstreamRelease{}, fmt.Errorf("Unexpected upstream tag format: %s", tag)
	}
	return upstreamRelease{Version: version}, nil
}

// resolveUpdate returns the pkgver to package and whether it is newer than
// current. Each half of a combined pkgver advances independently and is never
// downgraded. URL is only set when the primary upstream itself advanced.
func (s *Service) resolveUpdate(ctx context.Context, p Package, current string) (upstreamRelease, bool, error) {
	primary, component, combined := strings.Cut(current, "_")
	if combined != (p.ComponentRepo != "") {
		return upstreamRelease{}, false, fmt.Errorf("pkgver %s does not match the component configuration of %s", current, p.Name)
	}
	latest, err := s.latestRelease(ctx, p)
	if err != nil {
		return upstreamRelease{}, false, err
	}
	order, err := s.compareVersions(ctx, latest.Version, primary)
	if err != nil {
		return upstreamRelease{}, false, err
	}
	newer := order > 0
	if !newer {
		latest = upstreamRelease{Version: primary}
	}
	if !combined {
		return latest, newer, nil
	}
	latestComponent, err := s.latestVersion(ctx, Package{UpstreamRepo: p.ComponentRepo, TagPrefix: p.ComponentTagPrefix})
	if err != nil {
		return upstreamRelease{}, false, fmt.Errorf("Component %s: %w", p.ComponentRepo, err)
	}
	order, err = s.compareVersions(ctx, latestComponent, component)
	if err != nil {
		return upstreamRelease{}, false, err
	}
	if order > 0 {
		component = latestComponent
		newer = true
	}
	latest.Version += "_" + component
	return latest, newer, nil
}

func (s *Service) latestRedirectRelease(ctx context.Context, p Package) (upstreamRelease, error) {
	re, err := regexp.Compile(p.VersionRegex)
	if err != nil || re.NumSubexp() != 1 {
		return upstreamRelease{}, fmt.Errorf("Invalid version_regex for %s", p.Name)
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodHead, p.UpstreamURL, nil)
	if err != nil {
		return upstreamRelease{}, err
	}
	client := *s.client
	client.CheckRedirect = func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}
	response, err := client.Do(request)
	if err != nil {
		return upstreamRelease{}, fmt.Errorf("Cannot check upstream redirect: %w", err)
	}
	defer response.Body.Close()
	switch response.StatusCode {
	case http.StatusMovedPermanently, http.StatusFound, http.StatusSeeOther, http.StatusTemporaryRedirect, http.StatusPermanentRedirect:
	default:
		return upstreamRelease{}, fmt.Errorf("Expected redirect from upstream URL, got HTTP %d", response.StatusCode)
	}
	location := response.Header.Get("Location")
	if location == "" {
		return upstreamRelease{}, fmt.Errorf("Missing Location header in upstream redirect")
	}
	resolved, err := request.URL.Parse(location)
	if err != nil {
		return upstreamRelease{}, fmt.Errorf("Invalid Location header %q: %w", location, err)
	}
	resolvedURL := resolved.String()
	if !isSafeHTTPSURL(resolvedURL) {
		return upstreamRelease{}, fmt.Errorf("Unsafe or non-HTTPS redirect URL: %q", resolvedURL)
	}
	match := re.FindStringSubmatch(resolvedURL)
	if len(match) != 2 || !decimalVersionPattern.MatchString(match[1]) {
		return upstreamRelease{}, fmt.Errorf("Redirect URL does not match version_regex: %s", resolvedURL)
	}
	return upstreamRelease{Version: match[1], URL: resolvedURL}, nil
}

// Keep verified downloads beside the trusted recipe even when makepkg.conf
// configures a shared SRCDEST. Other build and compiler settings stay inherited.
func (s *Service) prepareTool(ctx context.Context, dir, name string, stdout io.Writer, args ...string) error {
	return s.runner.Run(ctx, Command{Name: name, Args: args, Dir: dir, Env: []string{"SRCDEST=" + dir}, Stdout: stdout, Stderr: s.stderr})
}

func (s *Service) metadata(ctx context.Context, dir, name string) ([]byte, Metadata, error) {
	var output bytes.Buffer
	if err := s.prepareTool(ctx, dir, "makepkg", &output, "--printsrcinfo"); err != nil {
		return nil, Metadata{}, fmt.Errorf("Cannot read trusted package metadata: %w", err)
	}
	data := output.Bytes()
	parsed, err := parseMetadata(data, name)
	return data, parsed, err
}

// Only replace whole static assignment lines, leaving every other byte intact.
func updatedPKGBUILD(data []byte, version, upstreamURL string) ([]byte, error) {
	if upstreamURL != "" && !isSafeHTTPSURL(upstreamURL) {
		return nil, fmt.Errorf("Invalid upstream URL: %q", upstreamURL)
	}
	lines := bytes.SplitAfter(data, []byte("\n"))
	keys := []string{"pkgver", "pkgrel"}
	if upstreamURL != "" {
		keys = append(keys, "_upstream_url")
	}
	for _, key := range keys {
		count := 0
		for _, line := range lines {
			if bytes.HasPrefix(line, []byte(key+"=")) {
				count++
			}
		}
		if count != 1 {
			return nil, fmt.Errorf("Expected one static %s assignment", key)
		}
	}
	var output bytes.Buffer
	for _, line := range lines {
		replacement := ""
		if bytes.HasPrefix(line, []byte("pkgver=")) {
			replacement = "pkgver=" + version
		}
		if bytes.HasPrefix(line, []byte("pkgrel=")) {
			replacement = "pkgrel=1"
		}
		if upstreamURL != "" && bytes.HasPrefix(line, []byte("_upstream_url=")) {
			replacement = "_upstream_url='" + upstreamURL + "'"
		}
		if replacement == "" {
			output.Write(line)
			continue
		}
		output.WriteString(replacement)
		if bytes.HasSuffix(line, []byte("\n")) {
			output.WriteByte('\n')
		}
	}
	return output.Bytes(), nil
}

func (s *Service) updatePackage(ctx context.Context, dir, version, upstreamURL string) error {
	path := filepath.Join(dir, "PKGBUILD")
	data, err := readRegularFile(path)
	if err != nil {
		return err
	}
	data, err = updatedPKGBUILD(data, version, upstreamURL)
	if err != nil {
		return err
	}
	if err := writeRegularFile(path, data); err != nil {
		return err
	}
	if err := s.prepareTool(ctx, dir, "updpkgsums", s.stderr); err != nil {
		return fmt.Errorf("Cannot update source checksums: %w", err)
	}
	return nil
}

func (s *Service) Prepare(ctx context.Context, name, dest string, opts PrepareOptions) (PrepareResult, error) {
	p, err := s.config.selectPackage(name)
	if err != nil {
		return PrepareResult{}, err
	}
	dest, err = outsideDirectory(s.root, dest, "")
	if err != nil {
		return PrepareResult{}, err
	}
	head, err := s.git(ctx, s.root, "rev-parse", "HEAD")
	if err != nil {
		return PrepareResult{}, fmt.Errorf("Cannot read checkout HEAD: %w", err)
	}
	source := strings.TrimRight(string(head), "\n")
	if !commitPattern.MatchString(source) {
		return PrepareResult{}, fmt.Errorf("Invalid checkout HEAD")
	}
	if opts.SourceCommit != "" && opts.SourceCommit != source {
		return PrepareResult{}, fmt.Errorf("SOURCE_COMMIT is not checkout HEAD")
	}
	temp, err := os.MkdirTemp("", "maintpkg-prepare-")
	if err != nil {
		return PrepareResult{}, err
	}
	defer os.RemoveAll(temp)
	trusted := filepath.Join(temp, "trusted")
	if err := os.MkdirAll(trusted, 0755); err != nil {
		return PrepareResult{}, err
	}
	if err := os.MkdirAll(filepath.Join(dest, "package"), 0755); err != nil {
		return PrepareResult{}, err
	}
	prefix := "packages/" + name + "/"
	var originalSRCINFO []byte
	for _, file := range []string{"PKGBUILD", ".SRCINFO"} {
		data, err := s.gitBlob(ctx, s.root, source, prefix+file)
		if err != nil {
			return PrepareResult{}, err
		}
		if data == nil {
			return PrepareResult{}, fmt.Errorf("Missing tracked source: %s", file)
		}
		if err := writeRegularFile(filepath.Join(trusted, file), data); err != nil {
			return PrepareResult{}, err
		}
		if file == ".SRCINFO" {
			originalSRCINFO = data
		}
	}
	// A local install hook must exist even for makepkg --printsrcinfo. A
	// downloaded alias instead has to pass makepkg's source verification first.
	for _, file := range p.AURExtraFiles {
		data, err := s.gitBlob(ctx, s.root, source, prefix+file)
		if err != nil {
			return PrepareResult{}, err
		}
		if data != nil && !bytes.Contains(originalSRCINFO, []byte("source = "+file+"::")) {
			if err := writeRegularFile(filepath.Join(trusted, file), data); err != nil {
				return PrepareResult{}, err
			}
		}
	}
	_, current, err := s.metadata(ctx, trusted, name)
	if err != nil {
		return PrepareResult{}, err
	}
	latest, needVerify, err := s.resolveUpdate(ctx, p, current.Pkgver)
	if err != nil {
		return PrepareResult{}, err
	}
	if needVerify {
		if err := s.updatePackage(ctx, trusted, latest.Version, latest.URL); err != nil {
			return PrepareResult{}, err
		}
	}
	data, metadata, err := s.metadata(ctx, trusted, name)
	if err != nil {
		return PrepareResult{}, err
	}
	if err := writeRegularFile(filepath.Join(dest, "package", ".SRCINFO"), data); err != nil {
		return PrepareResult{}, err
	}
	if err := copyFile(filepath.Join(trusted, "PKGBUILD"), filepath.Join(dest, "package", "PKGBUILD")); err != nil {
		return PrepareResult{}, err
	}
	aur, err := s.aurSnapshot(ctx, name, filepath.Join(temp, "aur"))
	if err != nil {
		return PrepareResult{}, err
	}
	managed := p.ManagedFiles()
	aurFiles, err := s.gitHashes(ctx, aur.Dir, aur.Commit, "", managed)
	if err != nil {
		return PrepareResult{}, err
	}
	if aur.Commit != nil {
		data, err := s.gitBlob(ctx, aur.Dir, *aur.Commit, ".SRCINFO")
		if err != nil {
			return PrepareResult{}, err
		}
		aurMetadata, err := parseMetadata(data, name)
		if err != nil {
			return PrepareResult{}, err
		}
		order, err := s.compareVersions(ctx, aurMetadata.Version, metadata.Version)
		if err != nil {
			return PrepareResult{}, err
		}
		if order > 0 {
			return PrepareResult{}, fmt.Errorf("AUR version is newer than candidate")
		}
		hash, err := fileHash(filepath.Join(dest, "package", "PKGBUILD"))
		if err != nil {
			return PrepareResult{}, err
		}
		if aurMetadata.Version == metadata.Version && !hashEqual(aurFiles["PKGBUILD"], hash) {
			return PrepareResult{}, fmt.Errorf("Same version has different PKGBUILD; increase pkgrel")
		}
	}
	for _, file := range p.AURExtraFiles {
		hash, err := fileHash(filepath.Join(trusted, file))
		if err != nil {
			return PrepareResult{}, err
		}
		if hash == nil {
			needVerify = true
			continue
		}
		if err := copyFile(filepath.Join(trusted, file), filepath.Join(dest, "package", file)); err != nil {
			return PrepareResult{}, err
		}
	}
	verified := needVerify || len(p.AURExtraFiles) > 0
	if verified {
		if err := s.prepareTool(ctx, trusted, "makepkg", s.stderr, "--verifysource", "--noconfirm"); err != nil {
			return PrepareResult{}, fmt.Errorf("Source verification failed: %w", err)
		}
	}
	for _, file := range p.AURExtraFiles {
		hash, err := fileHash(filepath.Join(dest, "package", file))
		if err != nil {
			return PrepareResult{}, err
		}
		if hash == nil {
			if err := copyFile(filepath.Join(trusted, file), filepath.Join(dest, "package", file)); err != nil {
				return PrepareResult{}, err
			}
		}
	}
	files := make(map[string]string, len(managed))
	repoDiff, aurDiff := false, false
	for _, file := range managed {
		hash, err := fileHash(filepath.Join(dest, "package", file))
		if err != nil {
			return PrepareResult{}, err
		}
		if hash == nil {
			return PrepareResult{}, fmt.Errorf("Missing candidate file: %s", file)
		}
		files[file] = *hash
		if !hashEqual(hash, aurFiles[file]) {
			aurDiff = true
		}
		if file == "PKGBUILD" || file == ".SRCINFO" {
			original, err := s.blobHash(ctx, s.root, source, prefix+file)
			if err != nil {
				return PrepareResult{}, err
			}
			if !hashEqual(original, hash) {
				repoDiff = true
			}
		}
	}
	manifest := Manifest{Package: name, SourceCommit: source, Version: metadata.Version, AURCommit: aur.Commit, Files: files, AURFiles: aurFiles}
	data, err = json.Marshal(manifest)
	if err != nil {
		return PrepareResult{}, err
	}
	if err := writeRegularFile(filepath.Join(dest, "manifest.json"), append(data, '\n')); err != nil {
		return PrepareResult{}, err
	}
	if _, err := s.validateCandidate(ctx, name, dest, opts.SourceCommit); err != nil {
		return PrepareResult{}, err
	}
	needsBuild := repoDiff || aurDiff || opts.ForceBuild
	if needsBuild && !verified {
		if err := s.prepareTool(ctx, trusted, "makepkg", s.stderr, "--verifysource", "--noconfirm"); err != nil {
			return PrepareResult{}, fmt.Errorf("Source verification failed: %w", err)
		}
	}
	return PrepareResult{NeedsBuild: needsBuild, NeedsPublish: repoDiff || aurDiff, CandidateVersion: metadata.Version}, nil
}
