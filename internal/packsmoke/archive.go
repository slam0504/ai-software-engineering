package packsmoke

import (
	"archive/tar"
	"archive/zip"
	"bufio"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"
)

const (
	expectedInnerTGZ = "sdlc-workbench.app.tgz"
	expectedAppDir   = "sdlc-workbench.app"
)

// ErrArchiveLimitExceeded is returned when an archive's uncompressed stream
// exceeds ExtractLimits.MaxTotalBytes.
var ErrArchiveLimitExceeded = errors.New("archive uncompressed stream exceeds max total bytes limit")

// ExtractedBundle describes the verified canonical paths of an extracted .app bundle.
type ExtractedBundle struct {
	RootDir       string
	AppBundlePath string
	AppBinaryPath string
	ToolsDir      string
}

// VerifyArtifact validates archive path, input format, provenance metadata,
// and cryptographic SHA-256 digests before any extraction happens.
func VerifyArtifact(ctx context.Context, in ArtifactInput) (*ArtifactReport, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if strings.TrimSpace(in.Path) == "" {
		return nil, errors.New("artifact path is required")
	}
	info, err := os.Stat(in.Path)
	if err != nil {
		return nil, fmt.Errorf("stat artifact %q: %w", in.Path, err)
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("artifact %q is not a regular file", in.Path)
	}

	kind, err := detectArchiveKind(in.Path)
	if err != nil {
		return nil, err
	}

	actualDigest, err := hashFileSHA256(ctx, in.Path)
	if err != nil {
		return nil, err
	}

	if err := checkMetadataField("run_id", in.RunID, in.ExpectedRunID, kind == "zip", kind == "zip"); err != nil {
		return nil, err
	}
	if err := checkMetadataField("head_sha", in.HeadSHA, in.ExpectedHeadSHA, kind == "zip", kind == "zip"); err != nil {
		return nil, err
	}
	if err := checkMetadataField("artifact_id", in.ArtifactID, in.ExpectedArtifactID, kind == "zip", kind == "zip"); err != nil {
		return nil, err
	}
	if err := checkMetadataField("artifact_name", in.ArtifactName, in.ExpectedArtifactName, kind == "zip", kind == "zip"); err != nil {
		return nil, err
	}

	rep := &ArtifactReport{
		InputKind:    kind,
		RunID:        in.RunID,
		Attempt:      in.Attempt,
		HeadSHA:      in.HeadSHA,
		ArtifactID:   in.ArtifactID,
		ArtifactName: in.ArtifactName,
		APIDigest:    in.APIDigest,
	}

	if kind == "zip" {
		normAPI, err := normalizeSHA256Digest(in.APIDigest)
		if err != nil {
			return nil, fmt.Errorf("invalid api_digest: %w", err)
		}
		if normAPI != actualDigest {
			return nil, fmt.Errorf("zip sha256 mismatch: api_digest=%s actual=%s", normAPI, actualDigest)
		}
		rep.APIDigest = normAPI
		rep.ZIPSHA256 = actualDigest
	} else {
		rep.TGZSHA256 = actualDigest
		if strings.TrimSpace(in.APIDigest) != "" {
			normAPI, err := normalizeSHA256Digest(in.APIDigest)
			if err != nil {
				return nil, fmt.Errorf("invalid api_digest: %w", err)
			}
			if normAPI != actualDigest {
				return nil, fmt.Errorf("tgz sha256 mismatch: api_digest=%s actual=%s", normAPI, actualDigest)
			}
			rep.APIDigest = normAPI
		}
	}

	if strings.TrimSpace(in.ExpectedSHA256) != "" {
		normExp, err := normalizeSHA256Digest(in.ExpectedSHA256)
		if err != nil {
			return nil, fmt.Errorf("invalid expected_sha256: %w", err)
		}
		if normExp != actualDigest {
			return nil, fmt.Errorf("sha256 mismatch: expected=%s actual=%s", normExp, actualDigest)
		}
	}

	return rep, nil
}

// SafeExtract extracts either an outer GitHub artifact ZIP (containing strictly
// one sdlc-workbench.app.tgz) or a direct .tgz into extractDir while blocking
// path traversal, absolute paths, escaping symlinks/hardlinks, special files,
// unexpected top-level entries, and bomb limits.
func SafeExtract(ctx context.Context, archivePath, extractDir string, limits ExtractLimits, report *ArtifactReport) (*ExtractedBundle, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	limits = limits.withDefaults()
	kind, err := detectArchiveKind(archivePath)
	if err != nil {
		return nil, err
	}

	if strings.TrimSpace(extractDir) == "" {
		return nil, errors.New("extract directory is required")
	}
	if err := os.MkdirAll(extractDir, 0o755); err != nil {
		return nil, fmt.Errorf("create extract dir: %w", err)
	}
	absExtract, err := filepath.Abs(extractDir)
	if err != nil {
		return nil, fmt.Errorf("resolve extract dir: %w", err)
	}
	canonicalExtract, err := filepath.EvalSymlinks(absExtract)
	if err != nil {
		return nil, fmt.Errorf("canonicalize extract dir: %w", err)
	}
	entries, err := os.ReadDir(canonicalExtract)
	if err != nil {
		return nil, fmt.Errorf("read extract dir: %w", err)
	}
	if len(entries) != 0 {
		return nil, fmt.Errorf("extract dir %q must be empty", canonicalExtract)
	}

	tgzPath := archivePath
	if kind == "zip" {
		tmpDir, err := os.MkdirTemp("", "packsmoke-tgz-*")
		if err != nil {
			return nil, fmt.Errorf("create temp tgz dir: %w", err)
		}
		defer os.RemoveAll(tmpDir)

		innerTGZ := filepath.Join(tmpDir, expectedInnerTGZ)
		tgzDigest, err := extractInnerTGZFromZip(ctx, archivePath, innerTGZ, limits.MaxTGZBytes)
		if err != nil {
			return nil, err
		}
		if report != nil {
			report.TGZSHA256 = tgzDigest
		}
		tgzPath = innerTGZ
	} else if report != nil && report.TGZSHA256 == "" {
		tgzDigest, err := hashFileSHA256(ctx, tgzPath)
		if err != nil {
			return nil, err
		}
		report.TGZSHA256 = tgzDigest
	}

	if err := extractTGZ(ctx, tgzPath, canonicalExtract, limits); err != nil {
		return nil, err
	}

	appBundle := filepath.Join(canonicalExtract, expectedAppDir)
	if err := auditExtractedBundleSymlinks(appBundle); err != nil {
		return nil, err
	}

	appBinary := filepath.Join(appBundle, "Contents", "MacOS", "sdlc-workbench")
	if err := verifyExecutableInsideBundle(appBundle, appBinary); err != nil {
		return nil, err
	}
	binDigest, err := hashFileSHA256(ctx, appBinary)
	if err != nil {
		return nil, err
	}
	if report != nil {
		report.BinarySHA256 = binDigest
	}

	toolsDir := filepath.Join(appBundle, "Contents", "Resources", "tools")
	if canonicalTools, err := filepath.EvalSymlinks(toolsDir); err == nil {
		toolsDir = canonicalTools
	}

	bundle := &ExtractedBundle{
		RootDir:       canonicalExtract,
		AppBundlePath: appBundle,
		AppBinaryPath: appBinary,
		ToolsDir:      toolsDir,
	}
	return bundle, nil
}

func detectArchiveKind(p string) (string, error) {
	lower := strings.ToLower(strings.TrimSpace(p))
	switch {
	case strings.HasSuffix(lower, ".zip"):
		return "zip", nil
	case strings.HasSuffix(lower, ".tgz"), strings.HasSuffix(lower, ".tar.gz"):
		return "tgz", nil
	default:
		return "", fmt.Errorf("unsupported archive extension for %q (expected .zip or .tgz)", p)
	}
}

func checkMetadataField(field, actual, expected string, requireActual, requireExpected bool) error {
	if requireActual && strings.TrimSpace(actual) == "" {
		return fmt.Errorf("missing required artifact %s", field)
	}
	if requireExpected && strings.TrimSpace(expected) == "" {
		return fmt.Errorf("missing required expected_%s", field)
	}
	if strings.TrimSpace(expected) != "" {
		if strings.TrimSpace(actual) == "" {
			return fmt.Errorf("missing artifact %s (expected %q)", field, expected)
		}
		if actual != expected {
			return fmt.Errorf("artifact %s mismatch: got %q, expected %q", field, actual, expected)
		}
	}
	return nil
}

func normalizeSHA256Digest(raw string) (string, error) {
	s := strings.ToLower(strings.TrimSpace(raw))
	s = strings.TrimPrefix(s, "sha256:")
	if len(s) != 64 {
		return "", fmt.Errorf("expected 64 hex chars, got %d", len(s))
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return "", fmt.Errorf("invalid hex char %q in sha256 digest", c)
		}
	}
	return "sha256:" + s, nil
}

func hashFileSHA256(ctx context.Context, filePath string) (string, error) {
	f, err := os.Open(filePath)
	if err != nil {
		return "", fmt.Errorf("open %q for sha256: %w", filePath, err)
	}
	defer f.Close()

	h := sha256.New()
	buf := make([]byte, 64*1024)
	for {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		n, rerr := f.Read(buf)
		if n > 0 {
			if _, werr := h.Write(buf[:n]); werr != nil {
				return "", werr
			}
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			return "", fmt.Errorf("read %q for sha256: %w", filePath, rerr)
		}
	}
	return "sha256:" + hex.EncodeToString(h.Sum(nil)), nil
}

func extractInnerTGZFromZip(ctx context.Context, zipPath, dstTGZPath string, maxTGZBytes int64) (string, error) {
	zr, err := zip.OpenReader(zipPath)
	if err != nil {
		return "", fmt.Errorf("open zip %q: %w", zipPath, err)
	}
	defer zr.Close()

	if len(zr.File) != 1 {
		return "", fmt.Errorf("zip must contain exactly 1 entry (%s), got %d", expectedInnerTGZ, len(zr.File))
	}
	entry := zr.File[0]
	if entry.Name != expectedInnerTGZ {
		return "", fmt.Errorf("zip entry %q is not allowed (expected %q)", entry.Name, expectedInnerTGZ)
	}
	mode := entry.Mode()
	if entry.FileInfo().IsDir() || mode&os.ModeSymlink != 0 || mode&os.ModeType != 0 {
		return "", fmt.Errorf("zip entry %q must be a regular file", entry.Name)
	}
	if entry.UncompressedSize64 > uint64(maxTGZBytes) {
		return "", fmt.Errorf("zip entry %q exceeds max tgz limit (%d > %d)", entry.Name, entry.UncompressedSize64, maxTGZBytes)
	}

	rc, err := entry.Open()
	if err != nil {
		return "", fmt.Errorf("open zip entry %q: %w", entry.Name, err)
	}
	defer rc.Close()

	out, err := os.OpenFile(dstTGZPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return "", fmt.Errorf("create inner tgz: %w", err)
	}
	defer out.Close()

	h := sha256.New()
	limited := io.LimitReader(rc, maxTGZBytes+1)
	written, err := copyWithContext(ctx, io.MultiWriter(out, h), limited)
	if err != nil {
		return "", fmt.Errorf("extract zip entry %q: %w", entry.Name, err)
	}
	if written > maxTGZBytes {
		return "", fmt.Errorf("zip entry %q exceeded max tgz bytes (%d)", entry.Name, maxTGZBytes)
	}
	if err := out.Close(); err != nil {
		return "", err
	}
	return "sha256:" + hex.EncodeToString(h.Sum(nil)), nil
}

func extractTGZ(ctx context.Context, tgzPath, canonicalExtract string, limits ExtractLimits) error {
	st, err := os.Stat(tgzPath)
	if err != nil {
		return fmt.Errorf("stat tgz %q: %w", tgzPath, err)
	}
	if st.Size() > limits.MaxTGZBytes {
		return fmt.Errorf("tgz size %d exceeds limit %d", st.Size(), limits.MaxTGZBytes)
	}

	f, err := os.Open(tgzPath)
	if err != nil {
		return fmt.Errorf("open tgz %q: %w", tgzPath, err)
	}
	defer f.Close()

	br := bufio.NewReader(f)
	gz, err := gzip.NewReader(br)
	if err != nil {
		return fmt.Errorf("open gzip stream: %w", err)
	}
	defer gz.Close()
	gz.Multistream(false)

	limitedStream := &limitErrorReader{r: gz, remaining: limits.MaxTotalBytes}
	tr := tar.NewReader(limitedStream)

	var fileCount int
	var totalBytes int64
	appRoot := filepath.Join(canonicalExtract, expectedAppDir)

	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return fmt.Errorf("read tar entry: %w", err)
		}

		fileCount++
		if fileCount > limits.MaxFiles {
			return fmt.Errorf("archive entry count exceeds limit %d", limits.MaxFiles)
		}

		cleanRel, err := validateTarEntryPath(hdr.Name, hdr.Typeflag == tar.TypeDir)
		if err != nil {
			return err
		}

		targetAbs := filepath.Join(canonicalExtract, filepath.FromSlash(cleanRel))
		parentRel := path.Dir(cleanRel)
		if parentRel != "." {
			if err := ensureRealDir(canonicalExtract, parentRel); err != nil {
				return err
			}
		}

		switch hdr.Typeflag {
		case tar.TypeDir:
			if err := ensureRealDir(canonicalExtract, cleanRel); err != nil {
				return err
			}
		case tar.TypeReg, tar.TypeRegA:
			if hdr.Size < 0 || hdr.Size > limits.MaxSingleFileBytes {
				return fmt.Errorf("tar entry %q size %d exceeds single-file limit %d", cleanRel, hdr.Size, limits.MaxSingleFileBytes)
			}
			totalBytes += hdr.Size
			if totalBytes > limits.MaxTotalBytes {
				return fmt.Errorf("archive uncompressed size exceeds limit %d", limits.MaxTotalBytes)
			}
			if err := rejectExistingSymlink(targetAbs); err != nil {
				return err
			}
			mode := os.FileMode(hdr.Mode) & 0o777
			if mode&0o400 == 0 {
				mode |= 0o400
			}
			out, err := os.OpenFile(targetAbs, os.O_CREATE|os.O_WRONLY|os.O_EXCL, mode)
			if err != nil {
				return fmt.Errorf("create file %q: %w", cleanRel, err)
			}
			n, cerr := copyWithContext(ctx, out, io.LimitReader(tr, hdr.Size+1))
			closeErr := out.Close()
			if cerr != nil {
				return fmt.Errorf("write file %q: %w", cleanRel, cerr)
			}
			if closeErr != nil {
				return fmt.Errorf("close file %q: %w", cleanRel, closeErr)
			}
			if n != hdr.Size {
				return fmt.Errorf("file %q size mismatch: wrote %d, header %d", cleanRel, n, hdr.Size)
			}
		case tar.TypeSymlink:
			if err := validateTarSymlink(cleanRel, hdr.Linkname); err != nil {
				return err
			}
			if err := rejectExistingSymlink(targetAbs); err != nil {
				return err
			}
			if err := os.Symlink(hdr.Linkname, targetAbs); err != nil {
				return fmt.Errorf("create symlink %q -> %q: %w", cleanRel, hdr.Linkname, err)
			}
		case tar.TypeLink:
			linkRel, err := validateTarHardlink(cleanRel, hdr.Linkname)
			if err != nil {
				return err
			}
			linkTargetAbs := filepath.Join(canonicalExtract, filepath.FromSlash(linkRel))
			linfo, err := os.Lstat(linkTargetAbs)
			if err != nil {
				return fmt.Errorf("hardlink %q target %q missing: %w", cleanRel, linkRel, err)
			}
			if !linfo.Mode().IsRegular() {
				return fmt.Errorf("hardlink %q target %q must be a regular file", cleanRel, linkRel)
			}
			evalTarget, err := filepath.EvalSymlinks(linkTargetAbs)
			if err != nil || !isPathWithinOrEqual(appRoot, evalTarget) {
				return fmt.Errorf("hardlink %q target %q escapes bundle root", cleanRel, linkRel)
			}
			if err := rejectExistingSymlink(targetAbs); err != nil {
				return err
			}
			if err := os.Link(linkTargetAbs, targetAbs); err != nil {
				return fmt.Errorf("create hardlink %q -> %q: %w", cleanRel, linkRel, err)
			}
		default:
			return fmt.Errorf("disallowed tar entry type %q for %q", hdr.Typeflag, hdr.Name)
		}
	}

	var drainBuf [4096]byte
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		_, derr := limitedStream.Read(drainBuf[:])
		if errors.Is(derr, io.EOF) {
			break
		}
		if derr != nil {
			return fmt.Errorf("verify gzip stream trailer: %w", derr)
		}
	}
	if _, err := br.ReadByte(); !errors.Is(err, io.EOF) {
		if err != nil {
			return fmt.Errorf("check trailing archive bytes: %w", err)
		}
		return errors.New("unexpected trailing bytes or extra gzip member after tar.gz stream")
	}
	return nil
}

func validateTarEntryPath(raw string, isDir bool) (string, error) {
	if raw == "" || strings.ContainsRune(raw, '\x00') || strings.Contains(raw, "\\") {
		return "", fmt.Errorf("invalid archive entry path %q", raw)
	}
	if strings.HasPrefix(raw, "/") {
		return "", fmt.Errorf("absolute archive path %q is not allowed", raw)
	}
	trimmed := raw
	if isDir {
		trimmed = strings.TrimSuffix(trimmed, "/")
	}
	if trimmed == "" {
		return "", fmt.Errorf("empty archive entry path %q", raw)
	}
	segs := strings.Split(trimmed, "/")
	for _, seg := range segs {
		if seg == "" || seg == "." || seg == ".." {
			return "", fmt.Errorf("disallowed path segment %q in archive entry %q", seg, raw)
		}
	}
	if segs[0] != expectedAppDir {
		return "", fmt.Errorf("disallowed top-level archive entry %q (only %s/ is allowed)", raw, expectedAppDir)
	}
	return strings.Join(segs, "/"), nil
}

func validateTarSymlink(entryRel, linkname string) error {
	if linkname == "" || strings.ContainsRune(linkname, '\x00') || strings.Contains(linkname, "\\") {
		return fmt.Errorf("invalid symlink target %q for %q", linkname, entryRel)
	}
	if strings.HasPrefix(linkname, "/") {
		return fmt.Errorf("absolute symlink target %q for %q is not allowed", linkname, entryRel)
	}
	resolved := path.Clean(path.Join(path.Dir(entryRel), linkname))
	if resolved != expectedAppDir && !strings.HasPrefix(resolved, expectedAppDir+"/") {
		return fmt.Errorf("symlink %q -> %q escapes %s/", entryRel, linkname, expectedAppDir)
	}
	return nil
}

func validateTarHardlink(entryRel, linkname string) (string, error) {
	if linkname == "" || strings.ContainsRune(linkname, '\x00') || strings.Contains(linkname, "\\") {
		return "", fmt.Errorf("invalid hardlink target %q for %q", linkname, entryRel)
	}
	if strings.HasPrefix(linkname, "/") {
		return "", fmt.Errorf("absolute hardlink target %q for %q is not allowed", linkname, entryRel)
	}
	segs := strings.Split(linkname, "/")
	for _, seg := range segs {
		if seg == "" || seg == "." || seg == ".." {
			return "", fmt.Errorf("disallowed hardlink target %q for %q", linkname, entryRel)
		}
	}
	if segs[0] != expectedAppDir || len(segs) < 2 {
		return "", fmt.Errorf("hardlink %q -> %q escapes %s/", entryRel, linkname, expectedAppDir)
	}
	return strings.Join(segs, "/"), nil
}

func ensureRealDir(canonicalRoot, relDir string) error {
	cur := canonicalRoot
	for _, seg := range strings.Split(relDir, "/") {
		cur = filepath.Join(cur, seg)
		info, err := os.Lstat(cur)
		if err != nil {
			if !errors.Is(err, os.ErrNotExist) {
				return fmt.Errorf("lstat %q: %w", cur, err)
			}
			if merr := os.Mkdir(cur, 0o755); merr != nil {
				return fmt.Errorf("mkdir %q: %w", cur, merr)
			}
			continue
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("path component %q is a symlink, refusing traversal", cur)
		}
		if !info.IsDir() {
			return fmt.Errorf("path component %q is not a directory", cur)
		}
	}
	return nil
}

func rejectExistingSymlink(targetAbs string) error {
	info, err := os.Lstat(targetAbs)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("lstat %q: %w", targetAbs, err)
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("target %q already exists as a symlink", targetAbs)
	}
	return fmt.Errorf("duplicate archive entry %q", targetAbs)
}

func auditExtractedBundleSymlinks(appBundle string) error {
	info, err := os.Lstat(appBundle)
	if err != nil {
		return fmt.Errorf("extracted bundle %q missing: %w", appBundle, err)
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("extracted bundle %q must be a real directory", appBundle)
	}
	return filepath.WalkDir(appBundle, func(p string, d os.DirEntry, werr error) error {
		if werr != nil {
			return werr
		}
		if d.Type()&os.ModeSymlink == 0 {
			return nil
		}
		linkTarget, err := os.Readlink(p)
		if err != nil {
			return fmt.Errorf("readlink %q: %w", p, err)
		}
		relEntry, err := filepath.Rel(appBundle, p)
		if err != nil {
			return err
		}
		posixEntry := expectedAppDir + "/" + filepath.ToSlash(relEntry)
		if err := validateTarSymlink(posixEntry, linkTarget); err != nil {
			return err
		}
		if err := resolveSymlinkWithinRoot(appBundle, filepath.ToSlash(relEntry)); err != nil {
			return err
		}
		return nil
	})
}

const maxSymlinkDepth = 40

type limitErrorReader struct {
	r         io.Reader
	remaining int64
}

func (l *limitErrorReader) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	if l.remaining <= 0 {
		var probe [1]byte
		n, err := l.r.Read(probe[:])
		if n > 0 {
			return 0, ErrArchiveLimitExceeded
		}
		if errors.Is(err, io.EOF) {
			return 0, io.EOF
		}
		if err != nil {
			return 0, err
		}
		return 0, ErrArchiveLimitExceeded
	}
	if int64(len(p)) > l.remaining {
		p = p[:l.remaining]
	}
	n, err := l.r.Read(p)
	l.remaining -= int64(n)
	return n, err
}

func resolveSymlinkWithinRoot(rootAbs, relFromRoot string) error {
	if relFromRoot == "" || relFromRoot == "." {
		return nil
	}
	var cur []string
	queue := strings.Split(filepath.ToSlash(relFromRoot), "/")
	hops := 0

	for len(queue) > 0 {
		seg := queue[0]
		queue = queue[1:]

		switch seg {
		case "", ".":
			continue
		case "..":
			if len(cur) == 0 {
				return fmt.Errorf("symlink path %q escapes root %q", relFromRoot, rootAbs)
			}
			cur = cur[:len(cur)-1]
			continue
		}

		cur = append(cur, seg)
		candidate := filepath.Join(append([]string{rootAbs}, cur...)...)
		info, err := os.Lstat(candidate)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				// Dangling path component: keep tracking cur so subsequent ".."
				// segments cannot silently escape rootAbs.
				continue
			}
			return fmt.Errorf("lstat %q while resolving %q: %w", candidate, relFromRoot, err)
		}

		if info.Mode()&os.ModeSymlink != 0 {
			hops++
			if hops > maxSymlinkDepth {
				return fmt.Errorf("symlink %q exceeds max depth %d", relFromRoot, maxSymlinkDepth)
			}
			linkTarget, rerr := os.Readlink(candidate)
			if rerr != nil {
				return fmt.Errorf("readlink %q: %w", candidate, rerr)
			}
			if linkTarget == "" || strings.ContainsRune(linkTarget, '\x00') || strings.Contains(linkTarget, "\\") || strings.HasPrefix(linkTarget, "/") {
				return fmt.Errorf("invalid symlink target %q at %q", linkTarget, candidate)
			}
			cur = cur[:len(cur)-1]
			targetSegs := strings.Split(linkTarget, "/")
			nextQueue := make([]string, 0, len(targetSegs)+len(queue))
			nextQueue = append(nextQueue, targetSegs...)
			nextQueue = append(nextQueue, queue...)
			queue = nextQueue
		}
	}
	return nil
}

func verifyExecutableInsideBundle(appBundle, appBinary string) error {
	if _, err := os.Lstat(appBinary); err != nil {
		return fmt.Errorf("app binary %q missing: %w", appBinary, err)
	}
	resolved, err := filepath.EvalSymlinks(appBinary)
	if err != nil {
		return fmt.Errorf("resolve app binary %q: %w", appBinary, err)
	}
	if !isPathWithinOrEqual(appBundle, resolved) {
		return fmt.Errorf("app binary %q resolves outside bundle root %q", resolved, appBundle)
	}
	info, err := os.Stat(resolved)
	if err != nil {
		return fmt.Errorf("stat app binary %q: %w", resolved, err)
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("app binary %q is not a regular file", resolved)
	}
	if info.Mode().Perm()&0o111 == 0 {
		return fmt.Errorf("app binary %q is not executable", resolved)
	}
	return nil
}

func isPathWithinOrEqual(root, target string) bool {
	rel, err := filepath.Rel(root, target)
	if err != nil {
		return false
	}
	if rel == "." {
		return true
	}
	if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return false
	}
	return true
}

func copyWithContext(ctx context.Context, dst io.Writer, src io.Reader) (int64, error) {
	buf := make([]byte, 64*1024)
	var total int64
	for {
		if err := ctx.Err(); err != nil {
			return total, err
		}
		n, rerr := src.Read(buf)
		if n > 0 {
			nw, werr := dst.Write(buf[:n])
			total += int64(nw)
			if werr != nil {
				return total, werr
			}
			if nw != n {
				return total, io.ErrShortWrite
			}
		}
		if rerr == io.EOF {
			return total, nil
		}
		if rerr != nil {
			return total, rerr
		}
	}
}
