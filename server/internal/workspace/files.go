package workspace

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

var (
	ErrPathEscape      = errors.New("path escapes workspace boundary")
	ErrProtectedPath   = errors.New("writes to protected git metadata are forbidden")
	ErrConflict        = errors.New("optimistic lock etag mismatch")
	ErrChecksumInvalid = errors.New("uploaded file sha256 mismatch")
)

// FileEntry describes one file or directory in a workspace tree.
type FileEntry struct {
	Path    string `json:"path"`
	Name    string `json:"name"`
	IsDir   bool   `json:"is_dir"`
	Size    int64  `json:"size"`
	ModTime int64  `json:"mod_time"` // Unix milliseconds
}

// FileReadResult holds file bytes, metadata, and ETag for Range or full reads.
type FileReadResult struct {
	Path      string `json:"path"`
	Size      int64  `json:"size"`
	Start     int64  `json:"start"`
	End       int64  `json:"end"`
	ETag      string `json:"etag"`
	MimeType  string `json:"mime_type"`
	IsBinary  bool   `json:"is_binary"`
	Data      []byte `json:"-"`
	Truncated bool   `json:"truncated"`
}

// ChunkUploadResult reports status of a chunked upload call.
type ChunkUploadResult struct {
	UploadID string `json:"upload_id"`
	Path     string `json:"path"`
	Written  int64  `json:"written"`
	Complete bool   `json:"complete"`
	SHA256   string `json:"sha256,omitempty"`
	ETag     string `json:"etag,omitempty"`
}

// ResolveBeneath safely resolves relPath strictly beneath root using EvalSymlinks (RESOLVE_BENEATH semantics).
// It blocks directory traversal (".."), symlink escape, and NUL byte injection even for not-yet-existing targets.
func ResolveBeneath(root, relPath string) (string, error) {
	if strings.ContainsRune(relPath, '\x00') || strings.ContainsRune(root, '\x00') {
		return "", ErrPathEscape
	}
	absRoot, err := filepath.Abs(root)
	if err != nil {
		return "", fmt.Errorf("abs root: %w", err)
	}
	realRoot, err := filepath.EvalSymlinks(absRoot)
	if err != nil {
		return "", fmt.Errorf("eval root symlinks: %w", err)
	}

	cleanedRel := filepath.Clean(strings.TrimPrefix(strings.ReplaceAll(relPath, "\\", "/"), "/"))
	if cleanedRel == "." || cleanedRel == "" {
		return realRoot, nil
	}
	if cleanedRel == ".." || strings.HasPrefix(cleanedRel, ".."+string(os.PathSeparator)) {
		return "", ErrPathEscape
	}

	candidate := filepath.Join(realRoot, cleanedRel)

	// Walk up until we find an existing ancestor to resolve symlinks on.
	cur := candidate
	var missing []string
	for {
		realCur, err := filepath.EvalSymlinks(cur)
		if err == nil {
			if !isWithin(realRoot, realCur) {
				return "", ErrPathEscape
			}
			// Reattach missing path segments (checking none is "..").
			res := realCur
			for i := len(missing) - 1; i >= 0; i-- {
				seg := missing[i]
				if seg == ".." || seg == "." || strings.ContainsRune(seg, os.PathSeparator) {
					return "", ErrPathEscape
				}
				res = filepath.Join(res, seg)
			}
			if !isWithin(realRoot, res) {
				return "", ErrPathEscape
			}
			return res, nil
		}
		if !os.IsNotExist(err) {
			return "", err
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return "", ErrPathEscape
		}
		missing = append(missing, filepath.Base(cur))
		cur = parent
	}
}

func isWithin(realRoot, target string) bool {
	if target == realRoot {
		return true
	}
	prefix := realRoot
	if !strings.HasSuffix(prefix, string(os.PathSeparator)) {
		prefix += string(os.PathSeparator)
	}
	return strings.HasPrefix(target, prefix)
}

func isProtectedGitWrite(realRoot, target string) bool {
	rel, err := filepath.Rel(realRoot, target)
	if err != nil {
		return true
	}
	slashed := filepath.ToSlash(rel)
	return slashed == ".git" || strings.HasPrefix(slashed, ".git/")
}

// ListTree lists entries under relPath up to maxDepth (default 2, max 6) strictly within root.
func ListTree(root, relPath string, maxDepth int) ([]FileEntry, error) {
	if maxDepth <= 0 {
		maxDepth = 2
	}
	if maxDepth > 6 {
		maxDepth = 6
	}

	realRoot, err := ResolveBeneath(root, "")
	if err != nil {
		return nil, err
	}
	startDir, err := ResolveBeneath(root, relPath)
	if err != nil {
		return nil, err
	}

	info, err := os.Stat(startDir)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		rel, _ := filepath.Rel(realRoot, startDir)
		return []FileEntry{{
			Path:    filepath.ToSlash(rel),
			Name:    info.Name(),
			IsDir:   false,
			Size:    info.Size(),
			ModTime: info.ModTime().UnixMilli(),
		}}, nil
	}

	var entries []FileEntry
	var walk func(dir string, depth int) error
	walk = func(dir string, depth int) error {
		if depth > maxDepth {
			return nil
		}
		items, err := os.ReadDir(dir)
		if err != nil {
			return err
		}
		for _, item := range items {
			name := item.Name()
			if name == ".git" || name == ".mewhub-worktrees" {
				continue
			}
			full := filepath.Join(dir, name)
			// Skip symlinks pointing outside workspace.
			resolved, err := filepath.EvalSymlinks(full)
			if err != nil || !isWithin(realRoot, resolved) {
				continue
			}
			fi, err := os.Stat(resolved)
			if err != nil {
				continue
			}
			rel, _ := filepath.Rel(realRoot, full)
			entries = append(entries, FileEntry{
				Path:    filepath.ToSlash(rel),
				Name:    name,
				IsDir:   fi.IsDir(),
				Size:    fi.Size(),
				ModTime: fi.ModTime().UnixMilli(),
			})
			if fi.IsDir() && depth < maxDepth && name != "node_modules" && name != ".dart_tool" {
				if err := walk(full, depth+1); err != nil {
					return err
				}
			}
		}
		return nil
	}
	if err := walk(startDir, 1); err != nil {
		return nil, err
	}

	sort.Slice(entries, func(i, j int) bool {
		if entries[i].IsDir != entries[j].IsDir {
			return entries[i].IsDir
		}
		return entries[i].Path < entries[j].Path
	})
	return entries, nil
}

// ReadFileRange reads a file (or byte range [start, end] inclusive) with ETag and binary detection.
// Pass end < 0 to read up to maxReadBytes from start.
func ReadFileRange(root, relPath string, start, end int64) (*FileReadResult, error) {
	const defaultMaxRead = 2 * 1024 * 1024 // 2 MiB per chunk

	full, err := ResolveBeneath(root, relPath)
	if err != nil {
		return nil, err
	}
	f, err := os.Open(full)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	fi, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if fi.IsDir() {
		return nil, errors.New("path is a directory")
	}

	size := fi.Size()
	// Compute full SHA-256 ETag.
	hasher := sha256.New()
	if _, err := io.Copy(hasher, f); err != nil {
		return nil, err
	}
	etag := hex.EncodeToString(hasher.Sum(nil))

	if start < 0 {
		start = 0
	}
	if start > size {
		start = size
	}
	if end < 0 || end >= size {
		end = size - 1
	}
	if end-start+1 > defaultMaxRead {
		end = start + defaultMaxRead - 1
	}

	var data []byte
	truncated := false
	if size > 0 && start <= end {
		length := end - start + 1
		data = make([]byte, length)
		n, err := f.ReadAt(data, start)
		if err != nil && !errors.Is(err, io.EOF) {
			return nil, err
		}
		data = data[:n]
		truncated = (start + int64(n)) < size
	}

	mimeType := "application/octet-stream"
	isBin := false
	if len(data) > 0 {
		sample := data
		if len(sample) > 512 {
			sample = sample[:512]
		}
		mimeType = http.DetectContentType(sample)
		for _, b := range sample {
			if b == 0 {
				isBin = true
				break
			}
		}
	} else {
		mimeType = "text/plain; charset=utf-8"
	}

	return &FileReadResult{
		Path:      filepath.ToSlash(relPath),
		Size:      size,
		Start:     start,
		End:       start + int64(len(data)) - 1,
		ETag:      etag,
		MimeType:  mimeType,
		IsBinary:  isBin,
		Data:      data,
		Truncated: truncated,
	}, nil
}

// WriteFileOptimistic atomically writes a file inside root, enforcing RESOLVE_BENEATH, protected .git checks,
// and optional If-Match optimistic locking.
func WriteFileOptimistic(root, relPath string, data []byte, ifMatchETag string) (string, error) {
	realRoot, err := ResolveBeneath(root, "")
	if err != nil {
		return "", err
	}
	full, err := ResolveBeneath(root, relPath)
	if err != nil {
		return "", err
	}
	if isProtectedGitWrite(realRoot, full) {
		return "", ErrProtectedPath
	}

	if ifMatchETag != "" {
		cleanWant := strings.Trim(strings.TrimSpace(ifMatchETag), `"`)
		existing, err := os.ReadFile(full)
		if err != nil {
			if os.IsNotExist(err) && cleanWant == "*" {
				// ok
			} else {
				return "", ErrConflict
			}
		} else {
			cur := sha256.Sum256(existing)
			if hex.EncodeToString(cur[:]) != cleanWant && cleanWant != "*" {
				return "", ErrConflict
			}
		}
	}

	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		return "", err
	}
	tmp := full + ".mewhub.tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return "", err
	}
	if err := os.Rename(tmp, full); err != nil {
		_ = os.Remove(tmp)
		return "", err
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:]), nil
}

// UploadChunk writes a chunk at offset into a staging file and atomically commits to root/relPath when final=true.
func UploadChunk(root, stagingDir, relPath, uploadID string, offset int64, chunk []byte, final bool, expectedSHA256 string) (*ChunkUploadResult, error) {
	realRoot, err := ResolveBeneath(root, "")
	if err != nil {
		return nil, err
	}
	destPath, err := ResolveBeneath(root, relPath)
	if err != nil {
		return nil, err
	}
	if isProtectedGitWrite(realRoot, destPath) {
		return nil, ErrProtectedPath
	}
	if uploadID == "" || strings.ContainsAny(uploadID, `/\..`) {
		return nil, errors.New("invalid upload_id")
	}
	if offset < 0 {
		return nil, errors.New("negative offset")
	}

	if err := os.MkdirAll(stagingDir, 0o700); err != nil {
		return nil, err
	}
	partPath := filepath.Join(stagingDir, uploadID+".part")
	f, err := os.OpenFile(partPath, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	n, werr := f.WriteAt(chunk, offset)
	if werr != nil {
		_ = f.Close()
		return nil, werr
	}
	fi, serr := f.Stat()
	if serr != nil {
		_ = f.Close()
		return nil, serr
	}
	written := fi.Size()
	if err := f.Close(); err != nil {
		return nil, err
	}

	res := &ChunkUploadResult{
		UploadID: uploadID,
		Path:     filepath.ToSlash(relPath),
		Written:  written,
		Complete: false,
	}
	if !final {
		_ = n
		return res, nil
	}

	// Verify SHA-256 and move atomically into workspace.
	pf, err := os.Open(partPath)
	if err != nil {
		return nil, err
	}
	h := sha256.New()
	if _, err := io.Copy(h, pf); err != nil {
		_ = pf.Close()
		return nil, err
	}
	_ = pf.Close()
	actualSHA := hex.EncodeToString(h.Sum(nil))
	if expectedSHA256 != "" && !strings.EqualFold(strings.TrimSpace(expectedSHA256), actualSHA) {
		return nil, fmt.Errorf("%w: got %s want %s", ErrChecksumInvalid, actualSHA, expectedSHA256)
	}

	if err := os.MkdirAll(filepath.Dir(destPath), 0o755); err != nil {
		return nil, err
	}
	// Copy-and-rename handles cross-device stagingDir -> workspace moves safely.
	tmpDest := destPath + ".upload.tmp"
	src, err := os.Open(partPath)
	if err != nil {
		return nil, err
	}
	dst, err := os.OpenFile(tmpDest, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		_ = src.Close()
		return nil, err
	}
	if _, err := io.Copy(dst, src); err != nil {
		_ = src.Close()
		_ = dst.Close()
		_ = os.Remove(tmpDest)
		return nil, err
	}
	_ = src.Close()
	if err := dst.Close(); err != nil {
		_ = os.Remove(tmpDest)
		return nil, err
	}
	if err := os.Rename(tmpDest, destPath); err != nil {
		_ = os.Remove(tmpDest)
		return nil, err
	}
	_ = os.Remove(partPath)

	res.Complete = true
	res.SHA256 = actualSHA
	res.ETag = actualSHA
	return res, nil
}
