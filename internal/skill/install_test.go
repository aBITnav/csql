package skill

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
)

func TestParseTarget(t *testing.T) {
	valid := map[string]Target{
		"antigravity": TargetAntigravity,
		"claude":      TargetClaude,
		"claude-code": TargetClaude,
		"cursor":      TargetCursor,
		"codex":       TargetCodex,
		"gemini-cli":  TargetCodex,
	}
	for in, want := range valid {
		got, err := ParseTarget(in)
		if err != nil || got != want {
			t.Fatalf("ParseTarget(%q) = (%q, %v), want %q", in, got, err, want)
		}
	}
	if _, err := ParseTarget("unknown-ide"); err == nil {
		t.Fatal("expected error for unknown target")
	}
}

func TestInstallAllTargets(t *testing.T) {
	for _, tgt := range []Target{TargetAntigravity, TargetClaude, TargetCursor, TargetCodex} {
		t.Run(string(tgt), func(t *testing.T) {
			dir := t.TempDir()
			files, err := Install(InstallOptions{
				Target:   tgt,
				BaseDir:  dir,
				Profile:  "prod",
				ReadOnly: true,
				MaskPII:  true,
				MaxCost:  25000,
			})
			if err != nil {
				t.Fatalf("Install(%s) failed: %v", tgt, err)
			}
			if len(files) != 2 {
				t.Fatalf("expected 2 generated files for %s, got %d", tgt, len(files))
			}

			for _, f := range files {
				raw, err := os.ReadFile(f.Path)
				if err != nil {
					t.Fatalf("missing generated file %s: %v", f.Path, err)
				}
				if strings.HasSuffix(f.Path, ".json") {
					var obj map[string]any
					if err := json.Unmarshal(raw, &obj); err != nil {
						t.Fatalf("invalid JSON in %s: %v", f.Path, err)
					}
					if !strings.Contains(string(raw), "--mask-pii") || !strings.Contains(string(raw), "25000") {
						t.Fatalf("expected MCP args in %s, got:\n%s", f.Path, string(raw))
					}
				} else {
					if !strings.Contains(string(raw), "csql lint-migration") || !strings.Contains(string(raw), "csql branch create") {
						t.Fatalf("expected csql workflow guidance in %s", f.Path)
					}
				}
			}
		})
	}
}
