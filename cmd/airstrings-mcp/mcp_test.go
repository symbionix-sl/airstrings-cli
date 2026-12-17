package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/symbionix-sl/airstrings-cli/internal/workspace"
)

func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "airstrings-xdg")
	if err != nil {
		panic(err)
	}
	for _, e := range os.Environ() {
		if k, _, _ := strings.Cut(e, "="); strings.HasPrefix(k, "AIRSTRINGS_") {
			os.Unsetenv(k)
		}
	}
	os.Setenv("XDG_CONFIG_HOME", dir)
	os.Setenv("AIRSTRINGS_NO_BROWSER", "1")
	code := m.Run()
	os.RemoveAll(dir)
	os.Exit(code)
}

// mcpExchange sends a JSON-RPC request to the MCP server and returns the response.
func mcpExchange(t *testing.T, server *MCPServer, method string, id int, params any) *JSONRPCResponse {
	t.Helper()

	reqBody := map[string]any{
		"jsonrpc": "2.0",
		"id":      id,
		"method":  method,
	}
	if params != nil {
		raw, _ := json.Marshal(params)
		reqBody["params"] = json.RawMessage(raw)
	}

	line, _ := json.Marshal(reqBody)
	line = append(line, '\n')

	var out bytes.Buffer
	in := bytes.NewReader(line)

	scanner := bufio.NewScanner(in)
	buf := make([]byte, 1024*1024)
	scanner.Buffer(buf, len(buf))
	encoder := json.NewEncoder(&out)

	for scanner.Scan() {
		b := scanner.Bytes()
		if len(b) == 0 {
			continue
		}
		var req JSONRPCRequest
		json.Unmarshal(b, &req)
		resp := server.handle(req)
		if resp != nil {
			encoder.Encode(resp)
		}
	}

	var resp JSONRPCResponse
	if err := json.Unmarshal(out.Bytes(), &resp); err != nil {
		t.Fatalf("decode response: %v\nraw: %s", err, out.String())
	}
	return &resp
}

func TestMCP_Initialize(t *testing.T) {
	server := &MCPServer{}
	resp := mcpExchange(t, server, "initialize", 1, map[string]any{
		"protocolVersion": "2024-11-05",
		"capabilities":    map[string]any{},
		"clientInfo":      map[string]any{"name": "test", "version": "1.0"},
	})

	if resp.Error != nil {
		t.Fatalf("unexpected error: %+v", resp.Error)
	}

	result, _ := json.Marshal(resp.Result)
	var initResult InitializeResult
	json.Unmarshal(result, &initResult)

	if initResult.ProtocolVersion != "2024-11-05" {
		t.Errorf("expected protocol version 2024-11-05, got %q", initResult.ProtocolVersion)
	}
	if initResult.ServerInfo.Name != "airstrings-mcp" {
		t.Errorf("expected server name 'airstrings-mcp', got %q", initResult.ServerInfo.Name)
	}
	if initResult.Capabilities.Tools == nil {
		t.Error("expected tools capability to be present")
	}
}

func TestMCP_ToolsList(t *testing.T) {
	server := &MCPServer{}
	resp := mcpExchange(t, server, "tools/list", 2, map[string]any{})

	if resp.Error != nil {
		t.Fatalf("unexpected error: %+v", resp.Error)
	}

	result, _ := json.Marshal(resp.Result)
	var toolsList ToolsListResult
	json.Unmarshal(result, &toolsList)

	expectedTools := map[string]bool{
		"airstrings_init":             false,
		"airstrings_login":            false,
		"airstrings_strings_set":      false,
		"airstrings_strings_rm":       false,
		"airstrings_strings_ls":       false,
		"airstrings_push":             false,
		"airstrings_pull":             false,
		"airstrings_publish":          false,
		"airstrings_promote_preview":  false,
		"airstrings_releases":         false,
		"airstrings_rollback_preview": false,
		"airstrings_rollback":         false,
		"airstrings_sdk_config":       false,
		"airstrings_status":           false,
		"airstrings_env_list":         false,
		"airstrings_variant_set":      false,
		"airstrings_variant_status":   false,
		"airstrings_variant_start":    false,
		"airstrings_variant_stop":     false,
		"airstrings_variant_promote":  false,
	}

	for _, tool := range toolsList.Tools {
		if _, ok := expectedTools[tool.Name]; ok {
			expectedTools[tool.Name] = true
		}
		if tool.Description == "" {
			t.Errorf("tool %q has empty description", tool.Name)
		}
		if tool.InputSchema.Type != "object" {
			t.Errorf("tool %q has wrong schema type: %q", tool.Name, tool.InputSchema.Type)
		}
		if strings.Contains(tool.Description, "deprecated") {
			t.Errorf("tool %q unexpectedly marked deprecated: %q", tool.Name, tool.Description)
		}
		if tool.Name == "airstrings_strings_set" || tool.Name == "airstrings_strings_rm" {
			prop, ok := tool.InputSchema.Properties["push"]
			if !ok {
				t.Errorf("tool %q missing push property", tool.Name)
			} else if prop.Type != "boolean" {
				t.Errorf("tool %q push property has type %q, want boolean", tool.Name, prop.Type)
			}
		}
	}

	for name, found := range expectedTools {
		if !found {
			t.Errorf("expected tool %q not found in tools/list", name)
		}
	}
}

func TestMCP_ToolCall_StringsSet(t *testing.T) {
	// Set up a workspace so strings_set has somewhere to write
	dir := t.TempDir()
	wsDir := filepath.Join(dir, ".airstrings")
	workspace.Init(dir, workspace.WorkspaceConfig{
		ProjectID: "p", ActiveEnv: "e",
	})

	// Change to workspace dir so Find() works
	origDir, _ := os.Getwd()
	os.Chdir(dir)
	defer os.Chdir(origDir)

	server := &MCPServer{}
	resp := mcpExchange(t, server, "tools/call", 3, map[string]any{
		"name": "airstrings_strings_set",
		"arguments": map[string]any{
			"key":    "greeting",
			"values": `{"en": "Hello", "it": "Ciao"}`,
			"format": "text",
		},
	})

	if resp.Error != nil {
		t.Fatalf("unexpected error: %+v", resp.Error)
	}

	// Parse the tool result
	resultJSON, _ := json.Marshal(resp.Result)
	var toolResult CallToolResult
	json.Unmarshal(resultJSON, &toolResult)

	if toolResult.IsError {
		t.Fatalf("tool returned error: %s", toolResult.Content[0].Text)
	}

	// Verify the CSV was written
	rows, err := workspace.ReadCSV(workspace.CSVPath(wsDir, ""))
	if err != nil {
		t.Fatalf("read CSV: %v", err)
	}
	if len(rows) != 2 {
		t.Errorf("expected 2 rows, got %d", len(rows))
	}

	vals := make(map[string]string)
	for _, r := range rows {
		vals[r.Locale] = r.Value
	}
	if vals["en"] != "Hello" {
		t.Errorf("expected 'Hello', got %q", vals["en"])
	}
	if vals["it"] != "Ciao" {
		t.Errorf("expected 'Ciao', got %q", vals["it"])
	}
}

func TestMCP_ToolCall_StringsSetWithSection(t *testing.T) {
	dir := t.TempDir()
	wsDir := filepath.Join(dir, ".airstrings")
	workspace.Init(dir, workspace.WorkspaceConfig{
		ProjectID: "p", ActiveEnv: "e",
	})

	origDir, _ := os.Getwd()
	os.Chdir(dir)
	defer os.Chdir(origDir)

	server := &MCPServer{}
	resp := mcpExchange(t, server, "tools/call", 4, map[string]any{
		"name": "airstrings_strings_set",
		"arguments": map[string]any{
			"key":     "home.title",
			"values":  `{"en": "Home", "de": "Startseite"}`,
			"format":  "text",
			"section": "home",
		},
	})

	resultJSON, _ := json.Marshal(resp.Result)
	var toolResult CallToolResult
	json.Unmarshal(resultJSON, &toolResult)

	if toolResult.IsError {
		t.Fatalf("tool returned error: %s", toolResult.Content[0].Text)
	}

	// Verify section CSV was created
	rows, err := workspace.ReadCSV(workspace.CSVPath(wsDir, "home"))
	if err != nil {
		t.Fatalf("read CSV: %v", err)
	}
	if len(rows) != 2 {
		t.Errorf("expected 2 rows, got %d", len(rows))
	}
}

func TestMCP_ToolCall_StringsRm(t *testing.T) {
	dir := t.TempDir()
	wsDir := filepath.Join(dir, ".airstrings")
	workspace.Init(dir, workspace.WorkspaceConfig{
		ProjectID: "p", ActiveEnv: "e",
	})

	// Pre-populate
	workspace.SetRows(workspace.CSVPath(wsDir, ""), "greeting", map[string]string{
		"en": "Hello", "it": "Ciao",
	}, "text")

	origDir, _ := os.Getwd()
	os.Chdir(dir)
	defer os.Chdir(origDir)

	server := &MCPServer{}

	// Remove single locale
	resp := mcpExchange(t, server, "tools/call", 5, map[string]any{
		"name": "airstrings_strings_rm",
		"arguments": map[string]any{
			"key":    "greeting",
			"locale": "it",
		},
	})

	resultJSON, _ := json.Marshal(resp.Result)
	var toolResult CallToolResult
	json.Unmarshal(resultJSON, &toolResult)

	if toolResult.IsError {
		t.Fatalf("tool returned error: %s", toolResult.Content[0].Text)
	}

	rows, _ := workspace.ReadCSV(workspace.CSVPath(wsDir, ""))
	if len(rows) != 1 {
		t.Errorf("expected 1 row after rm, got %d", len(rows))
	}
	if rows[0].Locale != "en" {
		t.Errorf("expected 'en' remaining, got %q", rows[0].Locale)
	}
}

func TestMCP_ToolCall_StringsLs(t *testing.T) {
	dir := t.TempDir()
	wsDir := filepath.Join(dir, ".airstrings")
	workspace.Init(dir, workspace.WorkspaceConfig{
		ProjectID: "p", ActiveEnv: "e",
	})

	// Add some strings
	workspace.SetRows(workspace.CSVPath(wsDir, ""), "greeting", map[string]string{"en": "Hello"}, "text")
	workspace.SetRows(workspace.CSVPath(wsDir, "home"), "title", map[string]string{"en": "Home"}, "text")

	origDir, _ := os.Getwd()
	os.Chdir(dir)
	defer os.Chdir(origDir)

	server := &MCPServer{}
	resp := mcpExchange(t, server, "tools/call", 6, map[string]any{
		"name":      "airstrings_strings_ls",
		"arguments": map[string]any{},
	})

	resultJSON, _ := json.Marshal(resp.Result)
	var toolResult CallToolResult
	json.Unmarshal(resultJSON, &toolResult)

	if toolResult.IsError {
		t.Fatalf("tool returned error: %s", toolResult.Content[0].Text)
	}

	// Parse the JSON array from the result text
	var entries []struct {
		Section string `json:"section"`
		Key     string `json:"key"`
		Locale  string `json:"locale"`
		Value   string `json:"value"`
		Format  string `json:"format"`
	}
	if err := json.Unmarshal([]byte(toolResult.Content[0].Text), &entries); err != nil {
		t.Fatalf("parse ls result: %v\nraw: %s", err, toolResult.Content[0].Text)
	}

	if len(entries) != 2 {
		t.Errorf("expected 2 entries, got %d", len(entries))
	}
}

func TestMCP_ToolCall_UnknownTool(t *testing.T) {
	server := &MCPServer{}
	resp := mcpExchange(t, server, "tools/call", 7, map[string]any{
		"name":      "nonexistent_tool",
		"arguments": map[string]any{},
	})

	if resp.Error != nil {
		t.Fatalf("unexpected JSON-RPC error: %+v", resp.Error)
	}

	// Should return a tool result with isError=true
	resultJSON, _ := json.Marshal(resp.Result)
	var toolResult CallToolResult
	json.Unmarshal(resultJSON, &toolResult)

	if !toolResult.IsError {
		t.Error("expected isError=true for unknown tool")
	}
}

func TestMCP_UnknownMethod(t *testing.T) {
	server := &MCPServer{}
	resp := mcpExchange(t, server, "nonexistent/method", 8, nil)

	if resp.Error == nil {
		t.Fatal("expected JSON-RPC error for unknown method")
	}
	if resp.Error.Code != -32601 {
		t.Errorf("expected error code -32601, got %d", resp.Error.Code)
	}
}

func TestMCP_ToolCall_StringsSetMissingKey(t *testing.T) {
	dir := t.TempDir()
	workspace.Init(dir, workspace.WorkspaceConfig{
		ProjectID: "p", ActiveEnv: "e",
	})

	origDir, _ := os.Getwd()
	os.Chdir(dir)
	defer os.Chdir(origDir)

	server := &MCPServer{}
	resp := mcpExchange(t, server, "tools/call", 9, map[string]any{
		"name": "airstrings_strings_set",
		"arguments": map[string]any{
			"values": `{"en": "Hello"}`,
		},
	})

	resultJSON, _ := json.Marshal(resp.Result)
	var toolResult CallToolResult
	json.Unmarshal(resultJSON, &toolResult)

	if !toolResult.IsError {
		t.Error("expected isError=true when key is missing")
	}
}

func TestMCP_ToolCall_StringsSetInvalidJSON(t *testing.T) {
	dir := t.TempDir()
	workspace.Init(dir, workspace.WorkspaceConfig{
		ProjectID: "p", ActiveEnv: "e",
	})

	origDir, _ := os.Getwd()
	os.Chdir(dir)
	defer os.Chdir(origDir)

	server := &MCPServer{}
	resp := mcpExchange(t, server, "tools/call", 10, map[string]any{
		"name": "airstrings_strings_set",
		"arguments": map[string]any{
			"key":    "test",
			"values": "not valid json",
		},
	})

	resultJSON, _ := json.Marshal(resp.Result)
	var toolResult CallToolResult
	json.Unmarshal(resultJSON, &toolResult)

	if !toolResult.IsError {
		t.Error("expected isError=true for invalid values JSON")
	}
}

func TestMCP_ToolCall_StringsSetFormatRequired(t *testing.T) {
	dir := t.TempDir()
	workspace.Init(dir, workspace.WorkspaceConfig{
		ProjectID: "p", ActiveEnv: "e",
	})

	origDir, _ := os.Getwd()
	os.Chdir(dir)
	defer os.Chdir(origDir)

	cases := map[string]map[string]any{
		"missing format": {"key": "greeting", "values": `{"en": "Hello"}`},
		"invalid format": {"key": "greeting", "values": `{"en": "Hello"}`, "format": "xml"},
	}

	server := &MCPServer{}
	for name, args := range cases {
		t.Run(name, func(t *testing.T) {
			result := callTool(t, server, 11, "airstrings_strings_set", args)
			if !result.IsError {
				t.Errorf("expected isError=true for %s", name)
			}
		})
	}
}

func TestMCP_ToolCall_StringsSetTextBracesWarning(t *testing.T) {
	dir := t.TempDir()
	workspace.Init(dir, workspace.WorkspaceConfig{
		ProjectID: "p", ActiveEnv: "e",
	})

	origDir, _ := os.Getwd()
	os.Chdir(dir)
	defer os.Chdir(origDir)

	server := &MCPServer{}
	result := callTool(t, server, 12, "airstrings_strings_set", map[string]any{
		"key":    "greeting",
		"values": `{"en": "Hi {name}"}`,
		"format": "text",
	})
	if result.IsError {
		t.Fatalf("expected non-error result, got: %s", result.Content[0].Text)
	}

	var out struct {
		Warning string `json:"warning"`
	}
	json.Unmarshal([]byte(result.Content[0].Text), &out)
	if !strings.Contains(out.Warning, "icu") {
		t.Errorf("expected warning suggesting icu, got %q", out.Warning)
	}

	clean := callTool(t, server, 13, "airstrings_strings_set", map[string]any{
		"key":    "plain",
		"values": `{"en": "Hello"}`,
		"format": "text",
	})
	var cleanOut struct {
		Warning string `json:"warning"`
	}
	json.Unmarshal([]byte(clean.Content[0].Text), &cleanOut)
	if cleanOut.Warning != "" {
		t.Errorf("expected no warning for clean text, got %q", cleanOut.Warning)
	}
}

func TestMCP_FullWorkflow(t *testing.T) {
	// This test simulates how an AI assistant would use the MCP server:
	// 1. initialize
	// 2. strings_set multiple strings
	// 3. strings_ls to verify
	// 4. strings_rm one locale
	// 5. strings_ls again

	dir := t.TempDir()
	wsDir := filepath.Join(dir, ".airstrings")
	workspace.Init(dir, workspace.WorkspaceConfig{
		ProjectID: "p", ActiveEnv: "e",
	})

	origDir, _ := os.Getwd()
	os.Chdir(dir)
	defer os.Chdir(origDir)

	server := &MCPServer{}

	// Step 1: Initialize
	resp := mcpExchange(t, server, "initialize", 1, map[string]any{
		"protocolVersion": "2024-11-05",
		"capabilities":    map[string]any{},
		"clientInfo":      map[string]any{"name": "claude", "version": "1.0"},
	})
	if resp.Error != nil {
		t.Fatalf("initialize error: %+v", resp.Error)
	}

	// Step 2: Set strings in different sections
	for _, tc := range []struct {
		key     string
		values  string
		section string
		format  string
	}{
		{"home.welcome", `{"en": "Welcome", "it": "Benvenuto", "de": "Willkommen"}`, "home", "text"},
		{"home.subtitle", `{"en": "Your dashboard", "it": "La tua dashboard"}`, "home", "text"},
		{"login.email", `{"en": "Email address", "it": "Indirizzo email"}`, "login", "text"},
		{"login.password", `{"en": "Password", "it": "Password"}`, "login", "text"},
		{"greeting", `{"en": "Hello {name}!", "it": "Ciao {name}!"}`, "", "icu"},
	} {
		args := map[string]any{
			"key":    tc.key,
			"values": tc.values,
			"format": tc.format,
		}
		if tc.section != "" {
			args["section"] = tc.section
		}
		resp := mcpExchange(t, server, "tools/call", 2, map[string]any{
			"name":      "airstrings_strings_set",
			"arguments": args,
		})
		resultJSON, _ := json.Marshal(resp.Result)
		var result CallToolResult
		json.Unmarshal(resultJSON, &result)
		if result.IsError {
			t.Fatalf("set %s error: %s", tc.key, result.Content[0].Text)
		}
	}

	// Step 3: List all strings
	resp = mcpExchange(t, server, "tools/call", 3, map[string]any{
		"name":      "airstrings_strings_ls",
		"arguments": map[string]any{},
	})
	resultJSON, _ := json.Marshal(resp.Result)
	var lsResult CallToolResult
	json.Unmarshal(resultJSON, &lsResult)

	var entries []struct {
		Key    string `json:"key"`
		Locale string `json:"locale"`
	}
	json.Unmarshal([]byte(lsResult.Content[0].Text), &entries)

	// home: 2 keys × (3+2) = 5 locale rows, login: 2 keys × 2 = 4, flat: 1 key × 2 = 2 → total 11
	if len(entries) != 11 {
		t.Errorf("expected 11 entries, got %d", len(entries))
	}

	// Step 4: Remove Italian from home.welcome
	resp = mcpExchange(t, server, "tools/call", 4, map[string]any{
		"name": "airstrings_strings_rm",
		"arguments": map[string]any{
			"key":     "home.welcome",
			"locale":  "it",
			"section": "home",
		},
	})
	resultJSON, _ = json.Marshal(resp.Result)
	var rmResult CallToolResult
	json.Unmarshal(resultJSON, &rmResult)
	if rmResult.IsError {
		t.Fatalf("rm error: %s", rmResult.Content[0].Text)
	}

	// Step 5: Verify home section now has 4 rows (was 5, removed 1)
	resp = mcpExchange(t, server, "tools/call", 5, map[string]any{
		"name": "airstrings_strings_ls",
		"arguments": map[string]any{
			"section": "home",
		},
	})
	resultJSON, _ = json.Marshal(resp.Result)
	var lsResult2 CallToolResult
	json.Unmarshal(resultJSON, &lsResult2)

	var homeEntries []struct{ Key string }
	json.Unmarshal([]byte(lsResult2.Content[0].Text), &homeEntries)
	if len(homeEntries) != 4 {
		t.Errorf("expected 4 home entries after rm, got %d", len(homeEntries))
	}

	// Verify files on disk
	homeRows, _ := workspace.ReadCSV(workspace.CSVPath(wsDir, "home"))
	loginRows, _ := workspace.ReadCSV(workspace.CSVPath(wsDir, "login"))
	flatRows, _ := workspace.ReadCSV(workspace.CSVPath(wsDir, ""))

	if len(homeRows) != 4 {
		t.Errorf("expected 4 home CSV rows, got %d", len(homeRows))
	}
	if len(loginRows) != 4 {
		t.Errorf("expected 4 login CSV rows, got %d", len(loginRows))
	}
	if len(flatRows) != 2 {
		t.Errorf("expected 2 flat CSV rows, got %d", len(flatRows))
	}

	// Verify ICU format preserved for the flat greeting
	for _, r := range flatRows {
		if r.Key == "greeting" && r.Format != "icu" {
			t.Errorf("expected icu format for greeting, got %q", r.Format)
		}
	}
}

func callTool(t *testing.T, server *MCPServer, id int, name string, args map[string]any) *CallToolResult {
	t.Helper()
	resp := mcpExchange(t, server, "tools/call", id, map[string]any{
		"name":      name,
		"arguments": args,
	})
	if resp.Error != nil {
		t.Fatalf("unexpected JSON-RPC error: %+v", resp.Error)
	}
	resultJSON, _ := json.Marshal(resp.Result)
	var result CallToolResult
	json.Unmarshal(resultJSON, &result)
	return &result
}

func recordingServer(t *testing.T) (*httptest.Server, func() []string) {
	t.Helper()
	var mu sync.Mutex
	var requests []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		requests = append(requests, r.Method+" "+r.URL.Path)
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{}`))
	}))
	t.Cleanup(srv.Close)
	return srv, func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), requests...)
	}
}

func setupPushWorkspace(t *testing.T, baseURL string) string {
	t.Helper()
	dir := t.TempDir()
	workspace.Init(dir, workspace.WorkspaceConfig{
		ProjectID: "p",
		ActiveEnv: "e",
		Credentials: []workspace.Credential{
			{APIKey: "k", BaseURL: baseURL, EnvID: "e", EnvName: "test"},
		},
	})
	origDir, _ := os.Getwd()
	os.Chdir(dir)
	t.Cleanup(func() { os.Chdir(origDir) })
	return filepath.Join(dir, ".airstrings")
}

func TestMCP_ToolCall_StringsSetPush(t *testing.T) {
	srv, recorded := recordingServer(t)
	wsDir := setupPushWorkspace(t, srv.URL)

	server := &MCPServer{}
	result := callTool(t, server, 14, "airstrings_strings_set", map[string]any{
		"key":    "greeting",
		"values": `{"en": "Hello"}`,
		"format": "text",
		"push":   true,
	})
	if result.IsError {
		t.Fatalf("tool returned error: %s", result.Content[0].Text)
	}

	rows, err := workspace.ReadCSV(workspace.CSVPath(wsDir, ""))
	if err != nil {
		t.Fatalf("read CSV: %v", err)
	}
	if len(rows) != 1 {
		t.Errorf("expected 1 row, got %d", len(rows))
	}

	requests := recorded()
	if len(requests) != 1 || requests[0] != "PUT /v1/projects/p/environments/e/strings/greeting" {
		t.Errorf("unexpected requests: %v", requests)
	}

	var out struct {
		Pushed bool `json:"pushed"`
	}
	json.Unmarshal([]byte(result.Content[0].Text), &out)
	if !out.Pushed {
		t.Error("expected pushed=true in result")
	}
}

func TestMCP_ToolCall_StringsRmPush(t *testing.T) {
	srv, recorded := recordingServer(t)
	wsDir := setupPushWorkspace(t, srv.URL)
	workspace.SetRows(workspace.CSVPath(wsDir, ""), "greeting", map[string]string{"en": "Hello"}, "text")

	server := &MCPServer{}
	result := callTool(t, server, 15, "airstrings_strings_rm", map[string]any{
		"key":  "greeting",
		"push": true,
	})
	if result.IsError {
		t.Fatalf("tool returned error: %s", result.Content[0].Text)
	}

	requests := recorded()
	if len(requests) != 1 || requests[0] != "DELETE /v1/projects/p/environments/e/strings/greeting" {
		t.Errorf("unexpected requests: %v", requests)
	}
	if !strings.Contains(result.Content[0].Text, "(pushed)") {
		t.Errorf("expected pushed marker in result, got %q", result.Content[0].Text)
	}
}

func TestMCP_ToolCall_NoPushNoNetwork(t *testing.T) {
	srv, recorded := recordingServer(t)
	setupPushWorkspace(t, srv.URL)

	server := &MCPServer{}
	result := callTool(t, server, 16, "airstrings_strings_set", map[string]any{
		"key":    "greeting",
		"values": `{"en": "Hello"}`,
		"format": "text",
	})
	if result.IsError {
		t.Fatalf("set error: %s", result.Content[0].Text)
	}

	result = callTool(t, server, 17, "airstrings_strings_rm", map[string]any{
		"key":  "greeting",
		"push": false,
	})
	if result.IsError {
		t.Fatalf("rm error: %s", result.Content[0].Text)
	}

	if requests := recorded(); len(requests) != 0 {
		t.Errorf("expected no API requests, got %v", requests)
	}
}

func TestMCP_ToolCall_PushWithoutCredentials(t *testing.T) {
	dir := t.TempDir()
	workspace.Init(dir, workspace.WorkspaceConfig{
		ProjectID: "p", ActiveEnv: "e",
	})

	origDir, _ := os.Getwd()
	os.Chdir(dir)
	defer os.Chdir(origDir)

	server := &MCPServer{}
	result := callTool(t, server, 18, "airstrings_strings_set", map[string]any{
		"key":    "greeting",
		"values": `{"en": "Hello"}`,
		"format": "text",
		"push":   true,
	})
	if !result.IsError {
		t.Fatal("expected isError=true when push has no credentials")
	}

	resp := mcpExchange(t, server, "tools/list", 19, map[string]any{})
	if resp.Error != nil {
		t.Fatalf("server stopped responding after failed push: %+v", resp.Error)
	}
}

func TestMCP_ToolCall_Variants_HappyPath(t *testing.T) {
	srv, recorded := recordingServer(t)
	setupPushWorkspace(t, srv.URL)

	server := &MCPServer{}

	cases := []struct {
		name string
		tool string
		args map[string]any
		want string
	}{
		{
			name: "variant_set",
			tool: "airstrings_variant_set",
			args: map[string]any{
				"key":        "greeting",
				"allocation": map[string]any{"control": 50, "treatment": 50},
				"variants": map[string]any{
					"control":   map[string]any{"en": "Hello"},
					"treatment": map[string]any{"en": "Hi"},
				},
			},
			want: "PUT /v1/projects/p/environments/e/strings/greeting/experiment",
		},
		{
			name: "variant_status",
			tool: "airstrings_variant_status",
			args: map[string]any{"key": "greeting"},
			want: "GET /v1/projects/p/environments/e/strings/greeting/experiment",
		},
		{
			name: "variant_start",
			tool: "airstrings_variant_start",
			args: map[string]any{"key": "greeting"},
			want: "POST /v1/projects/p/environments/e/strings/greeting/experiment/start",
		},
		{
			name: "variant_stop",
			tool: "airstrings_variant_stop",
			args: map[string]any{"key": "greeting"},
			want: "POST /v1/projects/p/environments/e/strings/greeting/experiment/stop",
		},
		{
			name: "variant_promote",
			tool: "airstrings_variant_promote",
			args: map[string]any{"key": "greeting", "variant": "treatment"},
			want: "POST /v1/projects/p/environments/e/strings/greeting/experiment/promote",
		},
	}

	for i, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			result := callTool(t, server, 20+i, tc.tool, tc.args)
			if result.IsError {
				t.Fatalf("tool returned error: %s", result.Content[0].Text)
			}
		})
	}

	got := make(map[string]bool)
	for _, r := range recorded() {
		got[r] = true
	}
	for _, tc := range cases {
		if !got[tc.want] {
			t.Errorf("expected request %q not recorded; got %v", tc.want, got)
		}
	}
}

func TestMCP_ToolCall_Variants_MissingKey(t *testing.T) {
	dir := t.TempDir()
	workspace.Init(dir, workspace.WorkspaceConfig{ProjectID: "p", ActiveEnv: "e"})

	origDir, _ := os.Getwd()
	os.Chdir(dir)
	defer os.Chdir(origDir)

	server := &MCPServer{}
	tools := []string{
		"airstrings_variant_set",
		"airstrings_variant_status",
		"airstrings_variant_start",
		"airstrings_variant_stop",
		"airstrings_variant_promote",
	}
	for i, tool := range tools {
		t.Run(tool, func(t *testing.T) {
			result := callTool(t, server, 30+i, tool, map[string]any{})
			if !result.IsError {
				t.Errorf("expected isError=true when key is missing for %s", tool)
			}
		})
	}
}

func TestMCP_ToolCall_Variant_Forbidden(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusForbidden)
		w.Write([]byte(`{"error":{"code":"sealed_environment","message":"production is protected"}}`))
	}))
	defer srv.Close()

	setupPushWorkspace(t, srv.URL)

	server := &MCPServer{}
	result := callTool(t, server, 40, "airstrings_variant_start", map[string]any{"key": "greeting"})
	if !result.IsError {
		t.Fatalf("expected isError=true on API 403, got: %s", result.Content[0].Text)
	}
	if !strings.Contains(result.Content[0].Text, "403") {
		t.Errorf("expected 403 in error text, got %q", result.Content[0].Text)
	}
}

func TestMCP_ToolCall_SDKConfigFromStagingKey(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/projects/proj_test/sdk-config" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Write([]byte(`{"org_id":"org_test","project_id":"proj_test","environments":[` +
			`{"id":"env_prod","name":"production","is_default":true,"is_sealed":true,"public_keys":[{"key_id":"UFJPRA==","public_key":"UFJPRA=="}]},` +
			`{"id":"env_staging","name":"staging","is_default":false,"is_sealed":false,"public_keys":[]}]}`))
	}))
	t.Cleanup(srv.Close)

	dir := t.TempDir()
	workspace.Init(dir, workspace.WorkspaceConfig{
		ProjectID: "proj_test", ActiveEnv: "env_staging",
		Credentials: []workspace.Credential{{APIKey: "k", BaseURL: srv.URL, EnvID: "env_staging", EnvName: "staging"}},
	})
	origDir, _ := os.Getwd()
	os.Chdir(dir)
	defer os.Chdir(origDir)

	resp := mcpExchange(t, &MCPServer{}, "tools/call", 9, map[string]any{"name": "airstrings_sdk_config", "arguments": map[string]any{}})
	resultJSON, _ := json.Marshal(resp.Result)
	var res CallToolResult
	json.Unmarshal(resultJSON, &res)
	if res.IsError {
		t.Fatalf("tool error: %s", res.Content[0].Text)
	}
	text := res.Content[0].Text
	for _, w := range []string{`"protection":"protected"`, `"id":"env_prod"`, `publicKeys: ['UFJPRA==']`, `"org_id":"org_test"`, `"notice":"All values are public, not secrets`} {
		if !strings.Contains(text, w) {
			t.Errorf("result missing %s:\n%s", w, text)
		}
	}
}

func TestMCP_ToolCall_StatusAndEnvList(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/projects/proj_test/environments":
			w.Write([]byte(`{"data":[{"id":"env_prod","name":"production","is_default":true,"is_sealed":true},{"id":"env_staging","name":"staging","is_default":false,"is_sealed":false}]}`))
		case "/v1/projects/proj_test/environments/env_staging/api-keys":
			w.Write([]byte(`{"data":[{"id":"ak_1","permission":"write","prefix":"stagingk"}]}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)

	dir := t.TempDir()
	workspace.Init(dir, workspace.WorkspaceConfig{
		ProjectID: "proj_test", ActiveEnv: "env_staging",
		Credentials: []workspace.Credential{{APIKey: "stagingkey000", BaseURL: srv.URL, EnvID: "env_staging", EnvName: "staging"}},
	})
	origDir, _ := os.Getwd()
	os.Chdir(dir)
	defer os.Chdir(origDir)

	call := func(name string) string {
		resp := mcpExchange(t, &MCPServer{}, "tools/call", 10, map[string]any{"name": name, "arguments": map[string]any{}})
		resultJSON, _ := json.Marshal(resp.Result)
		var res CallToolResult
		json.Unmarshal(resultJSON, &res)
		if res.IsError {
			t.Fatalf("%s error: %s", name, res.Content[0].Text)
		}
		return res.Content[0].Text
	}
	status := call("airstrings_status")
	for _, w := range []string{`"key_scope":"write"`, `"protection_by_env":{"production":"protected","staging":"open"}`, `Connected to staging. Production is protected.`, `/projects/proj_test/env/env_prod/promote`, `"stored_keys":["****"]`} {
		if !strings.Contains(status, w) {
			t.Errorf("status missing %s:\n%s", w, status)
		}
	}
	envs := call("airstrings_env_list")
	for _, w := range []string{`"name":"production","is_default":true,"is_sealed":true`, `"protection":"protected","key_in_workspace":false,"active":false`, `"protection":"open","key_in_workspace":true,"active":true`} {
		if !strings.Contains(envs, w) {
			t.Errorf("env_list missing %s:\n%s", w, envs)
		}
	}
}

func TestMCP_SDKConfigDescriptionSaysPublic(t *testing.T) {
	for _, tool := range toolDefs {
		if tool.Name == "airstrings_sdk_config" {
			if !strings.HasPrefix(tool.Description, "Public, non-secret") {
				t.Errorf("description must lead with the public notice: %s", tool.Description)
			}
			return
		}
	}
	t.Fatal("airstrings_sdk_config not registered")
}

func TestMCP_StatusHonorsOrgKeyEnv(t *testing.T) {
	var keys []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		keys = append(keys, r.Header.Get("X-API-Key"))
		switch r.URL.Path {
		case "/v1/projects/proj_test/environments":
			w.Write([]byte(`{"data":[{"id":"env_staging","name":"staging","is_default":true}]}`))
		default:
			w.Write([]byte(`{"data":[]}`))
		}
	}))
	t.Cleanup(srv.Close)

	dir := t.TempDir()
	workspace.Init(dir, workspace.WorkspaceConfig{
		ProjectID: "proj_test", ActiveEnv: "env_staging",
		Credentials: []workspace.Credential{{APIKey: "stagingkey000", BaseURL: srv.URL, EnvID: "env_staging", EnvName: "staging"}},
	})
	origDir, _ := os.Getwd()
	os.Chdir(dir)
	defer os.Chdir(origDir)
	t.Setenv("AIRSTRINGS_ORG_API_KEY", "as_org_env")
	t.Setenv("AIRSTRINGS_BASE_URL", srv.URL)

	resp := mcpExchange(t, &MCPServer{}, "tools/call", 11, map[string]any{"name": "airstrings_status", "arguments": map[string]any{}})
	resultJSON, _ := json.Marshal(resp.Result)
	var res CallToolResult
	json.Unmarshal(resultJSON, &res)
	if res.IsError {
		t.Fatalf("tool error: %s", res.Content[0].Text)
	}
	if len(keys) == 0 {
		t.Fatal("no API call made")
	}
	for _, k := range keys {
		if k != "as_org_env" {
			t.Errorf("request sent key %q, want as_org_env", k)
		}
	}
}

const mcpStartReply = `{"device_code":"dc","user_code":"BCDF-GHJK","verification_uri":"https://app/cli/approve","verification_uri_complete":"https://app/cli/approve?code=BCDF-GHJK","interval":5,"expires_in":600}`

func mcpLoginServer(t *testing.T, approved bool) *httptest.Server {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/cli/auth/start":
			w.Write([]byte(mcpStartReply))
		case "/v1/cli/auth/token":
			if !approved {
				w.WriteHeader(http.StatusBadRequest)
				w.Write([]byte(`{"error":{"code":"authorization_pending","message":"pending"}}`))
				return
			}
			w.Write([]byte(`{"api_key":"as_org_new","key_id":"ok_1","org_id":"org_1","org_name":"Acme","full_power":true}`))
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestMCP_ToolsListHasLogin(t *testing.T) {
	resp := mcpExchange(t, &MCPServer{}, "tools/list", 2, map[string]any{})
	raw, _ := json.Marshal(resp.Result)
	var list ToolsListResult
	json.Unmarshal(raw, &list)
	found := false
	for _, tool := range list.Tools {
		found = found || tool.Name == "airstrings_login"
		if tool.Name == "airstrings_init" && len(tool.InputSchema.Required) != 0 {
			t.Errorf("airstrings_init requires %v, want none", tool.InputSchema.Required)
		}
	}
	if !found {
		t.Error("airstrings_login missing from tools/list")
	}
}

func TestMCP_LoginReturnsPendingThenApproved(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	srv := mcpLoginServer(t, true)
	server := &MCPServer{}
	first := callTool(t, server, 1, "airstrings_login", map[string]any{"base_url": srv.URL})
	if first.IsError || !strings.Contains(first.Content[0].Text, `"verification_uri_complete":"https://app/cli/approve?code=BCDF-GHJK"`) {
		t.Fatalf("first call = %+v", first)
	}
	second := callTool(t, server, 2, "airstrings_login", map[string]any{"base_url": srv.URL})
	if second.IsError || !strings.Contains(second.Content[0].Text, `"status":"logged_in"`) || strings.Contains(second.Content[0].Text, "as_org_new") {
		t.Fatalf("second call = %+v", second)
	}
	creds, _ := workspace.LoadCreds()
	if k := creds.OrgKey(srv.URL, ""); k == nil || k.APIKey != "as_org_new" || creds.Pending != nil {
		t.Errorf("stored creds = %+v", creds)
	}
}

func TestMCP_InitWithoutKeyReturnsPending(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	srv := mcpLoginServer(t, false)
	dir := t.TempDir()
	res := callTool(t, &MCPServer{}, 1, "airstrings_init", map[string]any{"base_url": srv.URL, "dir": dir})
	if res.IsError || !strings.Contains(res.Content[0].Text, "verification_uri_complete") || !strings.Contains(res.Content[0].Text, `"status":"pending"`) {
		t.Fatalf("init = %+v", res)
	}
	if _, err := os.Stat(filepath.Join(dir, ".airstrings")); err == nil {
		t.Error("workspace created before login was approved")
	}
}

func TestMCP_InitWithOrgKeyEnvCreatesProject(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == "POST" && r.URL.Path == "/v1/projects":
			w.WriteHeader(http.StatusCreated)
			w.Write([]byte(`{"id":"proj_new","name":"app"}`))
		case strings.HasSuffix(r.URL.Path, "/sdk-config"):
			w.Write([]byte(`{"org_id":"org_1","project_id":"proj_new","environments":[` +
				`{"id":"env_p","name":"production","is_default":true,"is_sealed":true,"public_keys":[]},` +
				`{"id":"env_s","name":"staging","is_default":false,"is_sealed":false,"public_keys":[]}]}`))
		case strings.HasSuffix(r.URL.Path, "/sections"):
			w.Write([]byte(`{"data":[]}`))
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
		}
	}))
	t.Cleanup(srv.Close)
	t.Setenv("AIRSTRINGS_ORG_API_KEY", "as_org_env")
	t.Setenv("AIRSTRINGS_BASE_URL", srv.URL)
	dir := filepath.Join(t.TempDir(), "app")
	os.Mkdir(dir, 0700)
	res := callTool(t, &MCPServer{}, 1, "airstrings_init", map[string]any{"dir": dir})
	if res.IsError || !strings.Contains(res.Content[0].Text, `"created":true`) {
		t.Fatalf("init = %+v", res)
	}
	cfg, err := workspace.LoadConfig(filepath.Join(dir, ".airstrings"))
	if err != nil || cfg.ProjectID != "proj_new" || cfg.ActiveEnv != "env_s" || cfg.Credentials[0].APIKey != "" {
		t.Errorf("config = %+v, err = %v", cfg, err)
	}
}

func TestMCP_InitLegacyKeyFilesOnlyBoundEnv(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/projects":
			w.Write([]byte(`{"id":"p","name":"Legacy"}`))
		case "/v1/projects/p/environments":
			w.Write([]byte(`{"data":[{"id":"env_p","name":"production","is_default":true},{"id":"env_s","name":"staging"}]}`))
		case "/v1/projects/p/environments/env_s":
			w.Write([]byte(`{"id":"env_s","name":"staging","organization_id":"org_1"}`))
		case "/v1/projects/p/environments/env_p":
			w.WriteHeader(http.StatusForbidden)
			w.Write([]byte(`{"error":{"code":"forbidden","message":"no"}}`))
		case "/v1/projects/p/environments/env_s/sections":
			w.Write([]byte(`{"data":[]}`))
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
		}
	}))
	t.Cleanup(srv.Close)
	dir := t.TempDir()
	res := callTool(t, &MCPServer{}, 1, "airstrings_init", map[string]any{"api_key": strings.Repeat("a", 64), "base_url": srv.URL, "dir": dir})
	if res.IsError {
		t.Fatalf("init = %+v", res)
	}
	cfg, _ := workspace.LoadConfig(filepath.Join(dir, ".airstrings"))
	if len(cfg.Credentials) != 1 || cfg.Credentials[0].EnvID != "env_s" || cfg.ActiveEnv != "env_s" {
		t.Errorf("credentials = %+v", cfg.Credentials)
	}
}

func TestMCP_SendsUserAgent(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	var ua string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ua = r.UserAgent()
		w.Write([]byte(mcpStartReply))
	}))
	t.Cleanup(srv.Close)
	callTool(t, &MCPServer{}, 1, "airstrings_login", map[string]any{"base_url": srv.URL})
	if !strings.HasPrefix(ua, "airstrings-mcp/") {
		t.Errorf("User-Agent = %q", ua)
	}
}

func TestMCP_LoginWithOrgRejectsApprovalForAnotherOrg(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	srv := mcpLoginServer(t, true)
	server := &MCPServer{}
	callTool(t, server, 1, "airstrings_login", map[string]any{"base_url": srv.URL, "org": "org_2"})
	res := callTool(t, server, 2, "airstrings_login", map[string]any{"base_url": srv.URL, "org": "org_2"})
	want := "Approved for Acme (org_1), but this setup is for org_2. Sign in to the dashboard of org_2's organization and approve again."
	if !res.IsError || !strings.Contains(res.Content[0].Text, want) {
		t.Fatalf("second call = %+v", res)
	}
}

func TestMCP_InitWithOrgLogsInWhenOnlyAnotherOrgIsStored(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	srv := mcpLoginServer(t, false)
	creds := &workspace.Creds{}
	creds.SetOrgKey(workspace.OrgKey{BaseURL: srv.URL, OrgID: "org_a", APIKey: "as_org_a"})
	workspace.SaveCreds(creds)
	res := callTool(t, &MCPServer{}, 1, "airstrings_init", map[string]any{"base_url": srv.URL, "dir": t.TempDir(), "org": "org_b"})
	if res.IsError || !strings.Contains(res.Content[0].Text, `"status":"pending"`) {
		t.Fatalf("init = %+v", res)
	}
}

func TestMCP_EveryToolHasConsistentAnnotations(t *testing.T) {
	for _, tool := range toolDefs {
		a := tool.Annotations
		if a == nil {
			t.Errorf("%s: missing annotations", tool.Name)
			continue
		}
		if a.ReadOnlyHint && a.DestructiveHint {
			t.Errorf("%s: read-only tool marked destructive", tool.Name)
		}
	}
}

func TestMCP_ToolCall_Rollback(t *testing.T) {
	const target, live = "rel_aaaaaaaaaaaa", "rel_bbbbbbbbbbbb"
	var posted, publishResults string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/environments"):
			w.Write([]byte(`{"data":[{"id":"e","name":"test"},{"id":"env_prod","name":"production","is_default":true,"is_sealed":true}]}`))
		case r.URL.Path == "/v1/projects/p/environments/env_prod/releases":
			w.Write([]byte(`{"data":[{"id":"` + live + `"}],"pagination":{"has_more":false}}`))
		case r.URL.Path == "/v1/projects/p/environments/env_prod/releases/"+target+"/rollback-preview":
			w.Write([]byte(`{"release_id":"` + target + `","live_release_id":"` + live + `","unpublished_edit_count":2,"untouched_locales":[],"format_changes":[{"key":"k","current_format":"icu","release_format":"text"}],"entries":[]}`))
		case r.Method == "POST" && r.URL.Path == "/v1/projects/p/environments/env_prod/releases/"+target+"/rollback":
			b, _ := io.ReadAll(r.Body)
			posted = string(b)
			w.Write([]byte(`{"restored_release_id":"` + target + `","untouched_locales":[],"publish_results":` + publishResults + `}`))
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
		}
	}))
	t.Cleanup(srv.Close)
	setupPushWorkspace(t, srv.URL)
	server := &MCPServer{}

	if res := callTool(t, server, 1, "airstrings_releases", map[string]any{"env": "production"}); res.IsError || !strings.Contains(res.Content[0].Text, live) {
		t.Errorf("releases: %+v", res)
	}
	res := callTool(t, server, 2, "airstrings_rollback_preview", map[string]any{"release_id": target, "env": "production"})
	for _, want := range []string{"every environment: k (icu → text)", "Add `--discard-unpublished` to drop them", "--expect-live " + live + " --discard-unpublished=2", `"unpublished_edit_count":2`} {
		if res.IsError || !strings.Contains(res.Content[0].Text, want) {
			t.Errorf("preview missing %q: %+v", want, res)
		}
	}
	if posted != "" {
		t.Errorf("preview posted %s", posted)
	}

	publishResults = `[{"locale":"en","status":"ok"}]`
	res = callTool(t, server, 3, "airstrings_rollback", map[string]any{"release_id": target, "env": "production"})
	if res.IsError || !strings.Contains(res.Content[0].Text, "Fix staging") {
		t.Errorf("rollback: %+v", res)
	}
	if posted != `{"expected_live_release_id":"`+live+`","expected_unpublished_edit_count":2}` {
		t.Errorf("posted = %s", posted)
	}

	publishResults = `[{"locale":"en","status":"error","error":"r2 down"}]`
	res = callTool(t, server, 4, "airstrings_rollback", map[string]any{"release_id": target, "env": "production", "expected_live_release_id": "rel_cccccccccccc", "expected_unpublished_edit_count": 0, "discard_unpublished": true})
	if !res.IsError || !strings.Contains(res.Content[0].Text, "r2 down") {
		t.Errorf("failed publish must be an error result: %+v", res)
	}
	if posted != `{"expected_live_release_id":"rel_cccccccccccc","expected_unpublished_edit_count":0,"discard_unpublished":true}` {
		t.Errorf("posted = %s", posted)
	}

	for _, args := range []map[string]any{{}, {"release_id": "../x"}, {"release_id": target, "expected_live_release_id": "nope"}, {"release_id": target, "expected_unpublished_edit_count": -1}} {
		if res := callTool(t, server, 5, "airstrings_rollback", args); !res.IsError {
			t.Errorf("%v accepted", args)
		}
	}
}
