package claude

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"
)

// PermissionSchemaVersion is the frozen permission file schema version (B5 §3.3(2)).
const PermissionSchemaVersion = 1

// PermissionConfig represents a versioned permission file (plan/permissions/**).
// Strict decoding rejects unknown fields and any schema version != 1.
type PermissionConfig struct {
	PermissionSchema int      `yaml:"permission_schema" json:"permission_schema"`
	Allow            []string `yaml:"allow" json:"allow"`
	Ask              []string `yaml:"ask" json:"ask"`
	Deny             []string `yaml:"deny" json:"deny"`
}

type claudeSettingsPayload struct {
	Permissions claudeSettingsPermissions `json:"permissions"`
}

type claudeSettingsPermissions struct {
	DefaultMode string   `json:"defaultMode"`
	Allow       []string `json:"allow"`
	Ask         []string `json:"ask"`
	Deny        []string `json:"deny"`
}

// ParsePermissionConfig strictly decodes a YAML or JSON permission manifest
// according to B5 §3.3(2): unknown fields, missing permission_schema,
// permission_schema != 1, multi-document streams, and empty rules are rejected.
func ParsePermissionConfig(raw []byte) (PermissionConfig, error) {
	dec := yaml.NewDecoder(bytes.NewReader(raw))
	dec.KnownFields(true)

	var cfg PermissionConfig
	if err := dec.Decode(&cfg); err != nil {
		if errors.Is(err, io.EOF) {
			return PermissionConfig{}, errors.New("claude: permissions: empty document (missing permission_schema: 1)")
		}
		return PermissionConfig{}, fmt.Errorf("claude: permissions: strict decode: %w", err)
	}
	var extra any
	if err := dec.Decode(&extra); !errors.Is(err, io.EOF) {
		return PermissionConfig{}, errors.New("claude: permissions: multiple YAML documents are not allowed")
	}
	if err := validatePermissionConfig(cfg); err != nil {
		return PermissionConfig{}, err
	}
	return cfg, nil
}

func validatePermissionConfig(cfg PermissionConfig) error {
	if cfg.PermissionSchema != PermissionSchemaVersion {
		return fmt.Errorf("claude: permissions: permission_schema must be %d, got %d", PermissionSchemaVersion, cfg.PermissionSchema)
	}
	for _, entry := range []struct {
		name  string
		rules []string
	}{
		{name: "allow", rules: cfg.Allow},
		{name: "ask", rules: cfg.Ask},
		{name: "deny", rules: cfg.Deny},
	} {
		for i, r := range entry.rules {
			if strings.TrimSpace(r) == "" {
				return fmt.Errorf("claude: permissions: %s[%d] must not be empty", entry.name, i)
			}
		}
	}
	return nil
}

// Normalize returns a copy of cfg with non-nil allow/ask/deny slices that are
// sorted lexicographically and deduplicated without wildcard expansion or merging.
func (c PermissionConfig) Normalize() PermissionConfig {
	return PermissionConfig{
		PermissionSchema: c.PermissionSchema,
		Allow:            sortDedupeStrings(c.Allow),
		Ask:              sortDedupeStrings(c.Ask),
		Deny:             sortDedupeStrings(c.Deny),
	}
}

// SettingsJSON maps cfg deterministically to Claude CLI's --settings JSON
// (`defaultMode: "default"` plus lexicographically sorted, deduplicated
// allow/ask/deny lists). Identical manifest semantics always yield byte-identical JSON.
func (c PermissionConfig) SettingsJSON() (string, error) {
	if err := validatePermissionConfig(c); err != nil {
		return "", err
	}
	norm := c.Normalize()
	payload := claudeSettingsPayload{
		Permissions: claudeSettingsPermissions{
			DefaultMode: "default",
			Allow:       norm.Allow,
			Ask:         norm.Ask,
			Deny:        norm.Deny,
		},
	}
	b, err := json.Marshal(payload)
	if err != nil {
		return "", fmt.Errorf("claude: permissions: marshal settings json: %w", err)
	}
	return string(b), nil
}

// CanonicalDigest returns "sha256:" + hex(sha256(canonical_json(c.Normalize()))).
func (c PermissionConfig) CanonicalDigest() (string, error) {
	if err := validatePermissionConfig(c); err != nil {
		return "", err
	}
	norm := c.Normalize()
	b, err := json.Marshal(norm)
	if err != nil {
		return "", fmt.Errorf("claude: permissions: marshal canonical json: %w", err)
	}
	sum := sha256.Sum256(b)
	return "sha256:" + hex.EncodeToString(sum[:]), nil
}

func sortDedupeStrings(in []string) []string {
	if len(in) == 0 {
		return []string{}
	}
	out := make([]string, len(in))
	copy(out, in)
	sort.Strings(out)
	return slices.Compact(out)
}

// MigrateLegacyPermissionYAML performs a deterministic one-time migration of a
// legacy permission file (comment-only opaque YAML or schemaless allow/ask/deny
// mapping) to permission_schema: 1. Already-valid v1 files are returned unchanged
// with changed=false. Unknown fields or unsupported schema versions fail loud.
func MigrateLegacyPermissionYAML(raw []byte) ([]byte, bool, error) {
	if _, err := ParsePermissionConfig(raw); err == nil {
		cp := make([]byte, len(raw))
		copy(cp, raw)
		return cp, false, nil
	}

	// Check empty / comment-only legacy artifact first.
	dec := yaml.NewDecoder(bytes.NewReader(raw))
	var probe any
	if err := dec.Decode(&probe); errors.Is(err, io.EOF) {
		var comments []string
		for _, line := range strings.Split(strings.ReplaceAll(string(raw), "\r\n", "\n"), "\n") {
			trimmed := strings.TrimSpace(line)
			if trimmed == "" || strings.HasPrefix(trimmed, "#") {
				if trimmed != "" {
					comments = append(comments, line)
				}
				continue
			}
		}
		var buf bytes.Buffer
		for _, c := range comments {
			buf.WriteString(c)
			buf.WriteByte('\n')
		}
		body, merr := marshalPermissionV1YAML(PermissionConfig{
			PermissionSchema: PermissionSchemaVersion,
			Allow:            []string{},
			Ask:              []string{},
			Deny:             []string{},
		})
		if merr != nil {
			return nil, false, merr
		}
		buf.Write(body)
		return buf.Bytes(), true, nil
	}

	type legacyPermissionDoc struct {
		PermissionSchema *int     `yaml:"permission_schema"`
		Allow            []string `yaml:"allow"`
		Ask              []string `yaml:"ask"`
		Deny             []string `yaml:"deny"`
	}
	strictDec := yaml.NewDecoder(bytes.NewReader(raw))
	strictDec.KnownFields(true)
	var legacy legacyPermissionDoc
	if err := strictDec.Decode(&legacy); err != nil {
		return nil, false, fmt.Errorf("claude: permissions: cannot migrate legacy YAML: %w", err)
	}
	var extra any
	if err := strictDec.Decode(&extra); !errors.Is(err, io.EOF) {
		return nil, false, errors.New("claude: permissions: cannot migrate multi-document YAML")
	}
	if legacy.PermissionSchema != nil && *legacy.PermissionSchema != PermissionSchemaVersion {
		return nil, false, fmt.Errorf("claude: permissions: unsupported permission_schema %d", *legacy.PermissionSchema)
	}
	cfg := PermissionConfig{
		PermissionSchema: PermissionSchemaVersion,
		Allow:            legacy.Allow,
		Ask:              legacy.Ask,
		Deny:             legacy.Deny,
	}
	if err := validatePermissionConfig(cfg); err != nil {
		return nil, false, err
	}
	norm := cfg.Normalize()
	out, err := marshalPermissionV1YAML(norm)
	if err != nil {
		return nil, false, err
	}
	return out, true, nil
}

func marshalPermissionV1YAML(cfg PermissionConfig) ([]byte, error) {
	b, err := yaml.Marshal(cfg)
	if err != nil {
		return nil, fmt.Errorf("claude: permissions: marshal yaml: %w", err)
	}
	return b, nil
}

// MigratePermissionsDir migrates all .yaml/.yml files under dir to
// permission_schema: 1 atomically, returning the sorted relative paths of files
// that were modified. If dir does not exist, it returns nil, nil.
func MigratePermissionsDir(dir string) ([]string, error) {
	info, err := os.Stat(dir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("claude: permissions: %q is not a directory", dir)
	}
	var changedFiles []string
	err = filepath.WalkDir(dir, func(path string, d os.DirEntry, werr error) error {
		if werr != nil {
			return werr
		}
		if d.IsDir() {
			return nil
		}
		if d.Type()&os.ModeSymlink != 0 {
			return fmt.Errorf("claude: permissions: symlink not allowed: %s", path)
		}
		ext := strings.ToLower(filepath.Ext(d.Name()))
		if ext != ".yaml" && ext != ".yml" {
			return nil
		}
		raw, rerr := os.ReadFile(path)
		if rerr != nil {
			return rerr
		}
		migrated, changed, merr := MigrateLegacyPermissionYAML(raw)
		if merr != nil {
			return fmt.Errorf("%s: %w", path, merr)
		}
		if !changed {
			return nil
		}
		tmp, cerr := os.CreateTemp(filepath.Dir(path), ".perm-migrate-*")
		if cerr != nil {
			return cerr
		}
		tmpPath := tmp.Name()
		cleanup := true
		defer func() {
			if cleanup {
				_ = os.Remove(tmpPath)
			}
		}()
		if _, werr := tmp.Write(migrated); werr != nil {
			_ = tmp.Close()
			return werr
		}
		if serr := tmp.Sync(); serr != nil {
			_ = tmp.Close()
			return serr
		}
		if cerr := tmp.Close(); cerr != nil {
			return cerr
		}
		if rerr := os.Rename(tmpPath, path); rerr != nil {
			return rerr
		}
		cleanup = false
		rel, rerr := filepath.Rel(dir, path)
		if rerr != nil {
			return rerr
		}
		changedFiles = append(changedFiles, filepath.ToSlash(rel))
		return nil
	})
	if err != nil {
		return nil, err
	}
	sort.Strings(changedFiles)
	return changedFiles, nil
}
