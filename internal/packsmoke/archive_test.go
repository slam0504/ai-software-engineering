package packsmoke

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// @bdd-scenario: B3B-L1-01
func TestVerifyArtifactIdentityAndDigest(t *testing.T) {
	dir := canonicalTempDir(t)
	fix := createFakeArtifactFixture(t, dir, fakeFixtureOpts{DummyAppBinary: true})

	baseIn := ArtifactInput{
		Path:                 fix.ZipPath,
		RunID:                "12345",
		ExpectedRunID:        "12345",
		HeadSHA:              "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		ExpectedHeadSHA:      "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		ArtifactID:           "9988",
		ExpectedArtifactID:   "9988",
		ArtifactName:         "wails-app-tar",
		ExpectedArtifactName: "wails-app-tar",
		APIDigest:            fix.ZipDigest,
	}

	rep, err := VerifyArtifact(context.Background(), baseIn)
	if err != nil {
		t.Fatalf("expected valid artifact to pass, got: %v", err)
	}
	if rep.ZIPSHA256 != fix.ZipDigest || rep.APIDigest != fix.ZipDigest {
		t.Fatalf("unexpected digest report: %+v", rep)
	}

	// Direct .tgz mode checks file SHA-256 without requiring ZIP API fields.
	tgzRep, err := VerifyArtifact(context.Background(), ArtifactInput{
		Path:           fix.TGZPath,
		ExpectedSHA256: fix.TGZDigest,
	})
	if err != nil {
		t.Fatalf("expected direct tgz to pass, got: %v", err)
	}
	if tgzRep.InputKind != "tgz" || tgzRep.TGZSHA256 != fix.TGZDigest {
		t.Fatalf("unexpected tgz report: %+v", tgzRep)
	}

	cases := []struct {
		name   string
		mutate func(*ArtifactInput)
	}{
		{"missing_run_id", func(in *ArtifactInput) { in.RunID = "" }},
		{"missing_expected_run_id", func(in *ArtifactInput) { in.ExpectedRunID = "" }},
		{"mismatched_run_id", func(in *ArtifactInput) { in.RunID = "99999" }},
		{"missing_head_sha", func(in *ArtifactInput) { in.HeadSHA = "" }},
		{"whitespace_head_sha", func(in *ArtifactInput) { in.HeadSHA = "   " }},
		{"missing_expected_head_sha", func(in *ArtifactInput) { in.ExpectedHeadSHA = "" }},
		{"mismatched_head_sha", func(in *ArtifactInput) { in.HeadSHA = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb" }},
		{"missing_artifact_id", func(in *ArtifactInput) { in.ArtifactID = "" }},
		{"missing_expected_artifact_id", func(in *ArtifactInput) { in.ExpectedArtifactID = "" }},
		{"missing_artifact_name", func(in *ArtifactInput) { in.ArtifactName = "" }},
		{"missing_expected_artifact_name", func(in *ArtifactInput) { in.ExpectedArtifactName = "" }},
		{"mismatched_artifact_name", func(in *ArtifactInput) { in.ArtifactName = "other-artifact" }},
		{"missing_api_digest", func(in *ArtifactInput) { in.APIDigest = "" }},
		{"mismatched_api_digest", func(in *ArtifactInput) {
			in.APIDigest = "sha256:0000000000000000000000000000000000000000000000000000000000000000"
		}},
		{"mismatched_expected_tgz_sha", func(in *ArtifactInput) {
			in.Path = fix.TGZPath
			in.ExpectedSHA256 = "sha256:1111111111111111111111111111111111111111111111111111111111111111"
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			in := baseIn
			tc.mutate(&in)
			if _, err := VerifyArtifact(context.Background(), in); err == nil {
				t.Fatalf("expected error for %s, got nil", tc.name)
			}
		})
	}
}

// @bdd-scenario: B3B-L1-02
func TestSafeExtractValidZipAndTGZ(t *testing.T) {
	dir := canonicalTempDir(t)
	fix := createFakeArtifactFixture(t, dir, fakeFixtureOpts{DummyAppBinary: true})

	extractZip := filepath.Join(dir, "out-zip")
	repZip := &ArtifactReport{InputKind: "zip"}
	bZip, err := SafeExtract(context.Background(), fix.ZipPath, extractZip, ExtractLimits{}, repZip)
	if err != nil {
		t.Fatalf("SafeExtract zip failed: %v", err)
	}
	if repZip.TGZSHA256 != fix.TGZDigest || repZip.BinarySHA256 == "" {
		t.Fatalf("expected inner tgz & binary digests populated, got %+v", repZip)
	}
	if _, err := os.Stat(bZip.AppBinaryPath); err != nil {
		t.Fatalf("extracted binary missing: %v", err)
	}

	extractTGZ := filepath.Join(dir, "out-tgz")
	repTGZ := &ArtifactReport{InputKind: "tgz"}
	bTGZ, err := SafeExtract(context.Background(), fix.TGZPath, extractTGZ, ExtractLimits{}, repTGZ)
	if err != nil {
		t.Fatalf("SafeExtract tgz failed: %v", err)
	}
	if repTGZ.BinarySHA256 != repZip.BinarySHA256 {
		t.Fatalf("binary sha256 mismatch between zip and tgz: %s vs %s", repTGZ.BinarySHA256, repZip.BinarySHA256)
	}
	if !strings.HasSuffix(bTGZ.AppBundlePath, "sdlc-workbench.app") {
		t.Fatalf("unexpected bundle path: %s", bTGZ.AppBundlePath)
	}
}

// @bdd-scenario: B3B-L1-02
func TestSafeExtractRejectsUnsafeArchives(t *testing.T) {
	dir := canonicalTempDir(t)

	// Reject outer zip with unexpected extra entries or wrong entry name.
	badZipExtra := filepath.Join(dir, "extra.zip")
	wrapFileInZip(t, badZipExtra, map[string][]byte{
		"sdlc-workbench.app.tgz": []byte("not-used"),
		"README.txt":             []byte("extra"),
	})
	if _, err := SafeExtract(context.Background(), badZipExtra, filepath.Join(dir, "ex1"), ExtractLimits{}, nil); err == nil {
		t.Fatal("expected zip with extra entry to fail")
	}

	badZipTraversal := filepath.Join(dir, "trav.zip")
	wrapFileInZip(t, badZipTraversal, map[string][]byte{
		"../sdlc-workbench.app.tgz": []byte("not-used"),
	})
	if _, err := SafeExtract(context.Background(), badZipTraversal, filepath.Join(dir, "ex2"), ExtractLimits{}, nil); err == nil {
		t.Fatal("expected zip with traversal name to fail")
	}

	evilCases := []struct {
		name    string
		entries []tarEntrySpec
		limits  ExtractLimits
	}{
		{
			name: "dotdot_traversal",
			entries: []tarEntrySpec{
				{Name: "sdlc-workbench.app/../evil.txt", Typeflag: tar.TypeReg, Body: []byte("x")},
			},
		},
		{
			name: "absolute_path",
			entries: []tarEntrySpec{
				{Name: "/tmp/evil.txt", Typeflag: tar.TypeReg, Body: []byte("x")},
			},
		},
		{
			name: "disallowed_top_level",
			entries: []tarEntrySpec{
				{Name: "other-dir/file.txt", Typeflag: tar.TypeReg, Body: []byte("x")},
			},
		},
		{
			name: "escaping_relative_symlink",
			entries: []tarEntrySpec{
				{Name: "sdlc-workbench.app/", Typeflag: tar.TypeDir},
				{Name: "sdlc-workbench.app/escape", Typeflag: tar.TypeSymlink, Linkname: "../../etc/passwd"},
			},
		},
		{
			name: "absolute_symlink",
			entries: []tarEntrySpec{
				{Name: "sdlc-workbench.app/", Typeflag: tar.TypeDir},
				{Name: "sdlc-workbench.app/abs", Typeflag: tar.TypeSymlink, Linkname: "/etc/passwd"},
			},
		},
		{
			name: "escaping_hardlink",
			entries: []tarEntrySpec{
				{Name: "sdlc-workbench.app/", Typeflag: tar.TypeDir},
				{Name: "sdlc-workbench.app/hl", Typeflag: tar.TypeLink, Linkname: "../outside"},
			},
		},
		{
			name: "hardlink_to_symlink",
			entries: []tarEntrySpec{
				{Name: "sdlc-workbench.app/", Typeflag: tar.TypeDir},
				{Name: "sdlc-workbench.app/a", Typeflag: tar.TypeReg, Body: []byte("ok")},
				{Name: "sdlc-workbench.app/sym", Typeflag: tar.TypeSymlink, Linkname: "a"},
				{Name: "sdlc-workbench.app/hl", Typeflag: tar.TypeLink, Linkname: "sdlc-workbench.app/sym"},
			},
		},
		{
			name: "fifo_special_file",
			entries: []tarEntrySpec{
				{Name: "sdlc-workbench.app/", Typeflag: tar.TypeDir},
				{Name: "sdlc-workbench.app/pipe", Typeflag: tar.TypeFifo},
			},
		},
		{
			name: "char_device_special_file",
			entries: []tarEntrySpec{
				{Name: "sdlc-workbench.app/", Typeflag: tar.TypeDir},
				{Name: "sdlc-workbench.app/dev", Typeflag: tar.TypeChar},
			},
		},
		{
			name: "max_files_limit",
			entries: []tarEntrySpec{
				{Name: "sdlc-workbench.app/", Typeflag: tar.TypeDir},
				{Name: "sdlc-workbench.app/1", Typeflag: tar.TypeReg, Body: []byte("a")},
				{Name: "sdlc-workbench.app/2", Typeflag: tar.TypeReg, Body: []byte("b")},
			},
			limits: ExtractLimits{MaxFiles: 2},
		},
		{
			name: "max_total_bytes_limit",
			entries: []tarEntrySpec{
				{Name: "sdlc-workbench.app/", Typeflag: tar.TypeDir},
				{Name: "sdlc-workbench.app/big", Typeflag: tar.TypeReg, Body: []byte("0123456789")},
			},
			limits: ExtractLimits{MaxTotalBytes: 5},
		},
		{
			name: "dangling_multi_hop_symlink_escape",
			entries: []tarEntrySpec{
				{Name: "sdlc-workbench.app/", Typeflag: tar.TypeDir},
				{Name: "sdlc-workbench.app/a", Typeflag: tar.TypeSymlink, Linkname: "."},
				{Name: "sdlc-workbench.app/b", Typeflag: tar.TypeSymlink, Linkname: "a/a/../../outside"},
			},
		},
		{
			name: "symlink_cycle",
			entries: []tarEntrySpec{
				{Name: "sdlc-workbench.app/", Typeflag: tar.TypeDir},
				{Name: "sdlc-workbench.app/l1", Typeflag: tar.TypeSymlink, Linkname: "l2"},
				{Name: "sdlc-workbench.app/l2", Typeflag: tar.TypeSymlink, Linkname: "l1"},
			},
		},
	}

	for _, tc := range evilCases {
		t.Run(tc.name, func(t *testing.T) {
			tgzPath := filepath.Join(dir, tc.name+".tgz")
			buildTGZFromEntries(t, tgzPath, tc.entries)
			outDir := filepath.Join(dir, "out-"+tc.name)
			if _, err := SafeExtract(context.Background(), tgzPath, outDir, tc.limits, nil); err == nil {
				t.Fatalf("expected SafeExtract to reject %s", tc.name)
			}
		})
	}

	t.Run("stream_limit_not_masked_as_tar_eof_before_traversal", func(t *testing.T) {
		tgzPath := filepath.Join(dir, "limit-boundary-traversal.tgz")
		buildTGZFromEntries(t, tgzPath, []tarEntrySpec{
			{
				Name:     "sdlc-workbench.app/Contents/MacOS/sdlc-workbench",
				Typeflag: tar.TypeReg,
				Mode:     0o755,
				Body:     []byte("x"),
			},
			{
				Name:     "../escape",
				Typeflag: tar.TypeReg,
				Body:     []byte("evil"),
			},
		})
		outDir := filepath.Join(dir, "out-limit-boundary")
		_, err := SafeExtract(context.Background(), tgzPath, outDir, ExtractLimits{MaxTotalBytes: 1023}, nil)
		if !errors.Is(err, ErrArchiveLimitExceeded) {
			t.Fatalf("expected ErrArchiveLimitExceeded, got: %v", err)
		}
	})

	validEntries := []tarEntrySpec{
		{Name: "sdlc-workbench.app/", Typeflag: tar.TypeDir, Mode: 0o755},
		{Name: "sdlc-workbench.app/Contents/", Typeflag: tar.TypeDir, Mode: 0o755},
		{Name: "sdlc-workbench.app/Contents/MacOS/", Typeflag: tar.TypeDir, Mode: 0o755},
		{Name: "sdlc-workbench.app/Contents/MacOS/sdlc-workbench", Typeflag: tar.TypeReg, Mode: 0o755, Body: []byte("#!/bin/sh\nexit 0\n")},
	}

	t.Run("corrupted_gzip_trailer_crc32_and_isize", func(t *testing.T) {
		validTGZ := filepath.Join(dir, "valid-for-trailer.tgz")
		buildTGZFromEntries(t, validTGZ, validEntries)
		origBytes, err := os.ReadFile(validTGZ)
		if err != nil {
			t.Fatal(err)
		}
		if len(origBytes) < 16 {
			t.Fatalf("unexpected short tgz (%d bytes)", len(origBytes))
		}

		// Baseline valid archive must extract cleanly.
		if _, err := SafeExtract(context.Background(), validTGZ, filepath.Join(dir, "out-valid-trailer-base"), ExtractLimits{}, nil); err != nil {
			t.Fatalf("baseline valid tgz failed: %v", err)
		}

		for _, tc := range []struct {
			name   string
			offset int // offset from end of gzip trailer (8 bytes: 4-byte CRC32 + 4-byte ISIZE)
		}{
			{"corrupt_crc32", len(origBytes) - 6},
			{"corrupt_isize", len(origBytes) - 1},
		} {
			t.Run(tc.name, func(t *testing.T) {
				bad := append([]byte(nil), origBytes...)
				bad[tc.offset] ^= 0xff
				badPath := filepath.Join(dir, tc.name+".tgz")
				if err := os.WriteFile(badPath, bad, 0o644); err != nil {
					t.Fatal(err)
				}
				if _, err := SafeExtract(context.Background(), badPath, filepath.Join(dir, "out-"+tc.name), ExtractLimits{}, nil); err == nil {
					t.Fatalf("expected SafeExtract to reject %s", tc.name)
				}
			})
		}
	})

	t.Run("truncated_gzip_stream", func(t *testing.T) {
		validTGZ := filepath.Join(dir, "valid-for-truncate.tgz")
		buildTGZFromEntries(t, validTGZ, validEntries)
		origBytes, err := os.ReadFile(validTGZ)
		if err != nil {
			t.Fatal(err)
		}
		truncPath := filepath.Join(dir, "truncated.tgz")
		if err := os.WriteFile(truncPath, origBytes[:len(origBytes)-4], 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := SafeExtract(context.Background(), truncPath, filepath.Join(dir, "out-truncated"), ExtractLimits{}, nil); err == nil {
			t.Fatal("expected SafeExtract to reject truncated gzip stream")
		}
	})

	t.Run("appended_second_gzip_member", func(t *testing.T) {
		validTGZ := filepath.Join(dir, "valid-for-append.tgz")
		buildTGZFromEntries(t, validTGZ, validEntries)
		origBytes, err := os.ReadFile(validTGZ)
		if err != nil {
			t.Fatal(err)
		}

		var secondMember bytes.Buffer
		gz := gzip.NewWriter(&secondMember)
		if _, err := gz.Write([]byte("extra-member-payload")); err != nil {
			t.Fatal(err)
		}
		if err := gz.Close(); err != nil {
			t.Fatal(err)
		}

		combined := append(append([]byte(nil), origBytes...), secondMember.Bytes()...)
		appendedPath := filepath.Join(dir, "appended-member.tgz")
		if err := os.WriteFile(appendedPath, combined, 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := SafeExtract(context.Background(), appendedPath, filepath.Join(dir, "out-appended-member"), ExtractLimits{}, nil); err == nil {
			t.Fatal("expected SafeExtract to reject appended second gzip member")
		}
	})

	t.Run("trailing_uncompressed_padding_exceeds_limit", func(t *testing.T) {
		var tarBuf bytes.Buffer
		validTGZ := filepath.Join(dir, "valid-for-padding.tgz")
		buildTGZFromEntries(t, validTGZ, validEntries)
		f, err := os.Open(validTGZ)
		if err != nil {
			t.Fatal(err)
		}
		gzIn, err := gzip.NewReader(f)
		if err != nil {
			_ = f.Close()
			t.Fatal(err)
		}
		if _, err := tarBuf.ReadFrom(gzIn); err != nil {
			_ = gzIn.Close()
			_ = f.Close()
			t.Fatal(err)
		}
		_ = gzIn.Close()
		_ = f.Close()

		// Append 4096 zero bytes after the valid tar EOF inside the same gzip member.
		tarWithPadding := append(tarBuf.Bytes(), make([]byte, 4096)...)
		var paddedGZ bytes.Buffer
		gzOut := gzip.NewWriter(&paddedGZ)
		if _, err := gzOut.Write(tarWithPadding); err != nil {
			t.Fatal(err)
		}
		if err := gzOut.Close(); err != nil {
			t.Fatal(err)
		}
		paddedPath := filepath.Join(dir, "padded-over-limit.tgz")
		if err := os.WriteFile(paddedPath, paddedGZ.Bytes(), 0o644); err != nil {
			t.Fatal(err)
		}
		_, err = SafeExtract(context.Background(), paddedPath, filepath.Join(dir, "out-padded"), ExtractLimits{MaxTotalBytes: int64(tarBuf.Len() + 100)}, nil)
		if !errors.Is(err, ErrArchiveLimitExceeded) {
			t.Fatalf("expected ErrArchiveLimitExceeded for trailing uncompressed padding, got: %v", err)
		}
	})
}
