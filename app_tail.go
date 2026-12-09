package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"time"
	"unicode/utf8"

	"tuu-sftp/internal/core/transfer"
)

const (
	defaultTailWindow int64 = 128 * 1024
	maxTailChunkBytes int64 = 512 * 1024
)

// FileTailChunk represents an incremental, read-only slice of a remote or local file
// used by the Live View log follower without downloading the entire file or hashing it.
type FileTailChunk struct {
	Content   string `json:"content"`
	Offset    int64  `json:"offset"`
	Size      int64  `json:"size"`
	Reset     bool   `json:"reset"`
	Truncated bool   `json:"truncated"`
	Binary    bool   `json:"binary"`
}

// ReadFileTail reads either the trailing window of a file (when fromOffset < 0 or
// when the file shrank/restarted) or only the newly appended bytes since fromOffset.
func (a *App) ReadFileTail(endpointID, filePath string, fromOffset int64, maxBytes int64) (FileTailChunk, error) {
	if a.ctx == nil {
		return FileTailChunk{}, errors.New("application not initialized")
	}
	if maxBytes <= 0 {
		maxBytes = defaultTailWindow
	}
	if maxBytes > maxTailChunkBytes {
		maxBytes = maxTailChunkBytes
	}

	return withReadReconnect(a, a.ctx, endpointID, func(ep transfer.EndpointInfo) (FileTailChunk, error) {
		ctx, cancel := context.WithTimeout(a.ctx, 15*time.Second)
		defer cancel()

		st, err := ep.FS.Stat(ctx, filePath)
		if err != nil {
			return FileTailChunk{}, err
		}
		if st.IsDir {
			return FileTailChunk{}, errors.New("cannot view directory as text")
		}

		reset := false
		truncated := false
		start := fromOffset
		if start < 0 || start > st.Size {
			reset = true
			if st.Size > maxBytes {
				start = st.Size - maxBytes
				truncated = true
			} else {
				start = 0
			}
		}

		if start == st.Size {
			return FileTailChunk{
				Offset: st.Size,
				Size:   st.Size,
				Reset:  reset,
			}, nil
		}

		rc, err := ep.FS.OpenRead(ctx, filePath, start)
		if err != nil {
			return FileTailChunk{}, err
		}
		defer rc.Close()

		data, err := io.ReadAll(io.LimitReader(rc, maxBytes))
		if err != nil {
			return FileTailChunk{}, err
		}
		nextOffset := start + int64(len(data))

		// When a capped incremental read ends mid-UTF-8 rune or on a bare '\r' that
		// may precede '\n', step back so the next poll resumes on a clean boundary.
		if int64(len(data)) == maxBytes && nextOffset < st.Size {
			trim := trailingIncompleteUTF8Bytes(data)
			if trim > 0 {
				data = data[:len(data)-trim]
				nextOffset -= int64(trim)
			} else if len(data) > 1 && data[len(data)-1] == '\r' {
				data = data[:len(data)-1]
				nextOffset--
			}
		}

		// If initial tail load landed mid-line/mid-rune, align to the next line break
		// (LF, CRLF, or standalone CR as emitted by tqdm progress logs) when nearby.
		if truncated && len(data) > 0 {
			if idx := bytes.IndexAny(data, "\r\n"); idx >= 0 && idx < 512 {
				skip := idx + 1
				if data[idx] == '\r' && skip < len(data) && data[skip] == '\n' {
					skip++
				}
				if skip < len(data) {
					data = data[skip:]
				}
			} else {
				for len(data) > 0 && (data[0]&0xC0) == 0x80 {
					data = data[1:]
				}
			}
		}

		if bytes.IndexByte(data, 0) >= 0 {
			return FileTailChunk{
				Offset:    nextOffset,
				Size:      st.Size,
				Reset:     reset,
				Truncated: truncated,
				Binary:    true,
			}, nil
		}

		return FileTailChunk{
			Content:   string(data),
			Offset:    nextOffset,
			Size:      st.Size,
			Reset:     reset,
			Truncated: truncated,
		}, nil
	})
}

func trailingIncompleteUTF8Bytes(data []byte) int {
	n := len(data)
	for back := 1; back <= 3 && back <= n; back++ {
		if utf8.RuneStart(data[n-back]) {
			if utf8.FullRune(data[n-back:]) {
				return 0
			}
			return back
		}
	}
	return 0
}
