package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/wailsapp/wails/v2/pkg/runtime"

	"suox/internal/core/transfer"
	"suox/internal/core/vfs"
)

const (
	defaultDocumentMaxBytes int64 = 4 * 1024 * 1024
	smallVerifyReadCap      int64 = 256 * 1024
	maxLiveViewAssetBytes   int64 = 2 * 1024 * 1024
)

// FileDocumentSnapshot represents a full-document snapshot (with revision metadata)
// for Markdown and text live viewing without tail truncation or mtime-only drift.
type FileDocumentSnapshot struct {
	Content     string `json:"content"`
	Revision    string `json:"revision"`
	Size        int64  `json:"size"`
	ModTimeUnix int64  `json:"modTimeUnix"`
	Binary      bool   `json:"binary"`
	Truncated   bool   `json:"truncated"`
	Unchanged   bool   `json:"unchanged"`
	VerifyMode  string `json:"verifyMode,omitempty"`
}

// FileAssetResult returns a bounded, MIME-verified relative image asset for LiveView Markdown.
type FileAssetResult struct {
	MimeType   string `json:"mimeType"`
	DataBase64 string `json:"dataBase64"`
	Size       int64  `json:"size"`
}

// CopyText writes plain text to the system clipboard via the native Wails runtime
// so copying works reliably under Linux WebKitGTK / Wayland.
func (a *App) CopyText(text string) error {
	if a.ctx == nil {
		return errors.New("application not initialized")
	}
	return runtime.ClipboardSetText(a.ctx, text)
}

// OpenExternalURL opens strictly validated http/https URLs in the OS default browser
// so clicking links inside Markdown LiveView never navigates the Wails WebView away.
func (a *App) OpenExternalURL(rawURL string) error {
	if a.ctx == nil {
		return errors.New("application not initialized")
	}
	trimmed := strings.TrimSpace(rawURL)
	if trimmed == "" || strings.ContainsAny(trimmed, "\r\n\x00") {
		return errors.New("invalid URL")
	}
	parsed, err := url.Parse(trimmed)
	if err != nil {
		return fmt.Errorf("invalid URL: %w", err)
	}
	scheme := strings.ToLower(parsed.Scheme)
	if (scheme != "http" && scheme != "https") || parsed.Host == "" {
		return fmt.Errorf("unsupported URL scheme %q", parsed.Scheme)
	}
	runtime.BrowserOpenURL(a.ctx, parsed.String())
	return nil
}

type parsedDocRevision struct {
	size       int64
	modTime    int64
	fullHash   string
	sampleHash string
	valid      bool
}

func parseDocumentRevision(rev string) parsedDocRevision {
	parts := strings.Split(rev, ":")
	if len(parts) != 4 {
		return parsedDocRevision{}
	}
	sz, err1 := strconv.ParseInt(parts[0], 10, 64)
	mt, err2 := strconv.ParseInt(parts[1], 10, 64)
	if err1 != nil || err2 != nil || parts[2] == "" {
		return parsedDocRevision{}
	}
	return parsedDocRevision{
		size:       sz,
		modTime:    mt,
		fullHash:   parts[2],
		sampleHash: parts[3],
		valid:      true,
	}
}

func formatDocumentRevision(size, modTime int64, fullHash, sampleHash string) string {
	return fmt.Sprintf("%d:%d:%s:%s", size, modTime, fullHash, sampleHash)
}

// ReadFileDocument loads a full text/Markdown document snapshot with revision-based
// change detection that works across remote clock skew and 1-second SFTP mtime granularity.
//
// When verifyMode is:
//   - "stat" (default): returns Unchanged=true without reading bytes if size+mtime match.
//   - "periodic": when size+mtime match, verifies via RemoteFullHash (zero bandwidth),
//     full read (<=256 KiB), or SampleHash (>256 KiB SFTP-only).
//   - "force": always performs full verification (RemoteFullHash or full read).
func (a *App) ReadFileDocument(
	endpointID, filePath, knownRevision string,
	maxBytes int64,
	verifyMode string,
) (FileDocumentSnapshot, error) {
	if a.ctx == nil {
		return FileDocumentSnapshot{}, errors.New("application not initialized")
	}
	if maxBytes <= 0 || maxBytes > defaultDocumentMaxBytes {
		maxBytes = defaultDocumentMaxBytes
	}
	mode := strings.ToLower(strings.TrimSpace(verifyMode))
	if mode == "" {
		mode = "stat"
	}

	known := parseDocumentRevision(knownRevision)

	return withReadReconnect(a, a.ctx, endpointID, func(ep transfer.EndpointInfo) (FileDocumentSnapshot, error) {
		ctx, cancel := context.WithTimeout(a.ctx, 20*time.Second)
		defer cancel()

		st, err := ep.FS.Stat(ctx, filePath)
		if err != nil {
			return FileDocumentSnapshot{}, err
		}
		if st.IsDir {
			return FileDocumentSnapshot{}, errors.New("cannot view directory as document")
		}

		// Fast path when metadata matches our last observed revision.
		if known.valid && st.Size == known.size && st.ModTimeUnix == known.modTime {
			switch mode {
			case "stat":
				return FileDocumentSnapshot{
					Revision:    knownRevision,
					Size:        st.Size,
					ModTimeUnix: st.ModTimeUnix,
					Unchanged:   true,
					VerifyMode:  "stat",
				}, nil
			case "periodic":
				if ep.FS.SupportsRemoteFullHash() {
					if rh, herr := ep.FS.RemoteFullHash(ctx, filePath); herr == nil && rh == known.fullHash {
						return FileDocumentSnapshot{
							Revision:    knownRevision,
							Size:        st.Size,
							ModTimeUnix: st.ModTimeUnix,
							Unchanged:   true,
							VerifyMode:  "remote_sha256",
						}, nil
					}
				} else if st.Size > smallVerifyReadCap && known.sampleHash != "" {
					if sh, serr := ep.FS.SampleHash(ctx, filePath, st.Size); serr == nil && sh == known.sampleHash {
						return FileDocumentSnapshot{
							Revision:    knownRevision,
							Size:        st.Size,
							ModTimeUnix: st.ModTimeUnix,
							Unchanged:   true,
							VerifyMode:  "sample_sha256",
						}, nil
					}
				}
			case "force":
				if ep.FS.SupportsRemoteFullHash() {
					if rh, herr := ep.FS.RemoteFullHash(ctx, filePath); herr == nil && rh == known.fullHash {
						return FileDocumentSnapshot{
							Revision:    knownRevision,
							Size:        st.Size,
							ModTimeUnix: st.ModTimeUnix,
							Unchanged:   true,
							VerifyMode:  "remote_sha256",
						}, nil
					}
				}
			}
		}

		// Snapshot read (retry once after brief debounce if file changed mid-read).
		var (
			data      []byte
			truncated bool
			snapStat  vfs.Entry = st
		)
		for attempt := 0; attempt < 2; attempt++ {
			rc, err := ep.FS.OpenRead(ctx, filePath, 0)
			if err != nil {
				return FileDocumentSnapshot{}, err
			}
			raw, readErr := io.ReadAll(io.LimitReader(rc, maxBytes+1))
			_ = rc.Close()
			if readErr != nil {
				return FileDocumentSnapshot{}, readErr
			}
			truncated = int64(len(raw)) > maxBytes
			if truncated {
				raw = raw[:maxBytes]
				if trim := trailingIncompleteUTF8Bytes(raw); trim > 0 {
					raw = raw[:len(raw)-trim]
				}
			}
			data = raw

			stAfter, statErr := ep.FS.Stat(ctx, filePath)
			if statErr == nil {
				if attempt == 0 && (stAfter.Size != snapStat.Size || stAfter.ModTimeUnix != snapStat.ModTimeUnix) {
					snapStat = stAfter
					select {
					case <-time.After(60 * time.Millisecond):
						continue
					case <-ctx.Done():
						return FileDocumentSnapshot{}, ctx.Err()
					}
				}
				snapStat = stAfter
			}
			break
		}

		if bytes.IndexByte(data, 0) >= 0 || !utf8.Valid(data) {
			return FileDocumentSnapshot{
				Size:        snapStat.Size,
				ModTimeUnix: snapStat.ModTimeUnix,
				Binary:      true,
				Truncated:   truncated,
				VerifyMode:  "full_read",
			}, nil
		}

		sum := sha256.Sum256(data)
		fullHash := hex.EncodeToString(sum[:])
		sampleHash, _ := vfs.ComputeSampleHashFromReaderAt(bytes.NewReader(data), int64(len(data)))
		rev := formatDocumentRevision(snapStat.Size, snapStat.ModTimeUnix, fullHash, sampleHash)

		if known.valid && !truncated && fullHash == known.fullHash {
			return FileDocumentSnapshot{
				Revision:    rev,
				Size:        snapStat.Size,
				ModTimeUnix: snapStat.ModTimeUnix,
				Unchanged:   true,
				VerifyMode:  "full_read",
			}, nil
		}

		return FileDocumentSnapshot{
			Content:     string(data),
			Revision:    rev,
			Size:        snapStat.Size,
			ModTimeUnix: snapStat.ModTimeUnix,
			Truncated:   truncated,
			VerifyMode:  "full_read",
		}, nil
	})
}

var allowedAssetExtensions = map[string]string{
	".png":  "image/png",
	".jpg":  "image/jpeg",
	".jpeg": "image/jpeg",
	".gif":  "image/gif",
	".webp": "image/webp",
	".bmp":  "image/bmp",
	".avif": "image/avif",
	".ico":  "image/x-icon",
}

func isAllowedImageMime(detected, extMime string) (string, bool) {
	d := strings.ToLower(strings.TrimSpace(strings.Split(detected, ";")[0]))
	switch d {
	case "image/png", "image/jpeg", "image/gif", "image/webp", "image/bmp", "image/x-icon", "image/vnd.microsoft.icon":
		return d, true
	case "application/octet-stream":
		// Go's DetectContentType does not recognize AVIF magic bytes yet.
		if extMime == "image/avif" {
			return "image/avif", true
		}
	}
	return "", false
}

// ReadFileAsset safely resolves and loads a relative raster image referenced by a Markdown document.
// It rejects non-relative paths, URLs, oversized files (>2 MiB), and non-image MIME types.
func (a *App) ReadFileAsset(endpointID, baseFilePath, relAssetPath string) (FileAssetResult, error) {
	if a.ctx == nil {
		return FileAssetResult{}, errors.New("application not initialized")
	}
	raw := strings.TrimSpace(relAssetPath)
	if raw == "" || strings.ContainsAny(raw, "\r\n\x00") {
		return FileAssetResult{}, errors.New("invalid asset path")
	}
	if decoded, err := url.PathUnescape(raw); err == nil {
		raw = decoded
	}
	// Strip query/fragment from markdown image links like ./fig.png?v=1#center.
	if idx := strings.IndexAny(raw, "?#"); idx >= 0 {
		raw = raw[:idx]
	}
	if strings.Contains(raw, "://") || strings.HasPrefix(raw, "/") || strings.HasPrefix(raw, "\\") || strings.HasPrefix(raw, "//") {
		return FileAssetResult{}, errors.New("only relative asset paths are permitted")
	}

	ext := strings.ToLower(path.Ext(raw))
	extMime, ok := allowedAssetExtensions[ext]
	if !ok {
		return FileAssetResult{}, fmt.Errorf("unsupported image asset type %q", ext)
	}

	return withReadReconnect(a, a.ctx, endpointID, func(ep transfer.EndpointInfo) (FileAssetResult, error) {
		ctx, cancel := context.WithTimeout(a.ctx, 15*time.Second)
		defer cancel()

		baseDir := ep.FS.Dir(baseFilePath)
		// Normalize POSIX-style relative asset paths cleanly for both local and SFTP.
		cleanRel := path.Clean(strings.ReplaceAll(raw, "\\", "/"))
		if cleanRel == "." || cleanRel == ".." || strings.HasPrefix(cleanRel, "../") || strings.HasPrefix(cleanRel, "/") {
			return FileAssetResult{}, errors.New("invalid relative asset path")
		}
		// Prevent traversing above the document's parent directory by more than 2 levels
		// and block access to .ssh credential directories.
		targetPath := ep.FS.CleanPath(ep.FS.Join(baseDir, cleanRel))
		if ep.FS.Kind() == vfs.EndpointLocal {
			targetPath = filepath.Clean(filepath.Join(baseDir, filepath.FromSlash(cleanRel)))
			baseEval, berr := filepath.EvalSymlinks(baseDir)
			if berr != nil {
				return FileAssetResult{}, berr
			}
			targetEval, terr := filepath.EvalSymlinks(targetPath)
			if terr != nil || (targetEval != baseEval && !strings.HasPrefix(targetEval, baseEval+string(filepath.Separator))) {
				return FileAssetResult{}, errors.New("asset path is outside document directory")
			}
		} else {
			baseReal, berr := ep.FS.RealPath(ctx, baseDir)
			if berr != nil {
				return FileAssetResult{}, errors.New("unable to resolve document directory")
			}
			targetReal, terr := ep.FS.RealPath(ctx, targetPath)
			if terr != nil {
				return FileAssetResult{}, errors.New("unable to resolve asset path")
			}
			baseReal, targetReal = path.Clean(baseReal), path.Clean(targetReal)
			if targetReal != baseReal && !strings.HasPrefix(targetReal, baseReal+"/") {
				return FileAssetResult{}, errors.New("asset path is outside document directory")
			}
		}
		lowerTarget := strings.ToLower(filepath.ToSlash(targetPath))
		if strings.Contains(lowerTarget, "/.ssh/") || strings.HasSuffix(lowerTarget, "/.ssh") || strings.Contains(lowerTarget, "/.gnupg/") || strings.Contains(lowerTarget, "vault.enc") || strings.HasSuffix(lowerTarget, "/etc/shadow") {
			return FileAssetResult{}, errors.New("access to sensitive path denied")
		}

		st, err := ep.FS.Stat(ctx, targetPath)
		if err != nil {
			return FileAssetResult{}, err
		}
		if st.IsDir {
			return FileAssetResult{}, errors.New("asset path is a directory")
		}
		if st.Size > maxLiveViewAssetBytes {
			return FileAssetResult{}, fmt.Errorf("image asset exceeds %d MiB limit", maxLiveViewAssetBytes/(1024*1024))
		}

		rc, err := ep.FS.OpenRead(ctx, targetPath, 0)
		if err != nil {
			return FileAssetResult{}, err
		}
		defer rc.Close()

		data, err := io.ReadAll(io.LimitReader(rc, maxLiveViewAssetBytes+1))
		if err != nil {
			return FileAssetResult{}, err
		}
		if int64(len(data)) > maxLiveViewAssetBytes {
			return FileAssetResult{}, fmt.Errorf("image asset exceeds %d MiB limit", maxLiveViewAssetBytes/(1024*1024))
		}

		detected := http.DetectContentType(data)
		mimeType, valid := isAllowedImageMime(detected, extMime)
		if !valid {
			return FileAssetResult{}, fmt.Errorf("asset content MIME %q does not match allowed raster image types", detected)
		}

		return FileAssetResult{
			MimeType:   mimeType,
			DataBase64: base64.StdEncoding.EncodeToString(data),
			Size:       int64(len(data)),
		}, nil
	})
}
