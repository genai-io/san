package tool

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"regexp"
	"slices"
	"strings"
	"unicode"

	"github.com/genai-io/san/internal/core"
	"github.com/genai-io/sdk-go/pkg/agent"
	"github.com/genai-io/sdk-go/pkg/ai"
)

const (
	ToolToolSearch = "ToolSearch"
	ToolToolCall   = "ToolCall"
	ToolToolScript = "ToolScript"

	defaultDeferredSearchLimit = 8
	maxDeferredSearchLimit     = 25
	reminderBareNameCap        = 200
)

var validDeferredToolName = regexp.MustCompile(`^[A-Za-z0-9_.:/-]+$`)

var emptyDeferredSchema = map[string]any{
	"type":       "object",
	"properties": map[string]any{},
}

func splitMCPName(name string) (server, bare string, isMCP bool) {
	rest, ok := strings.CutPrefix(name, "mcp__")
	if !ok {
		return "", name, false
	}
	srv, toolName, ok := strings.Cut(rest, "__")
	if !ok || srv == "" || toolName == "" {
		return "", name, false
	}
	return srv, toolName, true
}

func schemaOrEmpty(def any) any {
	if def == nil {
		return emptyDeferredSchema
	}
	return def
}

// ParseToolCallInput extracts the target tool name and arguments map from a
// ToolCall invocation payload. Recursive calls to ToolSearch/ToolCall are rejected.
func ParseToolCallInput(input map[string]any) (toolName string, args map[string]any, ok bool) {
	if input == nil {
		return "", nil, false
	}
	rawTool, _ := input["tool"].(string)
	toolName = strings.TrimSpace(rawTool)
	if !validDeferredToolName.MatchString(toolName) || toolName == ToolToolSearch || toolName == ToolToolCall || toolName == ToolToolScript {
		return toolName, nil, false
	}
	if rawArgs, exists := input["arguments"]; exists && rawArgs != nil {
		m, isMap := rawArgs.(map[string]any)
		if !isMap {
			return toolName, nil, false
		}
		args = m
	} else {
		args = map[string]any{}
	}
	return toolName, args, true
}

// ResolveToolCallName unwraps a ToolCall invocation's raw JSON arguments to the
// canonical target tool name for hooks and display.
func ResolveToolCallName(name, rawArgs string) string {
	effName, _ := ResolveToolCall(name, rawArgs)
	return effName
}

// ResolveToolCall unwraps a ToolCall proxy invocation to its canonical target
// tool name and inner JSON arguments object. Non-ToolCall invocations return
// their inputs unchanged.
func ResolveToolCall(name, rawArgs string) (effName, effArgs string) {
	if name != ToolToolCall {
		return name, rawArgs
	}
	input, err := core.ParseToolInput(rawArgs)
	if err != nil {
		return name, rawArgs
	}
	target, args, ok := ParseToolCallInput(input)
	if !ok {
		return name, rawArgs
	}
	encoded, err := json.Marshal(args)
	if err != nil {
		return target, rawArgs
	}
	return target, string(encoded)
}

var validMCPServerSegment = regexp.MustCompile(`^[A-Za-z0-9.-]+(_[A-Za-z0-9.-]+)*$`)

// IsValidToolSelector reports whether sel is either a valid exact tool name or
// a strict MCP server wildcard ("mcp__<server>__*", rejecting embedded "__").
func IsValidToolSelector(sel string) bool {
	if prefix, ok := strings.CutSuffix(sel, "__*"); ok {
		srv, ok := strings.CutPrefix(prefix, "mcp__")
		return ok && srv != "" && validMCPServerSegment.MatchString(srv)
	}
	return validDeferredToolName.MatchString(sel)
}

// MatchToolSelector reports whether selector matches toolName, supporting
// case-insensitive exact names and strict "mcp__<server>__*" server wildcards.
func MatchToolSelector(selector, toolName string) bool {
	if prefix, ok := strings.CutSuffix(selector, "__*"); ok {
		srv, ok := strings.CutPrefix(prefix, "mcp__")
		if !ok || srv == "" || !validMCPServerSegment.MatchString(srv) {
			return false
		}
		targetSrv, _, isMCP := splitMCPName(toolName)
		return isMCP && strings.EqualFold(targetSrv, srv)
	}
	return strings.EqualFold(selector, toolName)
}

type scoredSchema struct {
	schema core.ToolSchema
	score  float64
}

// SearchDeferredSchemas ranks deferred built-in and MCP tool schemas matching
// query and optional server filter ("built-in" or an MCP server name).
func SearchDeferredSchemas(schemas []core.ToolSchema, query, server string, limit int) []core.ToolSchema {
	if limit <= 0 {
		limit = defaultDeferredSearchLimit
	}
	if limit > maxDeferredSearchLimit {
		limit = maxDeferredSearchLimit
	}
	serverFilter := strings.ToLower(strings.TrimSpace(server))
	trimmedQuery := strings.TrimSpace(query)

	filtered := make([]core.ToolSchema, 0, len(schemas))
	for _, s := range schemas {
		srv, _, isMCP := splitMCPName(s.Name)
		if serverFilter != "" {
			if serverFilter == "built-in" || serverFilter == "builtin" {
				if isMCP {
					continue
				}
			} else if !isMCP || strings.ToLower(srv) != serverFilter {
				continue
			}
		}
		filtered = append(filtered, s)
	}
	if len(filtered) == 0 {
		return nil
	}

	if trimmedQuery == "" {
		slices.SortFunc(filtered, func(a, b core.ToolSchema) int {
			return strings.Compare(a.Name, b.Name)
		})
		if len(filtered) > limit {
			filtered = filtered[:limit]
		}
		return filtered
	}

	qLower := strings.ToLower(trimmedQuery)
	qTerms := tokenizeDeferred(trimmedQuery)
	var re *regexp.Regexp
	if strings.ContainsAny(trimmedQuery, `.*+?[]()|^$\`) {
		re, _ = regexp.Compile("(?i)" + trimmedQuery)
	}

	docFreq := make(map[string]int, len(qTerms))
	docTokens := make([][]string, len(filtered))
	totalDocLen := 0
	for i, s := range filtered {
		tokens := tokenizeSchemaText(s)
		docTokens[i] = tokens
		totalDocLen += len(tokens)
		seen := make(map[string]bool, len(tokens))
		for _, tok := range tokens {
			if !seen[tok] {
				seen[tok] = true
				docFreq[tok]++
			}
		}
	}
	avgDocLen := max(1.0, float64(totalDocLen)/float64(len(filtered)))

	const k1 = 1.2
	const b = 0.75
	nDocs := float64(len(filtered))

	scored := make([]scoredSchema, 0, len(filtered))
	for i, s := range filtered {
		srv, bare, isMCP := splitMCPName(s.Name)
		nameLower := strings.ToLower(s.Name)
		bareLower := strings.ToLower(bare)
		srvLower := "built-in"
		if isMCP {
			srvLower = strings.ToLower(srv)
		}
		descLower := strings.ToLower(s.Description)

		score := 0.0
		if nameLower == qLower || bareLower == qLower {
			score += 50
		} else if strings.HasPrefix(bareLower, qLower) || strings.HasPrefix(nameLower, qLower) {
			score += 20
		} else if strings.Contains(bareLower, qLower) || strings.Contains(nameLower, qLower) {
			score += 12
		}
		if srvLower == qLower {
			score += 15
		} else if strings.Contains(srvLower, qLower) {
			score += 6
		}
		if strings.Contains(descLower, qLower) {
			score += 5
		}
		if re != nil && (re.MatchString(s.Name) || re.MatchString(s.Description)) {
			score += 10
		}

		tf := make(map[string]int, len(docTokens[i]))
		for _, tok := range docTokens[i] {
			tf[tok]++
		}
		docLen := float64(len(docTokens[i]))
		for _, term := range qTerms {
			if freq := tf[term]; freq > 0 {
				df := float64(docFreq[term])
				idf := math.Log((nDocs-df+0.5)/(df+0.5) + 1.0)
				score += idf * (float64(freq) * (k1 + 1)) / (float64(freq) + k1*(1-b+b*docLen/avgDocLen))
			}
			if strings.Contains(bareLower, term) {
				score += 4
			}
			if strings.Contains(srvLower, term) {
				score += 2
			}
		}
		if score > 0 {
			scored = append(scored, scoredSchema{schema: s, score: score})
		}
	}

	slices.SortFunc(scored, func(a, b scoredSchema) int {
		if a.score != b.score {
			if a.score > b.score {
				return -1
			}
			return 1
		}
		return strings.Compare(a.schema.Name, b.schema.Name)
	})
	if len(scored) > limit {
		scored = scored[:limit]
	}
	out := make([]core.ToolSchema, len(scored))
	for i, e := range scored {
		out[i] = e.schema
	}
	return out
}

// SelectDeferredSchemas resolves exact tool names (built-in names, canonical
// mcp__server__tool names, server/tool, or unambiguous bare names).
func SelectDeferredSchemas(schemas []core.ToolSchema, names []string) (found []core.ToolSchema, missing []string) {
	byFull := make(map[string]core.ToolSchema, len(schemas))
	bySlash := make(map[string]core.ToolSchema, len(schemas))
	byBare := make(map[string][]core.ToolSchema, len(schemas))
	for _, s := range schemas {
		byFull[s.Name] = s
		srv, bare, isMCP := splitMCPName(s.Name)
		if isMCP {
			bySlash[srv+"/"+bare] = s
		}
		byBare[bare] = append(byBare[bare], s)
	}
	seen := make(map[string]bool, len(names))
	for _, raw := range names {
		name := strings.TrimSpace(raw)
		if name == "" {
			continue
		}
		if s, ok := byFull[name]; ok {
			if !seen[s.Name] {
				seen[s.Name] = true
				found = append(found, s)
			}
			continue
		}
		if s, ok := bySlash[name]; ok {
			if !seen[s.Name] {
				seen[s.Name] = true
				found = append(found, s)
			}
			continue
		}
		if matches := byBare[name]; len(matches) > 0 {
			sorted := slices.Clone(matches)
			slices.SortFunc(sorted, func(a, b core.ToolSchema) int {
				return strings.Compare(a.Name, b.Name)
			})
			for _, s := range sorted {
				if !seen[s.Name] {
					seen[s.Name] = true
					found = append(found, s)
				}
			}
			continue
		}
		missing = append(missing, name)
	}
	return found, missing
}

// FormatDeferredReminder renders a compact bare-name directory of all deferred
// built-in and MCP tools for reminder.ProviderDeferredTools. When promoteMode
// is true (ToolCall disabled), instructions tell the model that ToolSearch
// loads matched tools directly into its available tool list.
func FormatDeferredReminder(deferred []core.ToolSchema, promoteMode ...bool) string {
	if len(deferred) == 0 {
		return ""
	}
	promote := len(promoteMode) > 0 && promoteMode[0]
	var builtins []string
	mcpGroups := make(map[string][]string)
	for _, s := range deferred {
		srv, bare, isMCP := splitMCPName(s.Name)
		if !isMCP {
			builtins = append(builtins, s.Name)
			continue
		}
		mcpGroups[srv] = append(mcpGroups[srv], bare)
	}
	slices.Sort(builtins)
	servers := make([]string, 0, len(mcpGroups))
	for srv := range mcpGroups {
		servers = append(servers, srv)
		slices.Sort(mcpGroups[srv])
	}
	slices.Sort(servers)

	var b strings.Builder
	if promote {
		b.WriteString("Deferred tools are available via ToolSearch (schemas omitted to save context).\n")
		b.WriteString("Only use ToolSearch for the deferred tools listed below; do not search tools already available directly.\n")
		b.WriteString("Call ToolSearch with select=[\"<name>\"] (or \"mcp__<server>__<tool>\" for MCP) or query=\"...\" to load matching tools directly into your tool list, then invoke them directly.\n\n")
	} else {
		b.WriteString("Deferred tools are available via ToolSearch and ToolCall (schemas omitted to save context).\n")
		b.WriteString("Only use ToolSearch for the deferred tools listed below; do not search tools already available directly.\n")
		b.WriteString("Call ToolSearch with select=[\"<name>\"] (or \"mcp__<server>__<tool>\" for MCP) or query=\"...\" to inspect inputSchema, then invoke via ToolCall.\n\n")
	}
	if len(builtins) > 0 {
		fmt.Fprintf(&b, "- built-in: %s\n", strings.Join(builtins, ", "))
	}
	if len(deferred) > reminderBareNameCap {
		for _, srv := range servers {
			fmt.Fprintf(&b, "- %s (%d tools)\n", srv, len(mcpGroups[srv]))
		}
	} else {
		for _, srv := range servers {
			fmt.Fprintf(&b, "- %s: %s\n", srv, strings.Join(mcpGroups[srv], ", "))
		}
	}
	return strings.TrimRight(b.String(), "\n")
}

// ValidateToolArguments validates required keys, forbidden extra keys, and
// top-level property JSON types before executing a deferred tool.
func ValidateToolArguments(schema core.ToolSchema, args map[string]any) error {
	def, ok := schema.Definition.(map[string]any)
	if !ok || len(def) == 0 {
		return nil
	}
	if args == nil {
		args = map[string]any{}
	}

	var required []string
	switch r := def["required"].(type) {
	case []string:
		required = r
	case []any:
		for _, v := range r {
			if s, ok := v.(string); ok {
				required = append(required, s)
			}
		}
	}
	var missing []string
	for _, field := range required {
		if _, exists := args[field]; !exists {
			missing = append(missing, field)
		}
	}
	if len(missing) > 0 {
		return fmt.Errorf("missing required argument(s): %s", strings.Join(missing, ", "))
	}

	props, _ := def["properties"].(map[string]any)
	if addl, ok := def["additionalProperties"].(bool); ok && !addl && props != nil {
		var unknown []string
		for k := range args {
			if _, ok := props[k]; !ok {
				unknown = append(unknown, k)
			}
		}
		if len(unknown) > 0 {
			slices.Sort(unknown)
			return fmt.Errorf("unknown argument(s): %s", strings.Join(unknown, ", "))
		}
	}

	for key, val := range args {
		if props == nil {
			continue
		}
		propSchema, ok := props[key].(map[string]any)
		if !ok {
			continue
		}
		if err := checkDeferredValueType(key, val, propSchema["type"]); err != nil {
			return err
		}
	}
	return nil
}

func checkDeferredValueType(key string, val any, typeSpec any) error {
	if typeSpec == nil {
		return nil
	}
	var allowed []string
	switch t := typeSpec.(type) {
	case string:
		allowed = []string{t}
	case []string:
		allowed = t
	case []any:
		for _, item := range t {
			if s, ok := item.(string); ok {
				allowed = append(allowed, s)
			}
		}
	default:
		return nil
	}
	if len(allowed) == 0 {
		return nil
	}
	for _, expected := range allowed {
		if matchesDeferredJSONType(val, expected) {
			return nil
		}
	}
	return fmt.Errorf("argument %q has wrong type (expected %s)", key, strings.Join(allowed, "|"))
}

func matchesDeferredJSONType(val any, expected string) bool {
	switch expected {
	case "string":
		_, ok := val.(string)
		return ok
	case "boolean":
		_, ok := val.(bool)
		return ok
	case "number":
		switch val.(type) {
		case float64, float32, int, int64, int32, json.Number:
			return true
		}
		return false
	case "integer":
		switch v := val.(type) {
		case int, int64, int32:
			return true
		case float64:
			return math.Trunc(v) == v
		case json.Number:
			_, err := v.Int64()
			return err == nil
		}
		return false
	case "array":
		_, ok := val.([]any)
		return ok
	case "object":
		_, ok := val.(map[string]any)
		return ok
	case "null":
		return val == nil
	default:
		return true
	}
}

func tokenizeSchemaText(s core.ToolSchema) []string {
	var b strings.Builder
	b.WriteString(s.Name)
	b.WriteByte(' ')
	b.WriteString(s.Description)
	if def, ok := s.Definition.(map[string]any); ok {
		if props, ok := def["properties"].(map[string]any); ok {
			for k := range props {
				b.WriteByte(' ')
				b.WriteString(k)
			}
		}
	}
	return tokenizeDeferred(b.String())
}

func tokenizeDeferred(text string) []string {
	parts := strings.FieldsFunc(text, func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r)
	})
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if p != "" {
			out = append(out, strings.ToLower(p))
		}
	}
	return out
}

type deferredSearchTool struct {
	catalog   func() []core.Tool
	onPromote func(core.Tool)
}

type deferredCallTool struct {
	catalog func() []core.Tool
}

// NewDeferredTools returns the fixed ToolSearch + ToolCall pair backed by a
// live catalog of deferred built-in and MCP core.Tools (proxy mode).
func NewDeferredTools(catalog func() []core.Tool) (searchTool, callTool core.Tool) {
	return NewDeferredSearchTool(catalog, nil), NewDeferredCallTool(catalog)
}

// NewDeferredSearchTool returns ToolSearch. When onPromote is non-nil (promote
// mode, used when ToolCall is disabled), matched deferred tools are promoted
// directly into req.Tools so the model can invoke them natively.
func NewDeferredSearchTool(catalog func() []core.Tool, onPromote func(core.Tool)) core.Tool {
	return &deferredSearchTool{catalog: catalog, onPromote: onPromote}
}

// NewDeferredCallTool returns ToolCall for invoking deferred tools in proxy mode.
func NewDeferredCallTool(catalog func() []core.Tool) core.Tool {
	return &deferredCallTool{catalog: catalog}
}

func (t *deferredSearchTool) Schema() core.ToolSchema {
	desc := "Discover deferred tools (built-in or MCP) listed in <system-reminder> and inspect their JSON input schemas. Pass select=[\"<name>\"] for exact lookup or query=\"...\" for keyword/regex search, then invoke via ToolCall. Do not search tools already available directly."
	if t.onPromote != nil {
		desc = "Discover deferred tools (built-in or MCP) listed in <system-reminder> and load them directly into your available tool list. Pass select=[\"<name>\"] for exact lookup or query=\"...\" for keyword/regex search, then invoke loaded tools directly. Do not search tools already available directly."
	}
	return core.ToolSchema{
		Name:        ToolToolSearch,
		Description: desc,
		Definition: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"query": map[string]any{
					"type":        "string",
					"description": "Keyword or regex to match tool names, server names, descriptions, or parameter names.",
				},
				"select": map[string]any{
					"type":        "array",
					"items":       map[string]any{"type": "string"},
					"description": "Exact deferred tool names to fetch full schemas for (e.g. [\"WebSearch\", \"mcp__github__get_pr\"]).",
				},
				"server": map[string]any{
					"type":        "string",
					"description": "Optional source filter: \"built-in\" or an MCP server name.",
				},
				"limit": map[string]any{
					"type":        "integer",
					"description": "Maximum number of search matches to return (default 8, max 25).",
				},
			},
		},
	}
}

func (t *deferredSearchTool) Run(_ context.Context, call ai.ToolCall) (agent.Result, error) {
	input, err := core.ParseToolInput(call.Input)
	if err != nil {
		return agent.Result{}, fmt.Errorf("invalid ToolSearch input: %w", err)
	}
	var liveTools []core.Tool
	var schemas []core.ToolSchema
	byName := make(map[string]core.Tool)
	if t.catalog != nil {
		liveTools = t.catalog()
		schemas = make([]core.ToolSchema, 0, len(liveTools))
		for _, item := range liveTools {
			s := item.Schema()
			schemas = append(schemas, s)
			byName[s.Name] = item
		}
	}

	query, _ := input["query"].(string)
	server, _ := input["server"].(string)
	limit := defaultDeferredSearchLimit
	if v, ok := input["limit"].(float64); ok && v > 0 {
		limit = int(v)
	}
	var selectNames []string
	if rawSel, ok := input["select"].([]any); ok {
		for _, item := range rawSel {
			if s, ok := item.(string); ok && strings.TrimSpace(s) != "" {
				selectNames = append(selectNames, s)
			}
		}
	}

	var matched []core.ToolSchema
	var missing []string
	if len(selectNames) > 0 {
		selectPool := schemas
		if serverFilter := strings.ToLower(strings.TrimSpace(server)); serverFilter != "" {
			selectPool = make([]core.ToolSchema, 0, len(schemas))
			for _, s := range schemas {
				srv, _, isMCP := splitMCPName(s.Name)
				if serverFilter == "built-in" || serverFilter == "builtin" {
					if !isMCP {
						selectPool = append(selectPool, s)
					}
				} else if isMCP && strings.ToLower(srv) == serverFilter {
					selectPool = append(selectPool, s)
				}
			}
		}
		matched, missing = SelectDeferredSchemas(selectPool, selectNames)
	} else {
		matched = SearchDeferredSchemas(schemas, query, server, limit)
	}

	type toolDoc struct {
		Name        string `json:"name"`
		Description string `json:"description,omitempty"`
		InputSchema any    `json:"inputSchema"`
	}
	docs := make([]toolDoc, len(matched))
	var promoted []string
	for i, s := range matched {
		docs[i] = toolDoc{
			Name:        s.Name,
			Description: s.Description,
			InputSchema: schemaOrEmpty(s.Definition),
		}
		if t.onPromote != nil {
			if target := byName[s.Name]; target != nil {
				t.onPromote(target)
				promoted = append(promoted, s.Name)
			}
		}
	}
	payload := map[string]any{
		"tools":          docs,
		"deferred_total": len(schemas),
	}
	if len(promoted) > 0 {
		payload["loaded"] = promoted
		payload["mode"] = "promote"
	}
	if len(missing) > 0 {
		payload["not_found"] = missing
	}
	if len(docs) == 0 {
		payload["hint"] = "No matching deferred tools found. Check the deferred tool list in <system-reminder> or broaden your query."
	}
	encoded, err := json.MarshalIndent(payload, "", "  ")
	if err != nil {
		return agent.Result{}, err
	}
	return agent.Result{Content: ai.TextContent(string(encoded))}, nil
}

func (t *deferredCallTool) Schema() core.ToolSchema {
	return core.ToolSchema{
		Name:        ToolToolCall,
		Description: "Invoke a deferred built-in or MCP tool by name. Use ToolSearch first to inspect required arguments and inputSchema.",
		Definition: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"tool": map[string]any{
					"type":        "string",
					"description": "Target deferred tool name (e.g. \"Cron\" or \"mcp__github__get_pr\").",
				},
				"arguments": map[string]any{
					"type":        "object",
					"description": "Arguments object matching the target tool's inputSchema.",
				},
			},
			"required": []string{"tool"},
		},
	}
}

func (t *deferredCallTool) Run(ctx context.Context, call ai.ToolCall) (agent.Result, error) {
	input, err := core.ParseToolInput(call.Input)
	if err != nil {
		return agent.Result{}, fmt.Errorf("invalid ToolCall input: %w", err)
	}
	targetName, args, ok := ParseToolCallInput(input)
	if !ok {
		return agent.Result{}, fmt.Errorf("ToolCall requires a valid tool name and object arguments")
	}

	var target core.Tool
	if t.catalog != nil {
		for _, item := range t.catalog() {
			if item.Schema().Name == targetName {
				target = item
				break
			}
		}
	}
	if target == nil {
		return agent.Result{}, fmt.Errorf("deferred tool %q is not available; call ToolSearch to inspect available deferred tools", targetName)
	}
	schema := target.Schema()
	if err := ValidateToolArguments(schema, args); err != nil {
		schemaJSON, _ := json.Marshal(schemaOrEmpty(schema.Definition))
		return agent.Result{}, fmt.Errorf("invalid arguments for %s: %v\nExpected inputSchema: %s", targetName, err, string(schemaJSON))
	}
	encodedArgs, err := json.Marshal(args)
	if err != nil {
		return agent.Result{}, err
	}
	return target.Run(ctx, ai.ToolCall{
		ID:    call.ID,
		Name:  targetName,
		Input: string(encodedArgs),
	})
}
