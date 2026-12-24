package setting

import (
	"maps"
	"path/filepath"
	"slices"
	"strings"
)

// PermissionPaths returns a copy with native file paths resolved against the
// execution directory. It never changes the arguments passed to the tool.
func PermissionPaths(name string, args map[string]any, cwd string) map[string]any {
	if cwd == "" {
		return args
	}
	switch name {
	case "Read", "Write", "Edit":
		path, _ := args["file_path"].(string)
		if path == "" || filepath.IsAbs(path) {
			return args
		}
		resolved := maps.Clone(args)
		resolved["file_path"] = filepath.Join(cwd, path)
		return resolved
	case "GenerateImage":
		var resolved map[string]any
		ensureCopy := func() {
			if resolved == nil {
				resolved = maps.Clone(args)
			}
		}
		if outPath := ruleFilePath(name, args); outPath != "" && !filepath.IsAbs(outPath) {
			ensureCopy()
			resolved["output_path"] = filepath.Join(cwd, outPath)
		}
		switch raw := args["reference_images"].(type) {
		case []any:
			var next []any
			for i, item := range raw {
				p, ok := item.(string)
				if !ok {
					continue
				}
				trimmed := strings.TrimSpace(p)
				if trimmed == "" || filepath.IsAbs(trimmed) {
					continue
				}
				if next == nil {
					next = slices.Clone(raw)
				}
				next[i] = filepath.Join(cwd, trimmed)
			}
			if next != nil {
				ensureCopy()
				resolved["reference_images"] = next
			}
		case []string:
			var next []string
			for i, p := range raw {
				trimmed := strings.TrimSpace(p)
				if trimmed == "" || filepath.IsAbs(trimmed) {
					continue
				}
				if next == nil {
					next = slices.Clone(raw)
				}
				next[i] = filepath.Join(cwd, trimmed)
			}
			if next != nil {
				ensureCopy()
				resolved["reference_images"] = next
			}
		}
		if resolved != nil {
			return resolved
		}
		return args
	default:
		return args
	}
}

func permissionPathsChanged(name string, orig, resolved map[string]any) bool {
	if ruleFilePath(name, orig) != ruleFilePath(name, resolved) {
		return true
	}
	if name == "GenerateImage" {
		return !slices.Equal(referenceImagePaths(orig), referenceImagePaths(resolved))
	}
	return false
}

// ScopedPermissions keeps rule matching on both the submitted and execution
// paths while safety checks see only the execution path.
type ScopedPermissions struct {
	Data *Data
	CWD  string
}

func (s ScopedPermissions) prepare(name string, args map[string]any) (*Data, map[string]any) {
	resolved := PermissionPaths(name, args, s.CWD)
	if !permissionPathsChanged(name, args, resolved) {
		return s.Data, resolved
	}
	data := *s.Data
	// Preserve original-path matches without changing deny/ask/allow precedence.
	extend := func(rules []string, matched bool) []string {
		if matched {
			return append(append([]string(nil), rules...), name+"(**)")
		}
		return rules
	}
	data.Permissions.Deny = extend(data.Permissions.Deny, s.Data.DenyRule(name, args) != "")
	data.Permissions.Ask = extend(data.Permissions.Ask, s.Data.askRule(name, args) != "")
	_, allowed := MatchAllowList(name, cleanPathArgs(name, args), data.Permissions.Allow)
	data.Permissions.Allow = extend(data.Permissions.Allow, allowed)
	return &data, resolved
}
func (s ScopedPermissions) DenyRule(name string, args map[string]any) string {
	data, resolved := s.prepare(name, args)
	return data.DenyRule(name, resolved)
}
func (s ScopedPermissions) HasPermissionToUseTool(name string, args map[string]any, session *SessionPermissions) PermissionDecision {
	data, resolved := s.prepare(name, args)
	return data.HasPermissionToUseTool(name, resolved, session)
}
func (s ScopedPermissions) CanApproveByHook(name string, args map[string]any, session *SessionPermissions) bool {
	data, resolved := s.prepare(name, args)
	return data.CanApproveByHook(name, resolved, session)
}
