package main

// JSON config-file editing for `slide-mcp-server setup`: Cursor
// (~/.cursor/mcp.json), Windsurf (~/.codeium/windsurf/mcp_config.json), and
// removal of entries from VS Code's and Claude Desktop's files.
//
// Rules, because these files belong to the user and often hold other MCP
// servers (and their secrets):
//   - Every other top-level key and every other server is preserved, in its
//     original order. Only the one named entry is added, replaced or removed.
//   - A file that is not plain JSON (comments, trailing commas) is never
//     rewritten; the caller tells the user what to add by hand.
//   - Before an existing file changes, a timestamped copy is written next to
//     it. Writes go to a temporary file in the same directory that is then
//     renamed over the original, so a crash never leaves half a file.
//   - Files are written with mode 0600: they now contain an API token.
//   - A symlinked config file (dotfile managers) is edited at its target, so
//     the link survives.

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"time"
)

// jsonObject is a JSON object that remembers its key order. Values are kept
// as raw JSON so entries this code does not understand round-trip intact.
type jsonObject struct {
	keys []string
	vals map[string]json.RawMessage
}

func newJSONObject() *jsonObject {
	return &jsonObject{vals: map[string]json.RawMessage{}}
}

// parseJSONObject parses data, which must be a single JSON object. Empty or
// whitespace-only input is an empty object (a freshly created file).
func parseJSONObject(data []byte) (*jsonObject, error) {
	obj := newJSONObject()
	if len(bytes.TrimSpace(data)) == 0 {
		return obj, nil
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	tok, err := dec.Token()
	if err != nil {
		return nil, err
	}
	if d, ok := tok.(json.Delim); !ok || d != '{' {
		return nil, errors.New("not a JSON object")
	}
	for dec.More() {
		keyTok, err := dec.Token()
		if err != nil {
			return nil, err
		}
		key, ok := keyTok.(string)
		if !ok {
			return nil, errors.New("invalid object key")
		}
		var raw json.RawMessage
		if err := dec.Decode(&raw); err != nil {
			return nil, err
		}
		obj.set(key, raw)
	}
	if _, err := dec.Token(); err != nil { // closing '}'
		return nil, err
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, errors.New("unexpected data after the JSON object")
	}
	return obj, nil
}

func (o *jsonObject) get(key string) (json.RawMessage, bool) {
	v, ok := o.vals[key]
	return v, ok
}

// set replaces key in place, or appends it when new.
func (o *jsonObject) set(key string, val json.RawMessage) {
	if _, ok := o.vals[key]; !ok {
		o.keys = append(o.keys, key)
	}
	o.vals[key] = val
}

func (o *jsonObject) remove(key string) bool {
	if _, ok := o.vals[key]; !ok {
		return false
	}
	delete(o.vals, key)
	for i, k := range o.keys {
		if k == key {
			o.keys = append(o.keys[:i], o.keys[i+1:]...)
			break
		}
	}
	return true
}

// compact renders the object on one line, keys in order.
func (o *jsonObject) compact() ([]byte, error) {
	var buf bytes.Buffer
	buf.WriteByte('{')
	for i, k := range o.keys {
		if i > 0 {
			buf.WriteByte(',')
		}
		kb, err := json.Marshal(k)
		if err != nil {
			return nil, err
		}
		buf.Write(kb)
		buf.WriteByte(':')
		buf.Write(o.vals[k])
	}
	buf.WriteByte('}')
	return buf.Bytes(), nil
}

// indented renders the object as 2-space indented JSON with a trailing
// newline.
func (o *jsonObject) indented() ([]byte, error) {
	c, err := o.compact()
	if err != nil {
		return nil, err
	}
	var out bytes.Buffer
	if err := json.Indent(&out, c, "", "  "); err != nil {
		return nil, err
	}
	out.WriteByte('\n')
	return out.Bytes(), nil
}

// errConfigNotJSON marks a config file this code refuses to rewrite.
var errConfigNotJSON = errors.New("not plain JSON")

// jsonEditResult says what an edit did (or, in a dry run, would do).
type jsonEditResult struct {
	Path    string // the file actually edited (symlinks resolved)
	Changed bool   // false: the file already had exactly this entry / had no entry to remove
	Created bool   // the file did not exist before
	Backup  string // timestamped copy of the previous file, "" when none was needed
}

// upsertJSONServer sets <container>.<name> = entry in the JSON file at path,
// creating the file (and its directory) when missing.
func upsertJSONServer(path, container, name string, entry interface{}, dryRun bool, now time.Time) (jsonEditResult, error) {
	entryJSON, err := json.Marshal(entry)
	if err != nil {
		return jsonEditResult{}, err
	}
	return editJSONServers(path, container, dryRun, now, func(servers *jsonObject) bool {
		if old, ok := servers.get(name); ok && jsonEqual(old, entryJSON) {
			return false
		}
		servers.set(name, entryJSON)
		return true
	})
}

// removeJSONServer deletes <container>.<name> from the JSON file at path. A
// missing file or entry is not an error (Changed=false).
func removeJSONServer(path, container, name string, dryRun bool, now time.Time) (jsonEditResult, error) {
	if _, err := os.Stat(path); errors.Is(err, fs.ErrNotExist) {
		return jsonEditResult{Path: path}, nil
	}
	return editJSONServers(path, container, dryRun, now, func(servers *jsonObject) bool {
		return servers.remove(name)
	})
}

// hasJSONServer reports whether the JSON file at path has <container>.<name>.
// Unreadable or non-JSON files report false.
func hasJSONServer(path, container, name string) bool {
	data, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	obj, err := parseJSONObject(data)
	if err != nil {
		return false
	}
	raw, ok := obj.get(container)
	if !ok {
		return false
	}
	servers, err := parseJSONObject(raw)
	if err != nil {
		return false
	}
	_, ok = servers.get(name)
	return ok
}

// editJSONServers loads path, applies mutate to its <container> object and
// writes the result back (backup first) when mutate reports a change.
func editJSONServers(path, container string, dryRun bool, now time.Time, mutate func(*jsonObject) bool) (jsonEditResult, error) {
	target := path
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		target = resolved
	}
	res := jsonEditResult{Path: target}

	data, err := os.ReadFile(target)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		res.Created = true
	case err != nil:
		return res, err
	}

	root, err := parseJSONObject(data)
	if err != nil {
		return res, fmt.Errorf("%w: %v", errConfigNotJSON, err)
	}
	servers := newJSONObject()
	if raw, ok := root.get(container); ok && string(bytes.TrimSpace(raw)) != "null" {
		servers, err = parseJSONObject(raw)
		if err != nil {
			return res, fmt.Errorf("%w: %q is not a JSON object", errConfigNotJSON, container)
		}
	}
	if !mutate(servers) {
		return res, nil
	}
	res.Changed = true
	serversJSON, err := servers.compact()
	if err != nil {
		return res, err
	}
	root.set(container, serversJSON)
	out, err := root.indented()
	if err != nil {
		return res, err
	}

	if !res.Created {
		res.Backup = backupPath(target, now)
	}
	if dryRun {
		return res, nil
	}
	if res.Created {
		if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
			return res, err
		}
	} else {
		if err := writeNewFile(res.Backup, data, 0o600); err != nil {
			return res, fmt.Errorf("save backup: %w", err)
		}
	}
	// The file now holds a token: it is always written 0600, whatever its
	// mode was before.
	if err := writeFileAtomic(target, out); err != nil {
		return res, err
	}
	return res, nil
}

// backupPath is <file>.slide-backup-YYYYMMDD-HHMMSS, with a numeric suffix
// if that name is already taken (two runs in the same second).
func backupPath(target string, now time.Time) string {
	base := target + ".slide-backup-" + now.Format("20060102-150405")
	candidate := base
	for i := 2; ; i++ {
		if _, err := os.Lstat(candidate); errors.Is(err, fs.ErrNotExist) {
			return candidate
		}
		candidate = fmt.Sprintf("%s-%d", base, i)
	}
}

// writeNewFile writes data to a file that must not already exist.
func writeNewFile(path string, data []byte, perm fs.FileMode) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, perm)
	if err != nil {
		return err
	}
	if _, err := f.Write(data); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

// writeFileAtomic replaces path with data via a temp file + rename in the
// same directory. os.CreateTemp creates the file with mode 0600.
func writeFileAtomic(path string, data []byte) error {
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, "."+filepath.Base(path)+".tmp-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	cleanup := func() { _ = os.Remove(tmpName) }
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		cleanup()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		cleanup()
		return err
	}
	if err := tmp.Close(); err != nil {
		cleanup()
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		cleanup()
		return err
	}
	return nil
}

// jsonEqual compares two JSON documents structurally.
func jsonEqual(a, b []byte) bool {
	var va, vb interface{}
	if json.Unmarshal(a, &va) != nil || json.Unmarshal(b, &vb) != nil {
		return false
	}
	return reflect.DeepEqual(va, vb)
}
