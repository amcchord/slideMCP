package main

// Response helpers shared by the older CRUD handlers in api.go:
//
//   deletedResponse     - JSON body for delete-style operations, so tools
//                         that declare an outputSchema always return
//                         structuredContent (a plain-text "deleted" string
//                         makes Claude.ai report "Tool execution failed").
//   withResponseShaping - applies the cross-cutting `fields` / `format` /
//                         `hints` arguments to handlers that build their own
//                         JSON instead of going through formatList /
//                         formatSingle.

import (
	"encoding/json"
	"strings"
)

// deletedResponse returns {"deleted": true, <id_key>: <id>, ...} for the
// given ID argument keys, rendered through formatSingle so next_steps /
// _resolved are attached like any other response.
func deletedResponse(args map[string]interface{}, idKeys ...string) (string, error) {
	out := map[string]interface{}{"deleted": true}
	for _, key := range idKeys {
		if v, ok := args[key].(string); ok && v != "" {
			out[key] = v
		}
	}
	return formatSingle(out, args, formatCompact)
}

// withResponseShaping wraps a handler that returns its own JSON (list
// envelope {data, pagination, ...} or a single object) so it honours the
// same `fields`, `format` and `hints` arguments as formatList-based
// handlers. `fields` projects each entry of `data` (or the object itself);
// `format=detailed` indents and `compact` / `summary` print one line (these
// handlers have no separate summary view); without `format` the handler's
// own layout is kept. Non-JSON output is returned unchanged.
func withResponseShaping(handler OperationHandler) OperationHandler {
	return func(args map[string]interface{}) (string, error) {
		out, err := handler(args)
		if err != nil {
			return out, err
		}
		var parsed interface{}
		if json.Unmarshal([]byte(out), &parsed) != nil {
			return out, nil
		}
		if fields := extractFields(args); fields != nil {
			if obj, ok := parsed.(map[string]interface{}); ok {
				if data, ok := obj["data"].([]interface{}); ok {
					for i, entry := range data {
						if m, ok := entry.(map[string]interface{}); ok {
							data[i] = projectMap(m, fields)
						}
					}
				} else {
					parsed = projectMap(obj, fields)
				}
			}
		}
		compact, err := json.Marshal(parsed)
		if err != nil {
			return "", err
		}
		body := augmentJSONResponse(string(compact), args)
		defaultFormat := formatCompact
		if strings.Contains(out, "\n") {
			defaultFormat = formatDetailed
		}
		if extractFormat(args, defaultFormat) != formatDetailed {
			return body, nil
		}
		var final interface{}
		if err := json.Unmarshal([]byte(body), &final); err != nil {
			return body, nil
		}
		return formatJSON(final, formatDetailed)
	}
}

// shapeOperations wraps every handler in ops with withResponseShaping
// except those listed in skip (handlers that already format themselves).
func shapeOperations(ops ToolOperations, skip ...string) ToolOperations {
	out := make(ToolOperations, len(ops))
	for name, handler := range ops {
		if containsString(skip, name) {
			out[name] = handler
			continue
		}
		out[name] = withResponseShaping(handler)
	}
	return out
}
