package main

// slide_clients: client (organisational unit) CRUD plus per-client
// reports (v1.53.0; handlers in tools_reports.go). Split out of the
// v3 slide_user_management mega-tool because in MSP workflows clients
// are touched far more often than users/accounts.

func handleClientsTool(args map[string]interface{}) (string, error) {
	ops := ToolOperations{
		"list":   listClients,
		"get":    getClient,
		"create": createClient,
		"update": updateClient,
		"delete": deleteClient,
	}
	for op, handler := range reportOperations() {
		ops[op] = handler
	}
	resolutions := map[string]ResolutionSpec{
		"get":    {IDKey: "client_id", Kind: "client"},
		"update": {IDKey: "client_id", Kind: "client"},
		"delete": {IDKey: "client_id", Kind: "client"},
	}
	for op, spec := range reportResolutions() {
		resolutions[op] = spec
	}
	return HandleToolWithOperations(CreateToolConfigWithResolutions("slide_clients", shapeOperations(ops), resolutions), args)
}

var clientsOperationEnums = append([]string{"list", "get", "create", "update", "delete"}, reportOperationEnums...)

func getClientsToolInfo() ToolInfo {
	props := map[string]interface{}{
		"operation": map[string]interface{}{
			"type":        "string",
			"description": "The operation to perform.",
			"enum":        clientsOperationEnums,
		},
		"client_id": map[string]interface{}{
			"type":        "string",
			"description": "Client ID. Required for `get`, `update`, `delete`, `create_report`; optional filter for `list_reports` (alternative: `name_hint`).",
		},
		"name_hint": map[string]interface{}{
			"type": "string",
			"description": "Alternative to an explicit ID (case-insensitive). Reads accept a prefix/substring; operations that change something need an exact name or an explicit *_id. " +
				"`get` / `update` / `delete` / `create_report` / `list_reports`: a client name. " +
				"Single-report operations except `send_report`: a report name or its client's name.",
		},
		"name": map[string]interface{}{
			"type":        "string",
			"description": "Client name for `create` (required) / `update`; report name (max 100 chars) for `create_report` (required) / `update_report`.",
		},
		"comments": map[string]interface{}{
			"type":        "string",
			"description": "Free-form notes.",
		},
	}
	for k, v := range reportSchemaProperties() {
		props[k] = v
	}
	for k, v := range commonListProperties() {
		if _, exists := props[k]; !exists {
			props[k] = v
		}
	}

	conditions := []map[string]interface{}{
		{"if": ifOp("get"), "then": reqEither("client_id", "name_hint")},
		{"if": ifOp("create"), "then": req("name")},
		{"if": ifOp("update"), "then": reqEither("client_id", "name_hint")},
		{"if": ifOp("delete"), "then": reqEither("client_id", "name_hint")},
	}
	conditions = append(conditions, reportSchemaConditions()...)

	return ToolInfo{
		Name: "slide_clients",
		Description: "Slide MCP - manage MSP clients (organisational units) and their client reports. " +
			"REACH FOR THIS whenever the user mentions an MSP client by name, 'add a new client', 'list my clients', " +
			"'who are my customers in Slide', wants to update a client's details, or asks about a client report / " +
			"scheduled report (a monthly BCDR summary emailed to the client). " +
			"Operations: `list`, `get`, `create`, `update`, `delete`; reports: `list_reports`, `get_report`, `create_report`, " +
			"`update_report`, `delete_report`, `get_report_schedule`, `set_report_schedule` (create/replace), " +
			"`update_report_schedule` (partial, e.g. enabled=false to pause), `delete_report_schedule`, " +
			"`send_report` (emails the report to its recipients NOW - always confirm the report and recipients with the user first; " +
			"needs an explicit report_id). Accepts client_id OR name_hint on client operations and report_id OR name_hint on report operations. " +
			"Reports covering all clients (made in Slide Console) are not visible here. " +
			"Use `slide_overview for_client` for a richer client + devices + agents view.",
		InputSchema: map[string]interface{}{
			"type":       "object",
			"properties": props,
			"required":   []string{"operation"},
			"allOf":      conditions,
		},
	}
}
