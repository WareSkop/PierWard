package updater

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"
)

var validGitHubSegmentRe = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)

// GitHubReleaseAsset describes a downloadable asset from a GitHub Release.
type GitHubReleaseAsset struct {
	Name               string `json:"name"`
	BrowserDownloadURL string `json:"browser_download_url"`
	Size               int64  `json:"size"`
	SHA256             string `json:"sha256,omitempty"`
}

// GitHubRelease describes the latest release metadata and derived GHCR images for a GitHub repository.
type GitHubRelease struct {
	RepoURL     string                        `json:"repo_url"`
	Owner       string                        `json:"owner"`
	Repo        string                        `json:"repo"`
	TagName     string                        `json:"tag_name"`
	Version     string                        `json:"version"`
	Name        string                        `json:"name"`
	Body        string                        `json:"body"`
	HTMLURL     string                        `json:"html_url"`
	PublishedAt string                        `json:"published_at"`
	Assets      map[string]GitHubReleaseAsset `json:"assets"`
	HubImage    string                        `json:"hub_image"`
	AgentImage  string                        `json:"agent_image"`
}

// GitHubReleaseClient fetches latest release metadata and checksums from GitHub.
type GitHubReleaseClient struct {
	HTTPClient *http.Client
	APIBaseURL string
}

// NewGitHubReleaseClient creates a GitHubReleaseClient with sensible defaults.
func NewGitHubReleaseClient() *GitHubReleaseClient {
	return &GitHubReleaseClient{
		HTTPClient: &http.Client{Timeout: 20 * time.Second},
		APIBaseURL: "https://api.github.com",
	}
}

// ParseGitHubRepo parses various GitHub repo URL/slug formats into owner, repo, and canonical https URL.
func ParseGitHubRepo(input string) (owner, repo, canonicalURL string, err error) {
	raw := strings.TrimSpace(input)
	if raw == "" {
		return "", "", "", errors.New("repository URL is required")
	}

	var pathPart string
	switch {
	case strings.HasPrefix(raw, "git@github.com:"):
		pathPart = strings.TrimPrefix(raw, "git@github.com:")
	case strings.HasPrefix(raw, "https://") || strings.HasPrefix(raw, "http://"):
		u, uErr := url.Parse(raw)
		if uErr != nil {
			return "", "", "", fmt.Errorf("invalid repository URL: %w", uErr)
		}
		if !strings.EqualFold(u.Host, "github.com") {
			return "", "", "", fmt.Errorf("only github.com repositories are supported (got %q)", u.Host)
		}
		pathPart = u.Path
	case strings.HasPrefix(strings.ToLower(raw), "github.com/"):
		pathPart = raw[len("github.com/"):]
	default:
		if strings.Contains(raw, "://") {
			return "", "", "", fmt.Errorf("unsupported repository URL scheme in %q", raw)
		}
		pathPart = raw
	}

	pathPart = strings.Trim(pathPart, "/")
	pathPart = strings.TrimSuffix(pathPart, ".git")
	parts := strings.Split(pathPart, "/")
	if len(parts) < 2 {
		return "", "", "", fmt.Errorf("invalid GitHub repository %q (expected owner/repo or https://github.com/owner/repo)", input)
	}
	owner = strings.TrimSpace(parts[0])
	repo = strings.TrimSpace(parts[1])
	if !isValidGitHubSegment(owner) || !isValidGitHubSegment(repo) {
		return "", "", "", fmt.Errorf("invalid GitHub owner or repository name in %q", input)
	}
	return owner, repo, fmt.Sprintf("https://github.com/%s/%s", owner, repo), nil
}

func isValidGitHubSegment(seg string) bool {
	if seg == "" || seg == "." || seg == ".." {
		return false
	}
	return validGitHubSegmentRe.MatchString(seg)
}

// ExpectedBinaryAssetName returns the canonical release asset filename for a component and target platform.
func ExpectedBinaryAssetName(component, goos, goarch string) string {
	component = strings.TrimSpace(strings.ToLower(component))
	goos = strings.TrimSpace(strings.ToLower(goos))
	goarch = strings.TrimSpace(strings.ToLower(goarch))
	name := fmt.Sprintf("pierward-%s-%s-%s", component, goos, goarch)
	if goos == "windows" {
		name += ".exe"
	}
	return name
}

// IsNewerVersion reports whether latest represents a newer version than current.
func IsNewerVersion(current, latest string) bool {
	curTrim := strings.TrimSpace(current)
	latTrim := strings.TrimSpace(latest)
	if latTrim == "" {
		return false
	}
	curVer, curOK := ParseSemVer(curTrim)
	latVer, latOK := ParseSemVer(latTrim)
	if curOK && latOK {
		return CompareSemVer(latVer, curVer) > 0
	}
	norm := func(s string) string {
		s = strings.TrimPrefix(s, "v")
		s = strings.TrimPrefix(s, "V")
		return strings.TrimSpace(s)
	}
	return norm(latTrim) != "" && norm(latTrim) != norm(curTrim)
}

// FetchLatestRelease queries GitHub Releases API for the latest release of the given repository.
func (c *GitHubReleaseClient) FetchLatestRelease(ctx context.Context, repoInput string) (GitHubRelease, error) {
	owner, repo, canonicalURL, err := ParseGitHubRepo(repoInput)
	if err != nil {
		return GitHubRelease{}, err
	}

	httpClient := c.HTTPClient
	if httpClient == nil {
		httpClient = &http.Client{Timeout: 20 * time.Second}
	}
	base := strings.TrimRight(strings.TrimSpace(c.APIBaseURL), "/")
	if base == "" {
		base = "https://api.github.com"
	}

	endpoint := fmt.Sprintf("%s/repos/%s/%s/releases/latest", base, url.PathEscape(owner), url.PathEscape(repo))
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return GitHubRelease{}, err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", "PierWard-Hub")

	resp, err := httpClient.Do(req)
	if err != nil {
		return GitHubRelease{}, fmt.Errorf("query GitHub release: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	bodyBytes, err := io.ReadAll(io.LimitReader(resp.Body, 4*1024*1024))
	if err != nil {
		return GitHubRelease{}, fmt.Errorf("read GitHub response: %w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		msg := strings.TrimSpace(string(bodyBytes))
		if len(msg) > 240 {
			msg = msg[:240]
		}
		return GitHubRelease{}, fmt.Errorf("GitHub API returned HTTP %d: %s", resp.StatusCode, msg)
	}

	var apiRel struct {
		TagName     string `json:"tag_name"`
		Name        string `json:"name"`
		Body        string `json:"body"`
		HTMLURL     string `json:"html_url"`
		PublishedAt string `json:"published_at"`
		Assets      []struct {
			Name               string `json:"name"`
			BrowserDownloadURL string `json:"browser_download_url"`
			Size               int64  `json:"size"`
		} `json:"assets"`
	}
	if err := json.Unmarshal(bodyBytes, &apiRel); err != nil {
		return GitHubRelease{}, fmt.Errorf("decode GitHub release JSON: %w", err)
	}

	ver := strings.TrimSpace(apiRel.TagName)
	ver = strings.TrimPrefix(ver, "v")
	ver = strings.TrimPrefix(ver, "V")
	if ver == "" {
		return GitHubRelease{}, errors.New("GitHub release tag_name is empty")
	}

	ownerLower := strings.ToLower(owner)
	rel := GitHubRelease{
		RepoURL:     canonicalURL,
		Owner:       owner,
		Repo:        repo,
		TagName:     apiRel.TagName,
		Version:     ver,
		Name:        apiRel.Name,
		Body:        apiRel.Body,
		HTMLURL:     apiRel.HTMLURL,
		PublishedAt: apiRel.PublishedAt,
		Assets:      make(map[string]GitHubReleaseAsset, len(apiRel.Assets)),
		HubImage:    fmt.Sprintf("ghcr.io/%s/pierward-hub:%s", ownerLower, ver),
		AgentImage:  fmt.Sprintf("ghcr.io/%s/pierward-agent:%s", ownerLower, ver),
	}
	for _, a := range apiRel.Assets {
		if a.Name == "" {
			continue
		}
		rel.Assets[a.Name] = GitHubReleaseAsset{
			Name:               a.Name,
			BrowserDownloadURL: a.BrowserDownloadURL,
			Size:               a.Size,
		}
	}

	if csAsset, ok := rel.Assets["checksums.txt"]; ok && csAsset.BrowserDownloadURL != "" {
		if sums, cErr := c.fetchChecksums(ctx, httpClient, csAsset.BrowserDownloadURL); cErr == nil {
			for name, asset := range rel.Assets {
				if sum, found := sums[name]; found {
					asset.SHA256 = sum
					rel.Assets[name] = asset
				}
			}
		}
	}

	return rel, nil
}

func (c *GitHubReleaseClient) fetchChecksums(ctx context.Context, httpClient *http.Client, rawURL string) (map[string]string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "PierWard-Hub")
	resp, err := httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("checksums download HTTP %d", resp.StatusCode)
	}

	sums := make(map[string]string)
	scanner := bufio.NewScanner(io.LimitReader(resp.Body, 1024*1024))
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		hash := strings.ToLower(strings.TrimSpace(fields[0]))
		name := strings.TrimSpace(fields[1])
		name = strings.TrimPrefix(name, "*")
		name = strings.TrimPrefix(name, "./")
		if len(hash) == 64 && name != "" {
			sums[name] = hash
		}
	}
	return sums, scanner.Err()
}
