package setting

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/genai-io/san/internal/tool/perm"
)

func TestGenerateImagePermissionsAndPathSafety(t *testing.T) {
	cwd := t.TempDir()
	outside := filepath.Join(filepath.Dir(cwd), "outside.png")

	t.Run("BuildRule and ExactAllowRules", func(t *testing.T) {
		if got := BuildRule("GenerateImage", map[string]any{"output_path": "assets/fox.png"}); got != "GenerateImage(assets/fox.png)" {
			t.Fatalf("BuildRule = %q, want GenerateImage(assets/fox.png)", got)
		}
		if got := ExactAllowRules("GenerateImage", map[string]any{"prompt": "fox"}); got != nil {
			t.Fatalf("empty output_path offered ExactAllowRules = %v, want nil", got)
		}
		if got := ExactAllowRules("GenerateImage", map[string]any{
			"output_path":      "assets/fox.png",
			"reference_images": []any{"ref.png"},
		}); got != nil {
			t.Fatalf("reference_images call offered ExactAllowRules = %v, want nil", got)
		}
		want := []string{"GenerateImage(assets/fox.png)"}
		if got := ExactAllowRules("GenerateImage", map[string]any{"output_path": "assets/fox.png"}); !slices.Equal(got, want) {
			t.Fatalf("ExactAllowRules = %v, want %v", got, want)
		}
	})

	t.Run("sensitive paths are unrecoverable for output_path and reference_images", func(t *testing.T) {
		d := NewData()
		d.Permissions.Allow = []string{"GenerateImage(**)"}
		session := NewSessionPermissions()
		session.Mode = ModeAutoPilot
		session.AddWorkingDirectory(cwd)
		scoped := ScopedPermissions{Data: d, CWD: cwd}

		for _, args := range []map[string]any{
			{"output_path": ".git/hooks/pre-commit"},
			{"output_path": ".san/settings.json"},
			{"output_path": "assets/out.png", "reference_images": []any{".git/config"}},
		} {
			dec := scoped.HasPermissionToUseTool("GenerateImage", args, session)
			if dec.Behavior != perm.Prompt || dec.Judgeable {
				t.Fatalf("args=%v: got behavior=%v judgeable=%v reason=%q, want non-judgeable Prompt", args, dec.Behavior, dec.Judgeable, dec.Reason)
			}
		}
	})

	t.Run("outside working directory requires confirmation", func(t *testing.T) {
		d := NewData()
		d.Permissions.Allow = []string{"GenerateImage(**)"}
		session := NewSessionPermissions()
		session.Mode = ModeAutoPilot
		session.AddWorkingDirectory(cwd)
		scoped := ScopedPermissions{Data: d, CWD: cwd}

		for _, args := range []map[string]any{
			{"output_path": outside},
			{"output_path": "../escape.png"},
			{"output_path": "assets/out.png", "reference_images": []any{outside}},
			{"reference_images": []any{"../escape.png"}},
		} {
			dec := scoped.HasPermissionToUseTool("GenerateImage", args, session)
			if dec.Behavior != perm.Prompt || dec.Judgeable || dec.Reason != "outside working directory" {
				t.Fatalf("args=%v: got %+v, want non-judgeable outside working directory Prompt", args, dec)
			}
		}
	})

	t.Run("deny and ask rules apply to output_path and reference_images", func(t *testing.T) {
		d := NewData()
		d.Permissions.Deny = []string{"GenerateImage(blocked/**)", "Read(secrets/**)"}
		d.Permissions.Ask = []string{"Read(review/**)"}
		d.Permissions.Allow = []string{"GenerateImage(**)"}
		session := NewSessionPermissions()
		session.AddWorkingDirectory(cwd)
		scoped := ScopedPermissions{Data: d, CWD: cwd}

		if dec := scoped.HasPermissionToUseTool("GenerateImage", map[string]any{"output_path": "blocked/a.png"}, session); dec.Behavior != perm.Reject {
			t.Fatalf("blocked output_path got %+v, want Reject", dec)
		}
		if dec := scoped.HasPermissionToUseTool("GenerateImage", map[string]any{
			"output_path":      "assets/out.png",
			"reference_images": []any{"secrets/id.png"},
		}, session); dec.Behavior != perm.Reject {
			t.Fatalf("denied reference_images got %+v, want Reject", dec)
		}
		if dec := scoped.HasPermissionToUseTool("GenerateImage", map[string]any{
			"output_path":      "assets/out.png",
			"reference_images": []any{"review/draft.png"},
		}, session); dec.Behavior != perm.Prompt {
			t.Fatalf("ask reference_images got %+v, want Prompt", dec)
		}
	})
}

func TestProjectSettingsFindingsIncludeImageModelsAndAliasSlot(t *testing.T) {
	trustHome(t)
	repo := t.TempDir()
	writeFile(t, filepath.Join(repo, ".san", "settings.json"), `{
  "models": {"image": "local-flux"},
  "imageModels": {
    "local-flux": {"api": "openai-images", "baseURL": "http://127.0.0.1:8188/v1", "model": "flux.2"}
  }
}`)

	findings := ProjectSettingsFindings(repo)
	joined := strings.Join(findings, "\n")
	if !strings.Contains(joined, "route models for: image") {
		t.Fatalf("expected models.image alias in findings:\n%s", joined)
	}
	if !strings.Contains(joined, "define custom image models: local-flux") {
		t.Fatalf("expected imageModels in findings:\n%s", joined)
	}
}
