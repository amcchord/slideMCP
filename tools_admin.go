package main

// slide_admin: users + accounts + user avatar, plus read-only billing
// (v1.53.0; handlers in tools_billing.go). Renamed from
// slide_user_management; clients moved to their own slide_clients tool.

func handleAdminTool(args map[string]interface{}) (string, error) {
	ops := ToolOperations{
		"list_users":      listUsers,
		"get_user":        getUser,
		"get_user_avatar": handleGetUserAvatar,
		"list_accounts":   listAccounts,
		"get_account":     getAccount,
		"update_account":  updateAccount,
	}
	for op, handler := range billingOperations() {
		ops[op] = handler
	}
	return HandleToolWithOperations(CreateToolConfig("slide_admin", shapeOperations(ops)), args)
}

var adminOperationEnums = append([]string{"list_users", "get_user", "get_user_avatar", "list_accounts", "get_account", "update_account"}, billingOperationEnums...)

func getAdminToolInfo() ToolInfo {
	props := map[string]interface{}{
		"operation": map[string]interface{}{
			"type":        "string",
			"description": "The operation to perform.",
			"enum":        adminOperationEnums,
		},
		"user_id": map[string]interface{}{
			"type":        "string",
			"description": "User ID. Required for `get_user`, `get_user_avatar`.",
		},
		"account_id": map[string]interface{}{
			"type":        "string",
			"description": "Account ID. Required for `get_account`, `update_account`.",
		},
		"alert_emails": map[string]interface{}{
			"type":        "array",
			"description": "Email addresses to receive account-level alerts. Required for `update_account`.",
			"items":       map[string]interface{}{"type": "string"},
		},
	}
	for k, v := range billingSchemaProperties() {
		props[k] = v
	}
	for k, v := range commonListProperties() {
		if _, exists := props[k]; !exists {
			props[k] = v
		}
	}

	conditions := []map[string]interface{}{
		{"if": ifOp("get_user"), "then": req("user_id")},
		{"if": ifOp("get_user_avatar"), "then": req("user_id")},
		{"if": ifOp("get_account"), "then": req("account_id")},
		{"if": ifOp("update_account"), "then": req("account_id", "alert_emails")},
	}
	conditions = append(conditions, billingSchemaConditions()...)

	return ToolInfo{
		Name: "slide_admin",
		Description: "Slide MCP - Slide account + user administration and Slide billing. " +
			"REACH FOR THIS whenever the user mentions 'Slide users', 'who has access to Slide', " +
			"'change alert email recipients', 'Slide account settings', " +
			"or Slide billing: an invoice, credit memo, quote, subscription, or license count. " +
			"Operations (users are read-only here; invite or remove users in Slide Console): `list_users`, `get_user`, `get_user_avatar` (returns a data: URL), " +
			"`list_accounts`, `get_account`, `update_account` (currently just `alert_emails`); " +
			"billing (read-only): `list_invoices`, `list_credit_memos`, `list_quotes` (open quotes), " +
			"`list_subscriptions` (one entry per license, rolled up by SKU), and `get_invoice_pdf` / `get_credit_memo_pdf` / " +
			"`get_quote_pdf` (saves the PDF to a local folder and returns its path). Invoice, credit memo and subscription " +
			"amounts are in the smallest currency unit (cents); quote amounts are in dollars. " +
			"Note: client management moved to `slide_clients`.",
		InputSchema: map[string]interface{}{
			"type":       "object",
			"properties": props,
			"required":   []string{"operation"},
			"allOf":      conditions,
		},
	}
}

// (handleGetUserAvatar continues to live in tools_v127.go)
