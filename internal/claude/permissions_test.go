package claude

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestParsePermissionConfigStrict(t *testing.T) {
	t.Run("valid_yaml", func(t *testing.T) {
		raw := []byte("permission_schema: 1\nallow:\n  - Read\n  - Bash(go test ./...)\nask:\n  - Bash(rm *)\ndeny:\n  - Bash(sudo *)\n")
		cfg, err := ParsePermissionConfig(raw)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if cfg.PermissionSchema != 1 || len(cfg.Allow) != 2 || len(cfg.Ask) != 1 || len(cfg.Deny) != 1 {
			t.Fatalf("unexpected decoded config: %+v", cfg)
		}
	})

	t.Run("valid_json", func(t *testing.T) {
		raw := []byte(`{"permission_schema":1,"allow":["Read"],"ask":[],"deny":["Write(.env)"]}`)
		cfg, err := ParsePermissionConfig(raw)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if cfg.PermissionSchema != 1 || len(cfg.Allow) != 1 || len(cfg.Deny) != 1 {
			t.Fatalf("unexpected decoded config: %+v", cfg)
		}
	})

	rejectCases := []struct {
		name string
		raw  string
	}{
		{name: "empty", raw: ""},
		{name: "comment_only", raw: "# legacy opaque permissions file\n# no schema\n"},
		{name: "missing_schema", raw: "allow:\n  - Read\n"},
		{name: "wrong_schema_v2", raw: "permission_schema: 2\nallow: []\n"},
		{name: "wrong_schema_v0", raw: "permission_schema: 0\nallow: []\n"},
		{name: "unknown_field", raw: "permission_schema: 1\nallow: []\ndefaultMode: bypassPermissions\n"},
		{name: "multi_doc", raw: "permission_schema: 1\nallow: []\n---\npermission_schema: 1\n"},
		{name: "empty_rule", raw: "permission_schema: 1\nallow:\n  - \"\"\n"},
		{name: "whitespace_rule", raw: "permission_schema: 1\nask:\n  - \"   \"\n"},
		{name: "wrong_type", raw: "permission_schema: 1\nallow: Read\n"},
	}
	for _, tc := range rejectCases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := ParsePermissionConfig([]byte(tc.raw)); err == nil {
				t.Fatalf("expected error for %s, got nil", tc.name)
			}
		})
	}
}

func TestPermissionConfigDeterministicSettingsJSONAndDigest(t *testing.T) {
	cfg1, err := ParsePermissionConfig([]byte(`
permission_schema: 1
allow:
  - "Write(src/**)"
  - "Bash(go test ./...)"
  - "Bash(go test ./...)"
ask:
  - "Bash(touch *)"
  - "Bash(git push *)"
  - "Bash(touch *)"
deny:
  - "Read(.env)"
`))
	if err != nil {
		t.Fatal(err)
	}

	cfg2, err := ParsePermissionConfig([]byte(`
permission_schema: 1
allow:
  - "Bash(go test ./...)"
  - "Write(src/**)"
ask:
  - "Bash(git push *)"
  - "Bash(touch *)"
deny:
  - "Read(.env)"
`))
	if err != nil {
		t.Fatal(err)
	}

	j1, err := cfg1.SettingsJSON()
	if err != nil {
		t.Fatal(err)
	}
	j2, err := cfg2.SettingsJSON()
	if err != nil {
		t.Fatal(err)
	}
	if j1 != j2 {
		t.Fatalf("SettingsJSON not byte-identical:\n%s\nvs\n%s", j1, j2)
	}
	want := `{"permissions":{"defaultMode":"default","allow":["Bash(go test ./...)","Write(src/**)"],"ask":["Bash(git push *)","Bash(touch *)"],"deny":["Read(.env)"]}}`
	if j1 != want {
		t.Fatalf("SettingsJSON mismatch:\ngot:  %s\nwant: %s", j1, want)
	}

	d1, err := cfg1.CanonicalDigest()
	if err != nil {
		t.Fatal(err)
	}
	d2, err := cfg2.CanonicalDigest()
	if err != nil {
		t.Fatal(err)
	}
	if d1 != d2 || !strings.HasPrefix(d1, "sha256:") {
		t.Fatalf("CanonicalDigest mismatch: %q vs %q", d1, d2)
	}

	emptyCfg := PermissionConfig{PermissionSchema: 1}
	emptyJSON, err := emptyCfg.SettingsJSON()
	if err != nil {
		t.Fatal(err)
	}
	wantEmpty := `{"permissions":{"defaultMode":"default","allow":[],"ask":[],"deny":[]}}`
	if emptyJSON != wantEmpty {
		t.Fatalf("empty SettingsJSON mismatch: got %s, want %s", emptyJSON, wantEmpty)
	}
}

func TestMigrateLegacyPermissionYAML(t *testing.T) {
	t.Run("comment_only_file", func(t *testing.T) {
		raw := []byte("# Task T1 permissions\n# legacy comment-only\n")
		out, changed, err := MigrateLegacyPermissionYAML(raw)
		if err != nil {
			t.Fatal(err)
		}
		if !changed {
			t.Fatal("expected changed=true for comment-only file")
		}
		cfg, err := ParsePermissionConfig(out)
		if err != nil {
			t.Fatalf("migrated YAML must parse cleanly: %v\n%s", err, out)
		}
		if cfg.PermissionSchema != 1 {
			t.Fatalf("expected schema 1, got %d", cfg.PermissionSchema)
		}
		// Idempotent on second run.
		out2, changed2, err := MigrateLegacyPermissionYAML(out)
		if err != nil {
			t.Fatal(err)
		}
		if changed2 || string(out2) != string(out) {
			t.Fatalf("expected idempotent second migration, changed=%v", changed2)
		}
	})

	t.Run("schemaless_mapping", func(t *testing.T) {
		raw := []byte("allow:\n  - Write\n  - Read\n  - Read\nask:\n  - Bash(ls)\n")
		out, changed, err := MigrateLegacyPermissionYAML(raw)
		if err != nil {
			t.Fatal(err)
		}
		if !changed {
			t.Fatal("expected changed=true")
		}
		cfg, err := ParsePermissionConfig(out)
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(cfg.Allow, []string{"Read", "Write"}) || !reflect.DeepEqual(cfg.Ask, []string{"Bash(ls)"}) {
			t.Fatalf("unexpected migrated config: %+v", cfg)
		}
	})

	t.Run("already_v1_unchanged", func(t *testing.T) {
		raw := []byte("permission_schema: 1\nallow: []\nask: []\ndeny: []\n")
		out, changed, err := MigrateLegacyPermissionYAML(raw)
		if err != nil {
			t.Fatal(err)
		}
		if changed || string(out) != string(raw) {
			t.Fatalf("expected unchanged v1 file")
		}
	})

	t.Run("unknown_field_fails", func(t *testing.T) {
		if _, _, err := MigrateLegacyPermissionYAML([]byte("bogus: 1\n")); err == nil {
			t.Fatal("expected error for unknown field")
		}
	})

	t.Run("v2_fails", func(t *testing.T) {
		if _, _, err := MigrateLegacyPermissionYAML([]byte("permission_schema: 2\nallow: []\n")); err == nil {
			t.Fatal("expected error for unsupported schema 2")
		}
	})
}

func TestMigratePermissionsDir(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "T1.yaml"), []byte("# comment-only\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "T2.yml"), []byte("permission_schema: 1\nallow: []\nask: []\ndeny: []\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	sub := filepath.Join(dir, "nested")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sub, "T3.yaml"), []byte("allow:\n  - Read\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	changed, err := MigratePermissionsDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"T1.yaml", "nested/T3.yaml"}
	if !reflect.DeepEqual(changed, want) {
		t.Fatalf("changed=%v, want %v", changed, want)
	}

	// Second run should be a no-op.
	changed2, err := MigratePermissionsDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(changed2) != 0 {
		t.Fatalf("expected no changes on second pass, got %v", changed2)
	}

	// Verify missing dir returns nil, nil.
	missing, err := MigratePermissionsDir(filepath.Join(dir, "does-not-exist"))
	if err != nil || len(missing) != 0 {
		t.Fatalf("missing dir: got (%v, %v)", missing, err)
	}
}
