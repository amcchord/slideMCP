package main

// slide_files: search, version, restore, push. Consolidates the v1.27.0
// FileSearch + PathVersion endpoints with the existing file-restore CRUD
// + push so a single tool covers the entire "find and recover a file"
// workflow an MSP tech actually executes.

import (
	"encoding/json"
	"fmt"
)

func handleFilesTool(args map[string]interface{}) (string, error) {
	return HandleToolWithOperations(CreateToolConfigWithResolutions("slide_files", shapeOperations(ToolOperations{
		"search":          handleFilesSearch,
		"versions":        handleFilesVersions,
		"list_restores":   listFileRestores,
		"get_restore":     getFileRestore,
		"create_restore":  createFileRestore,
		"delete_restore":  deleteFileRestore,
		"browse":          handleFilesBrowse,
		"list_pushes":     listFileRestorePushes,
		"create_push":     createFileRestorePush,
		"update_push":     updateFileRestorePush,
		"get_push_status": handleFilesGetPushStatus,
	}, "search", "versions", "get_push_status"), map[string]ResolutionSpec{
		"search":   {IDKey: "agent_id", Kind: "agent"},
		"versions": {IDKey: "agent_id", Kind: "agent"},
	}), args)
}

var filesOperationEnums = []string{
	"search", "versions",
	"list_restores", "get_restore", "create_restore", "delete_restore",
	"browse",
	"list_pushes", "create_push", "update_push", "get_push_status",
}

func getFilesToolInfo() ToolInfo {
	props := map[string]interface{}{
		"operation": map[string]interface{}{
			"type":        "string",
			"description": "The operation to perform.",
			"enum":        filesOperationEnums,
		},
		"agent_id": map[string]interface{}{
			"type":        "string",
			"description": "ID of the agent to search. Required for `search` and `versions` (alternative: pass `name_hint`).",
		},
		"name_hint": map[string]interface{}{
			"type":        "string",
			"description": "Alternative to agent_id for `search` and `versions`: an agent hostname or display name (case-insensitive; prefix/substring accepted - both are reads). Use this when the user says 'Bob's laptop' or 'the file server'.",
		},
		"search_term": map[string]interface{}{
			"type":        "string",
			"description": "File name (or substring) to search for. Required for `search`. Matches anywhere in the path.",
		},
		"path": map[string]interface{}{
			"type":        "string",
			"description": "Full file path to look up versions for, e.g. `C:\\Users\\bob\\Documents\\Q4-budget.xlsx`. Required for `versions`.",
		},
		"sort_by_search": map[string]interface{}{
			"type":        "string",
			"description": "Sort field for `search` (default `path`).",
			"enum":        []string{"path", "last_modified", "file_size"},
		},
		"sort_by_versions": map[string]interface{}{
			"type":        "string",
			"description": "Sort field for `versions` (default `created_time`).",
			"enum":        []string{"created_time", "last_modified", "file_size"},
		},
		"snapshot_id": map[string]interface{}{
			"type":        "string",
			"description": "Snapshot ID to restore from. Required for `create_restore`.",
		},
		"device_id": map[string]interface{}{
			"type":        "string",
			"description": "Device that owns the snapshot. Required for `create_restore`.",
		},
		"passphrase": map[string]interface{}{
			"type":        "string",
			"description": "Agent's user-managed passphrase - required for `create_restore` only if the agent uses one. Secret: never repeat it back.",
			"writeOnly":   true,
		},
		"file_restore_id": map[string]interface{}{
			"type":        "string",
			"description": "Restore session ID. Required for `get_restore`, `delete_restore`, `browse`, `list_pushes`, `create_push`, `update_push`, `get_push_status`.",
		},
		"browse_path": map[string]interface{}{
			"type":        "string",
			"description": "Folder path inside the restore to browse, e.g. `/C:/Users`. Required for `browse`.",
		},
		"source_file_path": map[string]interface{}{
			"type": "string",
			"description": "Path of the file as it appears inside the mounted file restore (as returned by `browse`), NOT its path on the protected system. " +
				"The first component is the source volume id - the drive letter on Windows (`C`) or `root` for a Linux root mount - followed by forward-slash components, " +
				"e.g. `C/Users/Administrator/Documents/ImportantFile.docx` or `root/home/admin/important.txt`. Required for `create_push`.",
		},
		"restore_location": map[string]interface{}{
			"type": "string",
			"description": "Where `create_push` lands the file (default `recovery_folder`). `recovery_folder`: inside `destination_folder`, named with the snapshot time. " +
				"`in_place_append`: in the file's original folder, named with the snapshot time, so nothing is replaced. " +
				"`in_place_overwrite`: DESTRUCTIVE - permanently replaces the live file at its original path; only allowed in `full` tools mode and only after the user explicitly confirms. " +
				"Original-folder pushes fail for OS/application folders (e.g. C:\\Windows, C:\\Program Files, /etc, /usr) and the system drive root.",
			"enum": []string{"recovery_folder", "in_place_append", "in_place_overwrite"},
		},
		"destination_folder": map[string]interface{}{
			"type": "string",
			"description": "SlideRestore folder on the protected system - required for `create_push` when restore_location is `recovery_folder` (the default) and not allowed otherwise. " +
				"Windows: the root of a drive, e.g. `C:\\SlideRestore`; Linux: an absolute path under a mounted volume ending in `/SlideRestore`, e.g. `/SlideRestore` or `/data/SlideRestore`.",
		},
		"file_restore_push_id": map[string]interface{}{
			"type":        "string",
			"description": "Push operation ID. Required for `update_push` and `get_push_status`.",
		},
		"state": map[string]interface{}{
			"type":        "string",
			"description": "Push state. Only `canceled` is accepted. Required for `update_push`.",
			"enum":        []string{"canceled"},
		},
	}
	for k, v := range commonListProperties() {
		props[k] = v
	}

	return ToolInfo{
		Name: "slide_files",
		Description: "Slide MCP - find and restore files from Slide backups. " +
			"REACH FOR THIS whenever the user mentions a filename, a lost file, 'recover X', 'restore X', " +
			"'previous version', 'yesterday's copy', 'find Q4-budget on Bob's laptop', 'push it back to the server', " +
			"or any file-level recovery from a Slide-protected system. The headline 'I lost a file, can you get it back?' tool. " +
			"Operations: `search` (find a file across an agent's snapshots), `versions` (list snapshots that contain a path), " +
			"`list_restores`/`get_restore`/`create_restore`/`delete_restore` (manage restore sessions), `browse` (walk a restore), " +
			"`list_pushes`/`create_push`/`update_push`/`get_push_status` (push a file back to the protected system; `restore_location` picks a SlideRestore folder (default) or the original folder - `in_place_overwrite` is destructive and full-mode only). " +
			"Identifying the agent: pass `agent_id` OR `name_hint` (e.g. name_hint='bob' resolves Bob's laptop). " +
			"Example: {operation:'search', name_hint:'bob', search_term:'Q4-budget'} returns every snapshot containing 'Q4-budget' for Bob's laptop. " +
			"Typical recovery flow: `search` -> pick a path -> `versions` -> pick a snapshot -> `create_restore` -> `browse` -> `create_push`.",
		InputSchema: map[string]interface{}{
			"type":       "object",
			"properties": props,
			"required":   []string{"operation"},
			"allOf": []map[string]interface{}{
				{"if": ifOp("search"), "then": map[string]interface{}{
					"allOf": []map[string]interface{}{
						reqEither("agent_id", "name_hint"),
						req("search_term"),
					},
				}},
				{"if": ifOp("versions"), "then": map[string]interface{}{
					"allOf": []map[string]interface{}{
						reqEither("agent_id", "name_hint"),
						req("path"),
					},
				}},
				{"if": ifOp("get_restore"), "then": req("file_restore_id")},
				{"if": ifOp("create_restore"), "then": req("snapshot_id", "device_id")},
				{"if": ifOp("delete_restore"), "then": req("file_restore_id")},
				{"if": ifOp("browse"), "then": req("file_restore_id", "browse_path")},
				{"if": ifOp("list_pushes"), "then": req("file_restore_id")},
				{"if": ifOp("create_push"), "then": req("file_restore_id", "source_file_path")},
				// destination_folder is required unless restore_location selects
				// the original folder (the const check passes when it's absent).
				{"if": map[string]interface{}{
					"properties": map[string]interface{}{
						"operation":        map[string]interface{}{"const": "create_push"},
						"restore_location": map[string]interface{}{"const": "recovery_folder"},
					},
					"required": []string{"operation"},
				}, "then": req("destination_folder")},
				{"if": ifOp("update_push"), "then": req("file_restore_id", "file_restore_push_id", "state")},
				{"if": ifOp("get_push_status"), "then": req("file_restore_id", "file_restore_push_id")},
			},
		},
	}
}

// --- search & versions handlers ----------------------------------------

func handleFilesSearch(args map[string]interface{}) (string, error) {
	agentID, err := requireString(args, "agent_id")
	if err != nil {
		return "", err
	}
	searchTerm, err := requireString(args, "search_term")
	if err != nil {
		return "", err
	}
	limit, _ := optionalInt(args, "limit")
	offset, _ := optionalInt(args, "offset")
	sortBy, _ := optionalString(args, "sort_by_search")
	if sortBy == "" {
		// fall back to the cross-cutting `sort_by`
		sortBy, _ = optionalString(args, "sort_by")
	}
	var sortAscPtr *bool
	if v, ok := optionalBool(args, "sort_asc"); ok {
		sortAscPtr = &v
	}

	resp, err := searchAgentFiles(agentID, searchTerm, limit, offset, sortBy, sortAscPtr)
	if err != nil {
		return "", err
	}
	return formatList(resp.Data, resp.Pagination, args, formatSummary, func(f FileIndexSearch) map[string]interface{} {
		return map[string]interface{}{
			"path":          f.Path,
			"size":          f.Size,
			"modified_time": f.ModifiedTime,
		}
	})
}

func handleFilesVersions(args map[string]interface{}) (string, error) {
	agentID, err := requireString(args, "agent_id")
	if err != nil {
		return "", err
	}
	path, err := requireString(args, "path")
	if err != nil {
		return "", err
	}
	limit, _ := optionalInt(args, "limit")
	offset, _ := optionalInt(args, "offset")
	sortBy, _ := optionalString(args, "sort_by_versions")
	if sortBy == "" {
		sortBy, _ = optionalString(args, "sort_by")
	}
	var sortAscPtr *bool
	if v, ok := optionalBool(args, "sort_asc"); ok {
		sortAscPtr = &v
	}

	resp, err := listPathVersions(agentID, path, limit, offset, sortBy, sortAscPtr)
	if err != nil {
		return "", err
	}
	return formatList(resp.Data, resp.Pagination, args, formatSummary, func(v PathVersion) map[string]interface{} {
		return map[string]interface{}{
			"snapshot_id":   v.SnapshotID,
			"size":          v.Size,
			"modified_time": v.ModifiedTime,
		}
	})
}

// handleFilesBrowse forwards to browseFileRestore, mapping our `browse_path`
// arg onto the legacy `path` parameter so the slide_files tool stays
// internally consistent.
func handleFilesBrowse(args map[string]interface{}) (string, error) {
	if bp, ok := args["browse_path"].(string); ok {
		args["path"] = bp
	}
	return browseFileRestore(args)
}

func handleFilesGetPushStatus(args map[string]interface{}) (string, error) {
	fileRestoreID, err := requireString(args, "file_restore_id")
	if err != nil {
		return "", err
	}
	pushID, err := requireString(args, "file_restore_push_id")
	if err != nil {
		return "", err
	}
	endpoint := fmt.Sprintf("/v1/restore/file/%s/push/%s", fileRestoreID, pushID)
	body, err := makeAPIRequest("GET", endpoint, nil)
	if err != nil {
		return "", err
	}
	var p FileRestorePush
	if err := json.Unmarshal(body, &p); err != nil {
		return "", fmt.Errorf("failed to parse push status response: %w", err)
	}
	return formatSingle(p, args, formatCompact)
}
