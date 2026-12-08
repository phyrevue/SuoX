package update

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	releaseAPI       = "https://api.github.com/repos/phyrevue/SuoX/releases/latest"
	releaseDownload  = "https://github.com/phyrevue/SuoX/releases/download/"
	LatestReleaseURL = "https://github.com/phyrevue/SuoX/releases/latest"
	checksumName     = "SHA256SUMS"
	maxChecksumSize  = 64 << 10
	maxArchiveSize   = 256 << 20
)

var versionPattern = regexp.MustCompile(`^v(0|[1-9][0-9]{0,8})\.(0|[1-9][0-9]{0,8})\.(0|[1-9][0-9]{0,8})$`)

type Info struct {
	LatestVersion string `json:"latestVersion"`
	Available     bool   `json:"available"`
	InstallPath   string `json:"installPath,omitempty"`
}

type asset struct {
	Name   string `json:"name"`
	URL    string `json:"browser_download_url"`
	Size   int64  `json:"size"`
	Digest string `json:"digest"`
	State  string `json:"state"`
}

type release struct {
	Tag        string  `json:"tag_name"`
	Draft      bool    `json:"draft"`
	Prerelease bool    `json:"prerelease"`
	Assets     []asset `json:"assets"`
}

type installTarget struct {
	path string
	file os.FileInfo
}

type Service struct {
	version string
	client  *http.Client
	target  func() (installTarget, error)
	install sync.Mutex
}

func New(version string) *Service {
	return &Service{
		version: version,
		target:  currentExecutable,
		client: &http.Client{
			Timeout: 2 * time.Minute,
			CheckRedirect: func(req *http.Request, via []*http.Request) error {
				if len(via) >= 5 || req.URL.Scheme != "https" || req.URL.User != nil || req.URL.Port() != "" {
					return errors.New("unexpected GitHub redirect")
				}
				switch req.URL.Hostname() {
				case "github.com", "release-assets.githubusercontent.com", "objects.githubusercontent.com":
					return nil
				default:
					return errors.New("unexpected GitHub download host")
				}
			},
		},
	}
}

func (s *Service) Check(ctx context.Context) (Info, error) {
	latest, available, err := s.latest(ctx)
	if err != nil {
		return Info{}, err
	}
	info := Info{LatestVersion: latest.Tag, Available: available}
	if available && latest.findAsset(archiveName(latest.Tag), maxArchiveSize) != nil && latest.findAsset(checksumName, maxChecksumSize) != nil {
		if target, err := s.target(); err == nil {
			info.InstallPath = target.path
		}
	}
	return info, nil
}

func (s *Service) Install(ctx context.Context, tag string) error {
	if !s.install.TryLock() {
		return errors.New("an update is already being installed")
	}
	defer s.install.Unlock()

	target, err := s.target()
	if err != nil {
		return err
	}
	latest, available, err := s.latest(ctx)
	if err != nil {
		return err
	}
	if !available || latest.Tag != tag {
		return errors.New("the available release has changed, check for updates again")
	}
	name := archiveName(tag)
	packageAsset := latest.findAsset(name, maxArchiveSize)
	checksums := latest.findAsset(checksumName, maxChecksumSize)
	if packageAsset == nil || checksums == nil {
		return errors.New("the release has no compatible, verifiable package")
	}

	var body strings.Builder
	if err := s.download(ctx, *checksums, &body, checksums.Digest); err != nil {
		return err
	}
	checksum, err := packageChecksum(body.String(), name)
	if err != nil {
		return err
	}
	if packageAsset.Digest != "" && packageAsset.Digest != checksum {
		return errors.New("the release package checksum differs from the GitHub asset digest")
	}
	archive, err := os.CreateTemp("", "suox-update-*.tar.gz")
	if err != nil {
		return err
	}
	defer os.Remove(archive.Name())
	defer archive.Close()
	if err := s.download(ctx, *packageAsset, archive, checksum); err != nil {
		return err
	}
	if _, err := archive.Seek(0, io.SeekStart); err != nil {
		return err
	}
	return replaceExecutable(ctx, target, archive, strings.TrimSuffix(name, ".tar.gz")+"/suox")
}

func (s *Service) latest(ctx context.Context) (release, bool, error) {
	current := versionParts("v" + s.version)
	if current == nil {
		return release{}, false, errors.New("the running SuoX version is invalid")
	}
	ctx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	resp, err := s.get(ctx, releaseAPI, "application/vnd.github+json")
	if err != nil {
		return release{}, false, fmt.Errorf("check GitHub releases: %w", err)
	}
	defer resp.Body.Close()
	var latest release
	if err := json.NewDecoder(io.LimitReader(resp.Body, 2<<20)).Decode(&latest); err != nil {
		return release{}, false, fmt.Errorf("read GitHub release: %w", err)
	}
	parts := versionParts(latest.Tag)
	if latest.Draft || latest.Prerelease || parts == nil {
		return release{}, false, errors.New("GitHub did not return a stable SuoX release tag")
	}
	return latest, slices.Compare(parts, current) > 0, nil
}

func versionParts(tag string) []int {
	match := versionPattern.FindStringSubmatch(tag)
	if match == nil {
		return nil
	}
	parts := make([]int, 3)
	for i := range parts {
		parts[i], _ = strconv.Atoi(match[i+1])
	}
	return parts
}

func archiveName(tag string) string {
	return fmt.Sprintf("SuoX-%s-%s-%s.tar.gz", strings.TrimPrefix(tag, "v"), runtime.GOOS, runtime.GOARCH)
}

func (r release) findAsset(name string, maxSize int64) *asset {
	for _, a := range r.Assets {
		if a.Name == name && a.State == "uploaded" && a.Size > 0 && a.Size <= maxSize && a.URL == releaseDownload+r.Tag+"/"+name {
			return &a
		}
	}
	return nil
}

func packageChecksum(contents, name string) (string, error) {
	var checksum string
	scanner := bufio.NewScanner(strings.NewReader(contents))
	for scanner.Scan() {
		fields := strings.Fields(scanner.Text())
		if len(fields) != 2 || strings.TrimPrefix(fields[1], "*") != name {
			continue
		}
		digest, err := hex.DecodeString(fields[0])
		if err != nil || len(digest) != sha256.Size || checksum != "" {
			return "", errors.New("invalid or duplicate package checksum in SHA256SUMS")
		}
		checksum = "sha256:" + hex.EncodeToString(digest)
	}
	if err := scanner.Err(); err != nil {
		return "", err
	}
	if checksum == "" {
		return "", errors.New("the package is missing from SHA256SUMS")
	}
	return checksum, nil
}

func (s *Service) download(ctx context.Context, a asset, dest io.Writer, digest string) error {
	resp, err := s.get(ctx, a.URL, "application/octet-stream")
	if err != nil {
		return fmt.Errorf("download %s: %w", a.Name, err)
	}
	defer resp.Body.Close()
	hash := sha256.New()
	n, err := io.Copy(io.MultiWriter(dest, hash), io.LimitReader(resp.Body, a.Size+1))
	if err != nil {
		return fmt.Errorf("read %s: %w", a.Name, err)
	}
	if n != a.Size {
		return fmt.Errorf("incorrect download size for %s", a.Name)
	}
	if digest != "" && "sha256:"+hex.EncodeToString(hash.Sum(nil)) != digest {
		return fmt.Errorf("SHA-256 verification failed for %s", a.Name)
	}
	return nil
}

func (s *Service) get(ctx context.Context, address, accept string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", accept)
	req.Header.Set("User-Agent", "SuoX/"+s.version)
	resp, err := s.client.Do(req)
	if err != nil {
		var urlErr *url.Error
		if errors.As(err, &urlErr) {
			return nil, urlErr.Err
		}
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		_ = resp.Body.Close()
		if resp.StatusCode == http.StatusTooManyRequests || (resp.StatusCode == http.StatusForbidden && resp.Header.Get("X-RateLimit-Remaining") == "0") {
			return nil, errors.New("GitHub rate limit reached, try again later")
		}
		return nil, fmt.Errorf("GitHub returned HTTP %d", resp.StatusCode)
	}
	return resp, nil
}
