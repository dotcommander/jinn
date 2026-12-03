package jinn

import (
	"sort"
	"strings"
)

func routeCallTemplate(tool schemaTool, need string) *RouteCallTemplate {
	replace := make([]string, 0)
	need = strings.ToLower(need)
	parameters := routeParameterShape(tool, need)
	arguments := requiredObjectTemplate(parameters, "", &replace)
	if tool.Function.Name == "read_file" && arguments["path"] != nil && strings.Contains(need, "range") {
		properties, _ := parameters["properties"].(map[string]any)
		constraint, _ := properties["ranges"].(map[string]any)
		arguments["ranges"] = schemaTemplateValue(constraint, "ranges", &replace)
	}
	return &RouteCallTemplate{Tool: tool.Function.Name, Arguments: arguments, Replace: replace}
}

// routeParameterShape chooses a concrete accepted form for the caller's task.
// Constraints remain in the shared root properties; branches define membership.
func routeParameterShape(tool schemaTool, need string) map[string]any {
	parameters := tool.Function.Parameters
	branches, _ := parameters["oneOf"].([]any)
	if len(branches) == 0 {
		return parameters
	}
	field, action := routeShapeSelector(tool.Function.Name, need)
	if field == "" && action == "" {
		return parameters
	}
	branch := routeMatchingBranch(branches, field, action)
	if branch == nil {
		return parameters
	}
	rootProperties, _ := parameters["properties"].(map[string]any)
	branchProperties, _ := branch["properties"].(map[string]any)
	properties := make(map[string]any, len(branchProperties))
	for key, value := range branchProperties {
		constraint, _ := value.(map[string]any)
		if len(constraint) == 0 {
			value = rootProperties[key]
		}
		properties[key] = value
	}
	return map[string]any{"type": "object", "properties": properties, "required": branch["required"], "additionalProperties": false}
}

func routeShapeSelector(name, need string) (field, action string) {
	field = "path"
	switch name {
	case "read_file":
		if routeBatchIntent(need) && !routeNeedContains(need, "one file", "single file", "same file") {
			field = "files"
		}
	case "lsp_query":
		if routeBatchIntent(need) {
			field = "queries"
		}
	case "project":
		action = "detect"
		if routeNeedContains(need, "orient", "entrypoint", "entry point", "where to start", "trace", "topic") {
			action = "orient"
		}
	case "web":
		action = "fetch"
		switch {
		case routeNeedContains(need, "check", "claim", "evidence", "verify"):
			action = "check"
		case routeNeedContains(need, "snapshot", "saved", "stored"):
			action = "content"
		case routeNeedContains(need, "search", "find", "discover"):
			action = "search"
		}
	default:
		return "", ""
	}
	return field, action
}

func routeMatchingBranch(branches []any, field, action string) map[string]any {
	var branch map[string]any
	for _, raw := range branches {
		candidate, _ := raw.(map[string]any)
		if routeBranchMatches(candidate, field, action) {
			branch = candidate
		}
	}
	return branch
}

func routeBranchMatches(candidate map[string]any, field, action string) bool {
	if action == "" {
		for _, required := range stringSlice(candidate["required"]) {
			if required == field {
				return true
			}
		}
		return false
	}
	properties, _ := candidate["properties"].(map[string]any)
	constraint, _ := properties["action"].(map[string]any)
	values := stringSlice(constraint["enum"])
	return len(values) == 1 && values[0] == action
}

func routeBatchIntent(need string) bool {
	return routeNeedContains(need, " files", "queries", "multiple", "several", "many", "batch", "at once", "together", "two ", "three ", "four ", "five ", "six ")
}

func routeNeedContains(text string, terms ...string) bool {
	for _, term := range terms {
		if strings.Contains(text, term) {
			return true
		}
	}
	return false
}

func requiredObjectTemplate(schema map[string]any, prefix string, replace *[]string) map[string]any {
	properties, _ := schema["properties"].(map[string]any)
	required := stringSlice(schema["required"])
	sort.Strings(required)
	result := make(map[string]any, len(required))
	for _, name := range required {
		property, _ := properties[name].(map[string]any)
		path := name
		if prefix != "" {
			path = prefix + "." + name
		}
		result[name] = schemaTemplateValue(property, path, replace)
	}
	return result
}

func schemaTemplateValue(schema map[string]any, path string, replace *[]string) any {
	if value, ok := schema["default"]; ok {
		return cloneJSONValue(value)
	}
	if values, ok := schema["enum"].([]any); ok && len(values) > 0 {
		return cloneJSONValue(values[0])
	}
	switch schema["type"] {
	case "object":
		result := requiredObjectTemplate(schema, path, replace)
		if len(result) == 0 && path != "" {
			*replace = append(*replace, strings.TrimPrefix(path, "."))
			return "<required>"
		}
		return result
	case "array":
		items, _ := schema["items"].(map[string]any)
		if minimum, _ := schema["minItems"].(float64); minimum > 0 {
			return []any{schemaTemplateValue(items, path+"[]", replace)}
		}
		return []any{}
	case "boolean":
		return false
	case "integer", "number":
		if minimum, ok := schema["minimum"].(float64); ok {
			return minimum
		}
		return 0
	default:
		*replace = append(*replace, strings.TrimPrefix(path, "."))
		return "<required>"
	}
}

func stringSlice(raw any) []string {
	values, _ := raw.([]any)
	result := make([]string, 0, len(values))
	for _, value := range values {
		if text, ok := value.(string); ok {
			result = append(result, text)
		}
	}
	return result
}
